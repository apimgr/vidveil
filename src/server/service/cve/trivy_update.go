// SPDX-License-Identifier: MIT
// AI.md PART 11: Optional Trivy vulnerability database.
package cve

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	_ "modernc.org/sqlite"
)

const (
	trivyLayerMediaType = "application/vnd.aquasec.trivy.db.layer.v1.tar+gzip"
	trivyDatabaseMax    = 2 << 30
	trivyMetadataMax    = 1 << 20
)

type trivyMetadata struct {
	Version    int       `json:"Version"`
	UpdatedAt  time.Time `json:"UpdatedAt"`
	NextUpdate time.Time `json:"NextUpdate"`
}

func (s *CVEService) hasFreshTrivyData(now time.Time) bool {
	if s.appConfig == nil || !s.appConfig.Data.Trivy.Enabled {
		return true
	}
	dir := filepath.Join(s.securityDir, "trivy")
	s.mu.RLock()
	valid := s.trivyValid
	s.mu.RUnlock()
	metadata, err := readTrivyMetadata(dir)
	return valid && err == nil && metadata.NextUpdate.After(now)
}

func readTrivyMetadata(dir string) (trivyMetadata, error) {
	var metadata trivyMetadata
	data, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		return metadata, err
	}
	if len(data) == 0 || len(data) > trivyMetadataMax {
		return metadata, fmt.Errorf("trivy metadata size is invalid")
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return metadata, fmt.Errorf("parse trivy metadata: %w", err)
	}
	if metadata.Version < 1 || metadata.UpdatedAt.IsZero() || metadata.NextUpdate.IsZero() || !metadata.NextUpdate.After(metadata.UpdatedAt) {
		return metadata, fmt.Errorf("trivy metadata fields are invalid")
	}
	return metadata, nil
}

func (s *CVEService) updateTrivy(ctx context.Context) (retErr error) {
	if s.appConfig == nil || !s.appConfig.Data.Trivy.Enabled {
		return nil
	}
	finalDir := filepath.Join(s.securityDir, "trivy")
	if s.hasUsableTrivyDatabase(finalDir, time.Now()) {
		return nil
	}
	layer, err := pullTrivyDatabaseLayer(ctx, s.appConfig.Data.Trivy.Source)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, layer.Close()) }()
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o755); err != nil {
		return fmt.Errorf("create trivy database parent: %w", err)
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(finalDir), ".trivy-stage-*")
	if err != nil {
		return fmt.Errorf("create trivy staging directory: %w", err)
	}
	defer func() {
		if stageDir != "" {
			if removeErr := os.RemoveAll(stageDir); removeErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove trivy staging directory: %w", removeErr))
			}
		}
	}()
	if err := prepareAndInstallTrivyDatabase(layer, stageDir, finalDir); err != nil {
		return err
	}
	stageDir = ""
	s.setTrivyValid(true)
	return nil
}

func (s *CVEService) hasUsableTrivyDatabase(dir string, now time.Time) bool {
	metadata, err := readTrivyMetadata(dir)
	if err != nil || !metadata.NextUpdate.After(now) || validateTrivyDatabase(filepath.Join(dir, "trivy.db")) != nil {
		s.setTrivyValid(false)
		return false
	}
	s.setTrivyValid(true)
	return true
}

func (s *CVEService) setTrivyValid(valid bool) {
	s.mu.Lock()
	s.trivyValid = valid
	s.mu.Unlock()
}

func pullTrivyDatabaseLayer(ctx context.Context, source string) (io.ReadCloser, error) {
	ref, err := name.ParseReference(strings.TrimSpace(source), name.WeakValidation)
	if err != nil {
		return nil, fmt.Errorf("parse trivy database image reference: %w", err)
	}
	image, err := remote.Image(ref, remote.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("pull trivy database image: %w", err)
	}
	layers, err := image.Layers()
	if err != nil {
		return nil, fmt.Errorf("read trivy image layers: %w", err)
	}
	return findTrivyDatabaseLayer(layers)
}

func findTrivyDatabaseLayer(layers []v1.Layer) (io.ReadCloser, error) {
	var selected io.ReadCloser
	for _, layer := range layers {
		mediaType, err := layer.MediaType()
		if err != nil {
			return nil, fmt.Errorf("read trivy image layer media type: %w", err)
		}
		if mediaType != types.MediaType(trivyLayerMediaType) {
			continue
		}
		if selected != nil {
			_ = selected.Close()
			return nil, fmt.Errorf("trivy image contains more than one database layer")
		}
		selected, err = layer.Compressed()
		if err != nil {
			return nil, fmt.Errorf("open trivy database layer: %w", err)
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("trivy image has no %s layer", trivyLayerMediaType)
	}
	return selected, nil
}

func prepareAndInstallTrivyDatabase(layer io.Reader, stageDir, finalDir string) error {
	if err := extractTrivyLayer(layer, stageDir); err != nil {
		return err
	}
	metadata, err := readTrivyMetadata(stageDir)
	if err != nil {
		return err
	}
	if !metadata.NextUpdate.After(time.Now()) {
		return fmt.Errorf("trivy database metadata is already expired")
	}
	if err := validateTrivyDatabase(filepath.Join(stageDir, "trivy.db")); err != nil {
		return err
	}
	marker := []byte(time.Now().UTC().Format(time.RFC3339) + "\n")
	if err := atomicWrite(filepath.Join(stageDir, ".last_updated"), marker); err != nil {
		return fmt.Errorf("write staged trivy freshness marker: %w", err)
	}
	return replaceTrivyDirectory(stageDir, finalDir)
}

func extractTrivyLayer(source io.Reader, destination string) error {
	gz, err := gzip.NewReader(source)
	if err != nil {
		return fmt.Errorf("read trivy database gzip layer: %w", err)
	}
	defer func() { _ = gz.Close() }()
	archive := tar.NewReader(gz)
	seen := make(map[string]bool, 2)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read trivy database archive: %w", err)
		}
		if header.Name != "trivy.db" && header.Name != "metadata.json" {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 || seen[header.Name] {
			return fmt.Errorf("trivy archive has invalid %s entry", header.Name)
		}
		limit := int64(trivyMetadataMax)
		if header.Name == "trivy.db" {
			limit = trivyDatabaseMax
		}
		if header.Size > limit {
			return fmt.Errorf("trivy archive %s exceeds its size limit", header.Name)
		}
		path := filepath.Join(destination, header.Name)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("create trivy archive entry: %w", err)
		}
		written, copyErr := io.CopyN(file, archive, header.Size)
		closeErr := file.Close()
		if copyErr != nil || closeErr != nil || written != header.Size {
			return fmt.Errorf("write trivy archive entry %s: %w", header.Name, errors.Join(copyErr, closeErr))
		}
		seen[header.Name] = true
	}
	if !seen["trivy.db"] || !seen["metadata.json"] {
		return fmt.Errorf("trivy archive is missing trivy.db or metadata.json")
	}
	return nil
}

func validateTrivyDatabase(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat trivy database: %w", err)
	}
	if info.Size() < 100 || info.Size() > trivyDatabaseMax {
		return fmt.Errorf("trivy database size is invalid")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return fmt.Errorf("open trivy database: %w", err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil {
		return fmt.Errorf("check trivy database: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("trivy database integrity check failed")
	}
	return nil
}

func replaceTrivyDirectory(staged, target string) error {
	old := target + ".old"
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("remove previous trivy staging backup: %w", err)
	}
	hadOld := false
	if _, err := os.Stat(target); err == nil {
		if err := os.Rename(target, old); err != nil {
			return fmt.Errorf("stage existing trivy database: %w", err)
		}
		hadOld = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect existing trivy database: %w", err)
	}
	if err := os.Rename(staged, target); err != nil {
		if hadOld {
			if rollbackErr := os.Rename(old, target); rollbackErr != nil {
				return errors.Join(fmt.Errorf("install trivy database: %w", err), fmt.Errorf("restore previous trivy database: %w", rollbackErr))
			}
		}
		return fmt.Errorf("install trivy database: %w", err)
	}
	if hadOld {
		if err := os.RemoveAll(old); err != nil {
			log.Printf("cve: updated Trivy database but could not remove retired copy: %v", err)
		}
	}
	return nil
}
