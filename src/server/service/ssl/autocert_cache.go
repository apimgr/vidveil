// SPDX-License-Identifier: MIT
package ssl

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/apimgr/vidveil/src/config"
	"golang.org/x/crypto/acme/autocert"
)

// managedACMECache stores the configured domain certificate in PART 15's
// public certificate and private-key paths while keeping autocert account and
// challenge state in a private auxiliary cache.
type managedACMECache struct {
	configDir     string
	domains       map[string]struct{}
	customDomains bool
	cert          string
	key           string
	state         autocert.DirCache
	mu            sync.Mutex
}

func newManagedACMECache(configDir string, domains ...string) *managedACMECache {
	return newManagedACMECacheWithCustomDomains(configDir, false, domains...)
}

func newManagedACMECacheWithCustomDomains(configDir string, customDomains bool, domains ...string) *managedACMECache {
	returnCache := &managedACMECache{
		configDir:     configDir,
		domains:       make(map[string]struct{}, len(domains)),
		customDomains: customDomains,
		state:         autocert.DirCache(filepath.Join(configDir, "ssl", "acme-state")),
	}
	for _, domain := range domains {
		domain = normalizeACMECacheKey(domain)
		if !isManagedACMEDomain(domain) {
			continue
		}
		returnCache.domains[domain] = struct{}{}
		if returnCache.cert == "" {
			returnCache.cert, returnCache.key = returnCache.pathsForDomain(domain)
		}
	}
	return returnCache
}

func normalizeACMECacheKey(key string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(key)), ".")
}

func isManagedACMEDomain(domain string) bool {
	return strings.Contains(domain, ".") && domain != "." && domain != ".." && !strings.ContainsAny(domain, `/\\`)
}

func (c *managedACMECache) pathsForDomain(domain string) (string, string) {
	base := filepath.Join(c.configDir, "ssl", "letsencrypt", domain)
	return filepath.Join(base, "fullchain.pem"), filepath.Join(base, "privkey.pem")
}

func (c *managedACMECache) managedPaths(key string) (string, string, bool) {
	domain := normalizeACMECacheKey(key)
	if _, ok := c.domains[domain]; !ok {
		if !c.customDomains || !config.IsValidSSLHost(domain) {
			return "", "", false
		}
	}
	cert, keyPath := c.pathsForDomain(domain)
	return cert, keyPath, true
}

func (c *managedACMECache) Get(ctx context.Context, key string) ([]byte, error) {
	certPath, keyPath, managed := c.managedPaths(key)
	if !managed {
		return c.state.Get(ctx, key)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	privateKey, err := os.ReadFile(keyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c.state.Get(ctx, key)
		}
		return nil, fmt.Errorf("read managed certificate key: %w", err)
	}
	certificate, err := os.ReadFile(certPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c.state.Get(ctx, key)
		}
		return nil, fmt.Errorf("read managed certificate chain: %w", err)
	}
	return append(append([]byte(nil), privateKey...), certificate...), nil
}

func (c *managedACMECache) Put(ctx context.Context, key string, data []byte) (retErr error) {
	certPath, keyPath, managed := c.managedPaths(key)
	if !managed {
		return c.state.Put(ctx, key, data)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	keyData, certificateData, err := validateManagedCertificate(data)
	if err != nil {
		return err
	}
	return persistManagedCertificate(certPath, keyPath, keyData, certificateData)
}

func validateManagedCertificate(data []byte) ([]byte, []byte, error) {
	block, remainder := pem.Decode(data)
	if block == nil || !strings.Contains(block.Type, "PRIVATE") || len(bytes.TrimSpace(remainder)) == 0 {
		return nil, nil, fmt.Errorf("autocert returned an invalid certificate cache value")
	}
	keyData := pem.EncodeToMemory(block)
	if _, err := tls.X509KeyPair(remainder, keyData); err != nil {
		return nil, nil, fmt.Errorf("autocert returned a mismatched certificate and private key: %w", err)
	}
	return keyData, remainder, nil
}

func persistManagedCertificate(certPath, keyPath string, keyData, certificateData []byte) (retErr error) {
	keyTemp, err := stagePrivateFile(keyPath, keyData)
	if err != nil {
		log.Printf("ERROR: failed to stage managed ACME private key: %v", err)
		return fmt.Errorf("stage managed certificate key: %w", err)
	}
	defer func() {
		if err := os.Remove(keyTemp); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove staged managed certificate key: %w", err))
		}
	}()
	certTemp, err := stagePrivateFile(certPath, certificateData)
	if err != nil {
		log.Printf("ERROR: failed to stage managed ACME certificate chain: %v", err)
		return fmt.Errorf("stage managed certificate chain: %w", err)
	}
	defer func() {
		if err := os.Remove(certTemp); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove staged managed certificate chain: %w", err))
		}
	}()
	previousKey, keyReadErr := os.ReadFile(keyPath)
	hadPreviousKey := keyReadErr == nil
	if keyReadErr != nil && !errors.Is(keyReadErr, os.ErrNotExist) {
		return fmt.Errorf("preserve managed certificate key: %w", keyReadErr)
	}
	if err := os.Rename(keyTemp, keyPath); err != nil {
		return fmt.Errorf("replace managed certificate key: %w", err)
	}
	if err := os.Rename(certTemp, certPath); err != nil {
		rollbackErr := error(nil)
		if hadPreviousKey {
			rollbackErr = writePrivateFile(keyPath, previousKey)
		} else {
			rollbackErr = os.Remove(keyPath)
			if errors.Is(rollbackErr, os.ErrNotExist) {
				rollbackErr = nil
			}
		}
		log.Printf("ERROR: failed to persist managed ACME certificate chain: %v", err)
		return errors.Join(fmt.Errorf("replace managed certificate chain: %w", err), rollbackErr)
	}
	return nil
}

func (c *managedACMECache) Delete(ctx context.Context, key string) error {
	certPath, keyPath, managed := c.managedPaths(key)
	if !managed {
		return c.state.Delete(ctx, key)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var removeErr error
	for _, path := range []string{certPath, keyPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErr = errors.Join(removeErr, fmt.Errorf("remove managed certificate file: %w", err))
		}
	}
	return errors.Join(removeErr, c.state.Delete(ctx, key))
}

func writePrivateFile(path string, data []byte) (retErr error) {
	tmp, err := stagePrivateFile(path, data)
	if err != nil {
		return err
	}
	defer func() {
		if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove temporary private file: %w", err))
		}
	}()
	return os.Rename(tmp, path)
}

func stagePrivateFile(path string, data []byte) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, ".certificate-*")
	if err != nil {
		return "", err
	}
	tmp := file.Name()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}
