// SPDX-License-Identifier: MIT
package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"gopkg.in/yaml.v3"
)

type clientResetPaths struct {
	config string
	data   string
	cache  string
	logs   string
}

func prepareClientReset(configPath string, paths clientResetPaths) error {
	if !config.SpecResetEnabled() {
		return nil
	}
	data, err := os.ReadFile(configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read client reset record: %w", err)
	}
	var document map[string]interface{}
	if len(data) != 0 {
		if err := yaml.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("read client reset record: %w", err)
		}
	}
	recorded := clientSpecVersion(document)
	dataExists, err := clientStoredDataExists(paths, configPath)
	if err != nil {
		return err
	}
	if recorded == "" && !dataExists {
		return nil
	}
	if !config.SpecVersionRequiresReset(recorded) {
		return nil
	}
	configPaths := []string{filepath.Clean(configPath)}
	if resolved, err := filepath.EvalSymlinks(configPath); err == nil {
		configPaths = append(configPaths, filepath.Clean(resolved))
	}
	for _, dir := range []string{paths.config, paths.data, paths.cache, paths.logs} {
		if dir == "" {
			continue
		}
		if err := clearClientResetDirectory(dir, paths.logs, configPaths); err != nil {
			return err
		}
	}
	if err := removeClientResetConfig(configPath); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[WARN] Resetting client data recorded at %s; required version is %s\n", clientRecordedVersionLabel(recorded), config.SpecVersionRequiredAt(time.Now()))
	return nil
}

func ensureClientSpecVersionFile(configPath string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read client version record: %w", err)
	}
	var document map[string]interface{}
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("read client version record: %w", err)
	}
	if clientSpecVersion(document) != "" {
		return nil
	}
	if cliConfig == nil {
		return errors.New("client configuration is unavailable for version recording")
	}
	cliConfig.App.SpecVersion = config.SpecVersionToRecord(time.Now())
	return writeCLIConfigFile(*cliConfig, configPath)
}

func clientSpecVersion(document map[string]interface{}) string {
	app, ok := document["app"].(map[string]interface{})
	if !ok {
		return ""
	}
	version, ok := app["spec_version"]
	if !ok || version == nil {
		return ""
	}
	switch value := version.(type) {
	case string:
		return strings.TrimSpace(value)
	case int, int64, uint64:
		return fmt.Sprint(value)
	default:
		return ""
	}
}

func clientRecordedVersionLabel(version string) string {
	if version == "" {
		return "missing"
	}
	return version
}

func clientStoredDataExists(paths clientResetPaths, configPath string) (bool, error) {
	for _, dir := range []string{paths.config, paths.data, paths.cache, paths.logs} {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("inspect client data directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			if dir == paths.config && filepath.Join(dir, entry.Name()) == configPath {
				continue
			}
			if clientResetPreserved(dir, filepath.Join(dir, entry.Name()), paths.logs) {
				continue
			}
			return true, nil
		}
	}
	return false, nil
}

func clearClientResetDirectory(dir, logDir string, configPaths []string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect client reset directory %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return fmt.Errorf("resolve client reset directory %s: %w", dir, err)
		}
		dir = resolved
		info, err = os.Stat(dir)
		if err != nil {
			return fmt.Errorf("inspect client reset target %s: %w", dir, err)
		}
	}
	if !info.IsDir() {
		return fmt.Errorf("client reset path %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read client reset directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		child := filepath.Join(dir, entry.Name())
		if clientResetPreserved(dir, child, logDir) || clientResetConfigPreserved(child, configPaths) {
			continue
		}
		if err := os.RemoveAll(child); err != nil {
			return fmt.Errorf("remove client reset path %s: %w", child, err)
		}
	}
	return nil
}

func clientResetPreserved(dir, path, logDir string) bool {
	base := filepath.Base(path)
	if dir == filepath.Dir(path) && (base == "ssl" || base == "tor" || base == "i2p") {
		return true
	}
	if logDir != "" && dir == logDir && dir == filepath.Dir(path) && (base == "audit" || base == "audit.log" || base == "audit.log.anchor") {
		return true
	}
	return false
}

func clientResetConfigPreserved(path string, configPaths []string) bool {
	clean := filepath.Clean(path)
	for _, configPath := range configPaths {
		if clean == filepath.Clean(configPath) {
			return true
		}
	}
	return false
}

func removeClientResetConfig(configPath string) error {
	path := configPath
	info, err := os.Lstat(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect client reset config: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, resolveErr := filepath.EvalSymlinks(configPath)
		if errors.Is(resolveErr, os.ErrNotExist) {
			return nil
		}
		if resolveErr != nil {
			return fmt.Errorf("resolve client reset config %s: %w", configPath, resolveErr)
		}
		path = resolved
		info, err = os.Lstat(path)
		if err != nil {
			return fmt.Errorf("inspect client reset config target: %w", err)
		}
	}
	if info.IsDir() {
		return fmt.Errorf("client reset config path %s is a directory", configPath)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove client reset config: %w", err)
	}
	return nil
}
