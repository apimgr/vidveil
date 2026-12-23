// SPDX-License-Identifier: MIT
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/common/connectionurl"
	"gopkg.in/yaml.v3"
)

const serverConfigHeader = "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n"

var dropinPathWarnings sync.Map

const configConflictMigrationMarker = "__config_conflict"
const configMigrationDegradedMarker = "__config_migration_degraded"

func migrateConfigLayout(configPath string) (map[string]string, error) {
	configDir := filepath.Dir(configPath)
	dropDir, err := prepareConfigMigrationDirectories(configPath, configDir)
	if err != nil {
		return nil, err
	}
	paths, symlinkTargets, err := configMigrationPaths(configPath, dropDir)
	if err != nil {
		return nil, err
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	allPaths := append(append([]string(nil), paths...), secretsPath)
	migration := configLayoutMigration{
		configDir:      configDir,
		secretsPath:    secretsPath,
		paths:          paths,
		symlinkTargets: symlinkTargets,
		encryptionKey:  configMigrationEncryptionKey(allPaths),
		dnsContext:     configMigrationDNSContext(paths, secretsPath),
		pending:        make(map[string]string),
		secretValues:   make(map[string]interface{}),
		pendingWrites:  make(map[string][]byte),
	}
	if err := migration.migrateConfigFiles(); err != nil {
		return nil, err
	}
	if err := migration.migrateSecrets(); err != nil {
		return nil, err
	}
	if err := migration.persistWrites(); err != nil {
		return nil, err
	}
	return migration.pending, nil
}

type configLayoutMigration struct {
	configDir       string
	secretsPath     string
	paths           []string
	symlinkTargets  map[string]struct{}
	encryptionKey   string
	dnsContext      dnsMigrationContext
	pending         map[string]string
	secretValues    map[string]interface{}
	changedSecrets  bool
	pendingWrites   map[string][]byte
	existingSecrets []byte
	secretWrite     bool
}

func prepareConfigMigrationDirectories(configPath, configDir string) (string, error) {
	baseInfo, err := os.Stat(configPath)
	if err != nil {
		return "", fmt.Errorf("inspect server config for migration: %w", err)
	}
	if !baseInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", configPath)
	}
	if baseInfo.Mode().Perm() != 0600 {
		if chmodErr := os.Chmod(configPath, 0600); chmodErr != nil && baseInfo.Mode().Perm()&0022 != 0 {
			return "", fmt.Errorf("secure server config for migration: %w", chmodErr)
		}
	}
	dropDir, err := configDropinDir(configDir)
	if err != nil {
		return "", err
	}
	dropInfo, statErr := os.Stat(dropDir)
	if statErr == nil && dropInfo.IsDir() && dropInfo.Mode().Perm() != 0700 {
		if chmodErr := os.Chmod(dropDir, 0700); chmodErr != nil {
			warnDropinPath(configDir, "could not set server.d mode to 0700; using the existing mode")
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("inspect configuration drop-ins: %w", statErr)
	}
	return dropDir, nil
}

func configMigrationPaths(configPath, dropDir string) ([]string, map[string]struct{}, error) {
	paths := []string{configPath}
	symlinkTargets := make(map[string]struct{})
	entries, readErr := os.ReadDir(dropDir)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("read configuration drop-ins: %w", readErr)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") {
			continue
		}
		path := filepath.Join(dropDir, name)
		paths = append(paths, path)
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if target, resolveErr := filepath.EvalSymlinks(path); resolveErr == nil {
				symlinkTargets[target] = struct{}{}
			}
		}
	}
	return paths, symlinkTargets, nil
}

func (migration *configLayoutMigration) migrateConfigFiles() error {
	for _, path := range migration.paths {
		if err := migration.migrateConfigFile(path); err != nil {
			return err
		}
	}
	return nil
}

func (migration *configLayoutMigration) migrateConfigFile(path string) error {
	if _, isSymlinkTarget := migration.symlinkTargets[path]; isSymlinkTarget {
		return nil
	}
	info, lstatErr := os.Lstat(path)
	if lstatErr != nil {
		return fmt.Errorf("inspect %s for migration: %w", path, lstatErr)
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		return fmt.Errorf("read %s for migration: %w", path, readErr)
	}
	root, decodeErr := decodeConfigMap(data)
	if decodeErr != nil {
		return fmt.Errorf("parse %s for migration: %w", path, decodeErr)
	}
	changed := migrateLegacyKeysWithDNSContext(root, migration.pending, migration.encryptionKey, &migration.dnsContext, false)
	secrets := extractSecretSettings(root)
	if len(secrets) > 0 {
		mergeConfigMap(migration.secretValues, secrets)
		changed = true
		migration.changedSecrets = true
	}
	if !changed {
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		warnDropinPath(migration.configDir, "legacy values in a symlinked drop-in were read but not changed")
		return nil
	}
	encoded, marshalErr := encodeConfigPreservingComments(data, root)
	if marshalErr != nil {
		return fmt.Errorf("encode %s: %w", path, marshalErr)
	}
	migration.pendingWrites[path] = encoded
	return nil
}

func (migration *configLayoutMigration) migrateSecrets() error {
	var existingValues map[string]interface{}
	existing, readErr := os.ReadFile(migration.secretsPath)
	if readErr == nil {
		migration.existingSecrets = existing
		root, decodeErr := decodeConfigMap(existing)
		if decodeErr != nil {
			return fmt.Errorf("parse secrets.yml for migration: %w", decodeErr)
		}
		existingValues = root
		if migrateLegacyKeysWithDNSContext(root, migration.pending, migration.encryptionKey, &migration.dnsContext, true) {
			encoded, marshalErr := encodeConfigPreservingComments(existing, root)
			if marshalErr != nil {
				return fmt.Errorf("encode secrets.yml: %w", marshalErr)
			}
			migration.pendingWrites[migration.secretsPath] = encoded
			migration.secretWrite = true
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read secrets.yml for migration: %w", readErr)
	}
	if migration.changedSecrets {
		if existingValues != nil {
			mergeMissingConfigMap(existingValues, migration.secretValues)
			migration.secretValues = existingValues
		}
		var encoded []byte
		var marshalErr error
		if migration.existingSecrets != nil {
			encoded, marshalErr = encodeConfigPreservingComments(migration.existingSecrets, migration.secretValues)
		} else {
			encoded, marshalErr = marshalYAML(migration.secretValues)
		}
		if marshalErr != nil {
			return fmt.Errorf("encode secrets.yml: %w", marshalErr)
		}
		migration.pendingWrites[migration.secretsPath] = encoded
		migration.secretWrite = true
	}
	return nil
}

func (migration *configLayoutMigration) persistWrites() error {
	if migration.secretWrite {
		if err := persistConfigMigration(migration.secretsPath, migration.existingSecrets, migration.pendingWrites[migration.secretsPath]); err != nil {
			return err
		}
		delete(migration.pendingWrites, migration.secretsPath)
	}
	for path, encoded := range migration.pendingWrites {
		if err := persistConfigMigration(path, nil, encoded); err != nil {
			if isReadOnlyConfigError(err) {
				warnDropinPath(migration.configDir, "could not rewrite a read-only configuration file; legacy settings remain active for this run")
				continue
			}
			return err
		}
	}
	return nil
}

func persistConfigMigration(path string, original, encoded []byte) error {
	if original == nil {
		var err error
		original, err = os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if err := atomicConfigWrite(path, encoded); err != nil {
				return fmt.Errorf("write migrated %s: %w", path, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s before migration: %w", path, err)
		}
	}
	if err := backupConfigBeforeMigration(path, original); err != nil {
		return err
	}
	if err := atomicConfigWrite(path, encoded); err != nil {
		return fmt.Errorf("write migrated %s: %w", path, err)
	}
	return nil
}

func isReadOnlyConfigError(err error) bool {
	return errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(err.Error()), "read-only file system")
}

func backupConfigBeforeMigration(path string, data []byte) error {
	backupPath := path + ".bak"
	if err := atomicConfigWrite(backupPath, data); err != nil {
		return fmt.Errorf("back up %s before migration: %w", path, err)
	}
	if err := os.Chmod(backupPath, 0600); err != nil {
		return fmt.Errorf("secure backup %s: %w", backupPath, err)
	}
	return nil
}

func configDropinDir(configDir string) (string, error) {
	current := filepath.Join(configDir, "server.d")
	legacy := filepath.Join(configDir, "yaml.d")
	currentInfo, currentErr := os.Lstat(current)
	legacyInfo, legacyErr := os.Lstat(legacy)
	if currentErr != nil && !errors.Is(currentErr, os.ErrNotExist) {
		return "", fmt.Errorf("inspect %s: %w", current, currentErr)
	}
	if legacyErr != nil && !errors.Is(legacyErr, os.ErrNotExist) {
		return "", fmt.Errorf("inspect %s: %w", legacy, legacyErr)
	}
	if currentErr == nil {
		resolved, statErr := os.Stat(current)
		if statErr != nil {
			return "", fmt.Errorf("resolve %s: %w", current, statErr)
		}
		if !resolved.IsDir() {
			return "", fmt.Errorf("%s must be a directory", current)
		}
		if legacyErr == nil {
			warnDropinPath(configDir, "server.d exists; ignoring the legacy yaml.d directory")
		}
		return current, nil
	}
	if legacyErr != nil || legacyInfo == nil {
		return current, nil
	}
	resolvedLegacy, statErr := os.Stat(legacy)
	if statErr != nil {
		return "", fmt.Errorf("resolve %s: %w", legacy, statErr)
	}
	if !resolvedLegacy.IsDir() {
		return "", fmt.Errorf("%s must be a directory", legacy)
	}
	if currentInfo == nil {
		if err := os.Rename(legacy, current); err == nil {
			return current, nil
		} else {
			warnDropinPath(configDir, "could not rename yaml.d to server.d; reading the legacy directory read-only")
			return legacy, nil
		}
	}
	return current, nil
}

func warnDropinPath(configDir, message string) {
	key := filepath.Clean(configDir) + ":" + message
	if _, loaded := dropinPathWarnings.LoadOrStore(key, struct{}{}); !loaded {
		fmt.Fprintf(os.Stderr, "Warning: configuration directory %s: %s\n", configDir, message)
	}
}

func mergeConfigMap(dst, src map[string]interface{}) {
	for key, value := range src {
		incoming, incomingMap := value.(map[string]interface{})
		current, currentMap := dst[key].(map[string]interface{})
		if incomingMap && currentMap {
			mergeConfigMap(current, incoming)
			continue
		}
		dst[key] = value
	}
}

func pathValue(root map[string]interface{}, path ...string) (interface{}, bool) {
	var current interface{} = root
	for _, key := range path {
		mapping, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		current, ok = mapping[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func setPathValue(root map[string]interface{}, value interface{}, path ...string) {
	current := root
	for _, key := range path[:len(path)-1] {
		child, ok := current[key].(map[string]interface{})
		if !ok {
			child = make(map[string]interface{})
			current[key] = child
		}
		current = child
	}
	current[path[len(path)-1]] = value
}

func deletePathValue(root map[string]interface{}, path ...string) bool {
	if len(path) == 0 {
		return false
	}
	current := root
	for _, key := range path[:len(path)-1] {
		child, ok := current[key].(map[string]interface{})
		if !ok {
			return false
		}
		current = child
	}
	if _, ok := current[path[len(path)-1]]; !ok {
		return false
	}
	delete(current, path[len(path)-1])
	return true
}

func moveConfigPath(root map[string]interface{}, from, to []string, onlyEmpty bool) bool {
	value, exists := pathValue(root, from...)
	if !exists {
		return false
	}
	if target, targetExists := pathValue(root, to...); !targetExists || onlyEmpty && isEmptyConfigValue(target) {
		setPathValue(root, value, to...)
	}
	deletePathValue(root, from...)
	return true
}

func isEmptyConfigValue(value interface{}) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	default:
		return false
	}
}

func moveConfigTree(root map[string]interface{}, from, to []string) bool {
	value, exists := pathValue(root, from...)
	if !exists {
		return false
	}
	oldMap, oldIsMap := value.(map[string]interface{})
	newValue, hasNew := pathValue(root, to...)
	if !hasNew {
		setPathValue(root, value, to...)
	} else if newMap, newIsMap := newValue.(map[string]interface{}); oldIsMap && newIsMap {
		mergeMissingConfigMap(newMap, oldMap)
	}
	deletePathValue(root, from...)
	return true
}

func mergeMissingConfigMap(dst, src map[string]interface{}) {
	for key, value := range src {
		if existing, ok := dst[key]; ok {
			oldMap, oldIsMap := value.(map[string]interface{})
			newMap, newIsMap := existing.(map[string]interface{})
			if oldIsMap && newIsMap {
				mergeMissingConfigMap(newMap, oldMap)
			}
			continue
		}
		dst[key] = value
	}
}

func migrateLegacyKeys(root map[string]interface{}, pending map[string]string, encryptionKeys ...string) bool {
	encryptionKey := ""
	if len(encryptionKeys) > 0 {
		encryptionKey = encryptionKeys[0]
	}
	return migrateLegacyKeysWithDNSContext(root, pending, encryptionKey, nil, false)
}

type dnsMigrationContext struct {
	provider         string
	providerConflict bool
	credentialNames  map[string]struct{}
}

func configMigrationDNSContext(paths []string, secretsPath string) dnsMigrationContext {
	context := dnsMigrationContext{credentialNames: make(map[string]struct{})}
	for _, path := range append(append([]string(nil), paths...), secretsPath) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		root, err := decodeConfigMap(data)
		if err != nil {
			continue
		}
		if path != secretsPath {
			updateDNSMigrationProvider(&context, root)
		}
		collectDNSMigrationCredentialNames(&context, root)
	}
	return context
}

func updateDNSMigrationProvider(context *dnsMigrationContext, root map[string]interface{}) {
	canonical, hasCanonical := firstConfigPath(root,
		[]string{"server", "ssl", "letsencrypt", "dns_provider"},
		[]string{"ssl", "letsencrypt", "dns_provider"})
	letsencrypt, hasLetsEncrypt := firstConfigPath(root,
		[]string{"server", "ssl", "letsencrypt", "provider"},
		[]string{"ssl", "letsencrypt", "provider"})
	dns01, hasDNS01 := firstConfigPath(root,
		[]string{"server", "ssl", "dns01", "provider"},
		[]string{"ssl", "dns01", "provider"})
	if hasCanonical && !isEmptyConfigValue(canonical) {
		if provider, ok := canonical.(string); ok && strings.TrimSpace(provider) == provider && provider != "" {
			context.provider, context.providerConflict = provider, false
		}
		return
	}
	if hasLetsEncrypt && hasDNS01 && !reflect.DeepEqual(letsencrypt, dns01) {
		context.provider, context.providerConflict = "", true
		return
	}
	if !hasLetsEncrypt && !hasDNS01 {
		return
	}
	value := letsencrypt
	if !hasLetsEncrypt {
		value = dns01
	}
	if provider, ok := value.(string); ok && strings.TrimSpace(provider) == provider && provider != "" {
		context.provider, context.providerConflict = provider, false
	}
}

func collectDNSMigrationCredentialNames(context *dnsMigrationContext, root map[string]interface{}) {
	for _, credentialPath := range [][]string{
		{"server", "ssl", "letsencrypt", "dns_credentials"},
		{"ssl", "letsencrypt", "dns_credentials"},
	} {
		value, ok := pathValue(root, credentialPath...)
		credentials, isMap := value.(map[string]interface{})
		if !ok || !isMap {
			continue
		}
		for name := range credentials {
			context.credentialNames[name] = struct{}{}
		}
	}
}

func firstConfigPath(root map[string]interface{}, paths ...[]string) (interface{}, bool) {
	for _, path := range paths {
		if value, ok := pathValue(root, path...); ok {
			return value, true
		}
	}
	return nil, false
}

func migrateLegacyKeysWithDNSContext(root map[string]interface{}, pending map[string]string, encryptionKey string, dnsContext *dnsMigrationContext, secretSource bool) bool {
	migration := legacyKeyMigration{root: root, pending: pending, encryptionKey: encryptionKey, dnsContext: dnsContext, secretSource: secretSource}
	migration.changed = migrateLegacyFlatDNSCredentialKeys(root)
	migration.migrateEmailAndLogging()
	migration.migrateWebSecurity()
	migration.migrateBranding()
	migration.migrateAdminSettings()
	migration.migrateDNSAndSecuritySecrets()
	migration.removeLegacySettings()
	migration.canonicalizeSettings()
	return migration.changed
}

type legacyKeyMigration struct {
	root          map[string]interface{}
	pending       map[string]string
	encryptionKey string
	dnsContext    *dnsMigrationContext
	secretSource  bool
	changed       bool
}

func (migration *legacyKeyMigration) move(from, to []string, onlyEmpty bool) {
	if moveConfigPath(migration.root, from, to, onlyEmpty) {
		migration.changed = true
	}
}

func (migration *legacyKeyMigration) moveTree(from, to []string) {
	if moveConfigTree(migration.root, from, to) {
		migration.changed = true
	}
}

func (migration *legacyKeyMigration) delete(path ...string) {
	if deletePathValue(migration.root, path...) {
		migration.changed = true
	}
}

func (migration *legacyKeyMigration) migrateEmailAndLogging() {
	for _, key := range []string{"host", "port", "username", "tls", "password"} {
		migration.move([]string{"server", "email", "smtp", key}, []string{"notify", "email", "smtp_" + key}, false)
	}
	for _, key := range []string{"from_name", "from_email"} {
		migration.move([]string{"server", "email", key}, []string{"notify", "email", key}, false)
	}
	for _, path := range [][]string{{"server", "email", "smtp"}, {"server", "email"}} {
		if value, ok := pathValue(migration.root, path...); ok {
			if settings, isMap := value.(map[string]interface{}); isMap && len(settings) == 0 {
				migration.delete(path...)
			}
		}
	}
	migration.moveTree([]string{"server", "logging"}, []string{"server", "logs"})
	migration.move([]string{"server", "logs", "access_format"}, []string{"server", "logs", "access", "format"}, false)
	if migrateLegacySchedulerSchedules(migration.root) {
		migration.changed = true
	}
	if migrateLegacySchedulerLogCompression(migration.root) {
		migration.changed = true
	}
}

func (migration *legacyKeyMigration) migrateWebSecurity() {
	migration.moveTree([]string{"server", "web", "cookie_consent", "message"}, []string{"server", "privacy", "consent", "message"})
	migration.moveTree([]string{"server", "web", "cookie_consent", "policy_url"}, []string{"server", "privacy", "consent", "policy", "url"})
	for _, path := range [][]string{{"server", "web", "cookie_consent", "enabled"}, {"server", "web", "cookie_consent"}} {
		migration.delete(path...)
	}
	if legacyWeb, ok := pathValue(migration.root, "server", "web"); ok {
		mergeSection(migration.root, "web", flattenLegacyConfigTail("web", legacyWeb))
		migration.delete("server", "web")
	}
	migration.move([]string{"server", "security_headers", "hsts"}, []string{"web", "hsts", "enabled"}, false)
	migration.move([]string{"server", "security_headers", "hsts_max_age"}, []string{"web", "hsts", "max_age_seconds"}, false)
	migration.delete("server", "security_headers")
	migration.moveTree([]string{"server", "security", "hsts"}, []string{"web", "hsts"})
	if migrateLegacyNEL(migration.root) {
		migration.changed = true
	}
	if migrateLegacyClearSiteData(migration.root) {
		migration.changed = true
	}
	migration.delete("server", "security", "headers")
	migration.moveTree([]string{"server", "security", "csrf"}, []string{"web", "csrf"})
}

func (migration *legacyKeyMigration) migrateBranding() {
	migration.migrateBrandingMetadata()
	migration.migrateBrandingAssets()
	migration.migrateBrandingContent()
}

func (migration *legacyKeyMigration) migrateBrandingMetadata() {
	migration.move([]string{"server", "title"}, []string{"server", "branding", "title"}, false)
	migration.move([]string{"server", "description"}, []string{"server", "branding", "description"}, false)
	migration.move([]string{"server", "seo", "default_title"}, []string{"server", "branding", "title"}, true)
	migration.move([]string{"server", "seo", "default_description"}, []string{"server", "branding", "description"}, true)
	migration.move([]string{"server", "seo", "opengraph", "image"}, []string{"server", "seo", "og_image"}, false)
	migration.move([]string{"server", "seo", "twitter", "site"}, []string{"server", "seo", "twitter_handle"}, false)
	for _, path := range [][]string{{"server", "seo", "opengraph", "description"}, {"server", "seo", "enabled"}, {"server", "seo", "sitemap", "enabled"}, {"server", "seo", "feed", "enabled"}} {
		migration.delete(path...)
	}
}

func (migration *legacyKeyMigration) migrateBrandingAssets() {
	migration.move([]string{"server", "branding", "logo_url"}, []string{"server", "branding", "logo"}, false)
	migration.move([]string{"server", "branding", "favicon_url"}, []string{"server", "branding", "favicon"}, false)
	migration.move([]string{"server", "branding", "primary_color"}, []string{"web", "ui", "accent"}, false)
	for _, pair := range [][2][]string{
		{{"web", "favicon_url"}, {"server", "branding", "favicon"}},
		{{"web", "ui", "favicon"}, {"server", "branding", "favicon"}},
		{{"web", "ui", "logo"}, {"server", "branding", "logo"}},
	} {
		migration.move(pair[0], pair[1], false)
	}
	for _, path := range [][]string{{"server", "branding", "theme_color"}, {"server", "branding", "source_code_url"}} {
		migration.delete(path...)
	}
}

func (migration *legacyKeyMigration) migrateBrandingContent() {
	if text, ok := pathValue(migration.root, "server", "branding", "footer_text"); ok {
		if _, exists := pathValue(migration.root, "server", "branding", "content", "footer"); !exists {
			setPathValue(migration.root, map[string]interface{}{"format": "html", "body": "<p>" + htmlEscape(fmt.Sprint(text)) + "</p>"}, "server", "branding", "content", "footer")
		}
		deletePathValue(migration.root, "server", "branding", "footer_text")
		migration.changed = true
	}
	if old, ok := pathValue(migration.root, "web", "footer", "custom_html"); ok {
		if _, exists := pathValue(migration.root, "server", "branding", "content", "footer"); !exists {
			setPathValue(migration.root, map[string]interface{}{"format": "html", "body": old}, "server", "branding", "content", "footer")
		}
		deletePathValue(migration.root, "web", "footer", "custom_html")
		migration.changed = true
	}
	for _, page := range []string{"about", "privacy", "terms"} {
		from := []string{"server", "pages", page, "content"}
		if value, ok := pathValue(migration.root, from...); ok {
			setPathValue(migration.root, map[string]interface{}{"format": "md", "body": value}, "server", "branding", "content", page)
			deletePathValue(migration.root, from...)
			migration.changed = true
		}
	}
}

func (migration *legacyKeyMigration) migrateAdminSettings() {
	migration.move([]string{"server", "admin", "email"}, []string{"server", "contact", "admin", "email"}, false)
	for _, path := range [][]string{{"server", "admin", "password"}, {"server", "admin", "token"}, {"server", "admin", "username"}, {"server", "admin", "two_factor"}} {
		migration.delete(path...)
	}
	httpsPort, ok := pathValue(migration.root, "server", "https_port")
	if !ok {
		return
	}
	port, _ := pathValue(migration.root, "server", "port")
	portText, httpsText := fmt.Sprint(port), fmt.Sprint(httpsPort)
	httpsNumber, httpsErr := strconv.Atoi(httpsText)
	if currentNumber, currentErr := strconv.Atoi(portText); currentErr == nil && httpsErr == nil && httpsNumber > 0 && currentNumber > 0 {
		setPathValue(migration.root, fmt.Sprintf("%s,%s", portText, httpsText), "server", "port")
	}
	deletePathValue(migration.root, "server", "https_port")
	migration.changed = true
}

func (migration *legacyKeyMigration) migrateDNSAndSecuritySecrets() {
	if migrateLegacyDNSSettings(migration.root, migration.pending, migration.encryptionKey, migration.dnsContext, migration.secretSource) {
		migration.changed = true
	}
	for _, path := range [][]string{{"server", "ssl", "letsencrypt", "validated_at"}, {"server", "ssl", "letsencrypt", "domain"}, {"server", "ssl", "letsencrypt", "domains"}} {
		migration.delete(path...)
	}
	for _, key := range []string{"installation_secret", "installation_secret_previous", "installation_secret_previous_expires", "encryption_key_previous", "encryption_key_previous_expires"} {
		path := []string{"server", "security", key}
		if value, ok := pathValue(migration.root, path...); ok {
			migration.pending[key] = fmt.Sprint(value)
			deletePathValue(migration.root, path...)
			migration.changed = true
		}
	}
}

func (migration *legacyKeyMigration) removeLegacySettings() {
	removed := [][]string{
		{"server", "admin", "path"},
		{"server", "privacy", "content"}, {"server", "mcp"}, {"server", "maintenance_mode"}, {"server", "secret_key"},
		{"server", "database", "sqlite"}, {"server", "metrics", "endpoint"}, {"server", "logs", "include_debug"},
		{"server", "notifications", "email_enabled"}, {"server", "notifications", "webhook_enabled"},
		{"server", "i18n", "auto_detect"}, {"server", "i18n", "rtl_languages"}, {"server", "i18n", "show_selector"}, {"server", "i18n", "translations_dir"},
		{"server", "geoip", "enabled"}, {"server", "geoip", "dir"}, {"server", "geoip", "databases"}, {"server", "geoip", "country_mode"}, {"server", "geoip", "content_restriction"},
		{"log", "include_debug"}, {"web", "llms", "enabled"}, {"web", "permissions_policy"}, {"web", "honor_dnt"}, {"web", "robots", "ai_bots"},
		{"privacy", "content"}, {"mcp"}, {"scheduler", "enabled"},
		{"i18n", "auto_detect"}, {"i18n", "rtl_languages"}, {"i18n", "show_selector"}, {"i18n", "translations_dir"},
		{"geoip", "enabled"}, {"geoip", "dir"}, {"geoip", "databases"}, {"geoip", "country_mode"},
		{"db", "sqlite"}, {"metrics", "endpoint"}, {"notify", "email_enabled"}, {"notify", "webhook_enabled"},
	}
	for _, path := range removed {
		migration.delete(path...)
	}
	migration.removeLegacyRateLimits()
}

func (migration *legacyKeyMigration) removeLegacyRateLimits() {
	for _, section := range [][]string{{"server", "rate_limit"}, {"server", "limits"}, {"server", "limit"}, {"rate_limit"}, {"limits"}, {"limit"}} {
		for _, key := range []string{"enabled", "requests", "window", "auth"} {
			migration.delete(append(append([]string(nil), section...), key)...)
		}
	}
}

func (migration *legacyKeyMigration) canonicalizeSettings() {
	if sanitizeSchedulerTasks(migration.root) {
		migration.changed = true
	}
	if canonicalizeServerSectionsChanged(migration.root) {
		migration.changed = true
	}
	for _, path := range [][]string{{"db", "cache", "enabled"}, {"db", "cache", "offline_mode"}} {
		migration.delete(path...)
	}
	if migrateCanonicalLegacyKeys(migration.root) {
		migration.changed = true
	}
}

func migrateLegacyFlatDNSCredentialKeys(root map[string]interface{}) bool {
	changed := false
	for _, parentPath := range [][]string{{"server", "ssl", "letsencrypt"}, {"ssl", "letsencrypt"}} {
		parentValue, ok := pathValue(root, parentPath...)
		parent, isMap := parentValue.(map[string]interface{})
		if !ok || !isMap {
			continue
		}
		credentialsValue, hasCredentials := parent["dns_credentials"]
		credentials, credentialsAreMap := credentialsValue.(map[string]interface{})
		for key, value := range parent {
			const prefix = "dns_credentials_"
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			name := strings.TrimPrefix(key, prefix)
			if name == "" || hasCredentials && !credentialsAreMap {
				continue
			}
			if !hasCredentials {
				credentials = make(map[string]interface{})
				parent["dns_credentials"] = credentials
				hasCredentials, credentialsAreMap = true, true
			}
			if _, exists := credentials[name]; exists {
				warningKey := "flat-dns-credential:" + strings.Join(parentPath, ".") + "." + key
				if _, loaded := dropinPathWarnings.LoadOrStore(warningKey, struct{}{}); !loaded {
					fmt.Fprintf(os.Stderr, "Warning: %s.%s: canonical credential map entry wins over the flat key\n", strings.Join(parentPath, "."), key)
				}
			} else {
				credentials[name] = value
			}
			delete(parent, key)
			changed = true
		}
	}
	return changed
}

func configMigrationEncryptionKey(paths []string) string {
	key := ""
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		root, err := decodeConfigMap(data)
		if err != nil {
			continue
		}
		for _, keyPath := range [][]string{{"security", "encryption_key"}, {"server", "security", "encryption_key"}} {
			if value, ok := pathValue(root, keyPath...); ok {
				if candidate, ok := value.(string); ok && candidate != "" {
					key = candidate
				}
			}
		}
	}
	return key
}

func migrateLegacyDNSSettings(root map[string]interface{}, pending map[string]string, encryptionKey string, dnsContext *dnsMigrationContext, secretSource bool) bool {
	paths := legacyDNSMigrationPaths(root, secretSource)
	provider, changed := migrateLegacyDNSProvider(root, pending, dnsContext, secretSource, paths)
	if migrateLegacyDNSCredentials(root, pending, encryptionKey, dnsContext, provider, paths) {
		changed = true
	}
	return changed
}

type legacyDNSPaths struct {
	canonicalProvider []string
	letsencrypt       []string
	dns01             []string
	canonicalCreds    []string
	legacyCreds       [][]string
}

func legacyDNSMigrationPaths(root map[string]interface{}, secretSource bool) legacyDNSPaths {
	prefix := []string{"server"}
	if _, hasServer := root["server"]; !hasServer || secretSource {
		prefix = nil
	}
	paths := legacyDNSPaths{
		canonicalProvider: append(append([]string(nil), prefix...), "ssl", "letsencrypt", "dns_provider"),
		letsencrypt:       append(append([]string(nil), prefix...), "ssl", "letsencrypt", "provider"),
		dns01:             append(append([]string(nil), prefix...), "ssl", "dns01", "provider"),
		canonicalCreds:    append(append([]string(nil), prefix...), "ssl", "letsencrypt", "dns_credentials"),
	}
	paths.legacyCreds = [][]string{
		append(append([]string(nil), prefix...), "ssl", "dns01", "credentials_encrypted"),
		append(append([]string(nil), prefix...), "ssl", "letsencrypt", "credentials_encrypted"),
	}
	if secretSource {
		paths.legacyCreds = [][]string{
			{"server", "ssl", "dns01", "credentials_encrypted"},
			{"server", "ssl", "letsencrypt", "credentials_encrypted"},
			{"ssl", "dns01", "credentials_encrypted"},
			{"ssl", "letsencrypt", "credentials_encrypted"},
		}
	}
	return paths
}

func migrateLegacyDNSProvider(root map[string]interface{}, pending map[string]string, dnsContext *dnsMigrationContext, secretSource bool, paths legacyDNSPaths) (string, bool) {
	canonical, hasCanonical := pathValue(root, paths.canonicalProvider...)
	letsencrypt, hasLetsEncrypt := pathValue(root, paths.letsencrypt...)
	dns01, hasDNS01 := pathValue(root, paths.dns01...)
	provider, changed, handled := migrateCanonicalDNSProvider(root, canonical, hasCanonical, paths)
	if !handled && !secretSource {
		provider, changed, handled = migrateLegacyDNSProviderAliases(root, pending, letsencrypt, dns01, hasLetsEncrypt, hasDNS01, paths)
	}
	if !handled && (secretSource || !hasCanonical && !hasLetsEncrypt && !hasDNS01) && dnsContext != nil {
		provider = dnsContext.provider
		if dnsContext.providerConflict {
			provider = ""
		}
	}
	return provider, changed
}

func migrateCanonicalDNSProvider(root map[string]interface{}, canonical interface{}, hasCanonical bool, paths legacyDNSPaths) (string, bool, bool) {
	if !hasCanonical || isEmptyConfigValue(canonical) {
		return "", false, false
	}
	provider, _ := canonical.(string)
	changed := false
	for _, path := range [][]string{paths.letsencrypt, paths.dns01} {
		if deletePathValue(root, path...) {
			changed = true
		}
	}
	return provider, changed, true
}

func migrateLegacyDNSProviderAliases(root map[string]interface{}, pending map[string]string, letsencrypt, dns01 interface{}, hasLetsEncrypt, hasDNS01 bool, paths legacyDNSPaths) (string, bool, bool) {
	if hasLetsEncrypt && hasDNS01 && !reflect.DeepEqual(letsencrypt, dns01) {
		markConfigMigrationConflict(pending, "server.ssl.dns01.provider", "server.ssl.letsencrypt.provider")
		return "", true, true
	}
	if !hasLetsEncrypt && !hasDNS01 {
		return "", false, false
	}
	value, path := letsencrypt, paths.letsencrypt
	if !hasLetsEncrypt {
		value, path = dns01, paths.dns01
	}
	provider, ok := value.(string)
	if !ok || strings.TrimSpace(provider) == "" || strings.TrimSpace(provider) != provider {
		markConfigMigrationDegraded(pending, strings.Join(path, "."))
		return "", true, true
	}
	setPathValue(root, provider, paths.canonicalProvider...)
	deletePathValue(root, paths.letsencrypt...)
	deletePathValue(root, paths.dns01...)
	return provider, true, true
}

func migrateLegacyDNSCredentials(root map[string]interface{}, pending map[string]string, encryptionKey string, dnsContext *dnsMigrationContext, provider string, paths legacyDNSPaths) bool {
	changed := false
	for _, legacyPath := range paths.legacyCreds {
		if migrateLegacyDNSCredential(root, pending, encryptionKey, dnsContext, provider, paths.canonicalCreds, legacyPath) {
			changed = true
		}
	}
	return changed
}

func migrateLegacyDNSCredential(root map[string]interface{}, pending map[string]string, encryptionKey string, dnsContext *dnsMigrationContext, provider string, canonicalPath, legacyPath []string) bool {
	legacyValue, exists := pathValue(root, legacyPath...)
	if !exists {
		return false
	}
	if provider == "" {
		markConfigMigrationDegraded(pending, strings.Join(legacyPath, "."))
		return true
	}
	encoded, ok := legacyValue.(string)
	if !ok || !strings.HasPrefix(encoded, "enc:v1:") {
		markConfigMigrationDegraded(pending, strings.Join(legacyPath, "."))
		return true
	}
	credentials, ok := decryptLegacyDNSCredential(encoded, encryptionKey)
	if !ok {
		markConfigMigrationDegraded(pending, strings.Join(legacyPath, "."))
		return true
	}
	merged, destinationConflict := mergeLegacyDNSCredentials(root, credentials, dnsContext, encryptionKey, canonicalPath, legacyPath)
	if !merged && destinationConflict {
		markConfigMigrationDegraded(pending, strings.Join(legacyPath, "."), "ssl.letsencrypt.dns_credentials")
		return true
	}
	if !merged {
		markConfigMigrationDegraded(pending, strings.Join(legacyPath, "."))
	}
	return true
}

func decryptLegacyDNSCredential(encoded, encryptionKey string) (map[string]string, bool) {
	plaintext, err := decryptDNSCredential(encoded, encryptionKey)
	if err != nil {
		return nil, false
	}
	var rawCredentials map[string]json.RawMessage
	if err := json.Unmarshal([]byte(plaintext), &rawCredentials); err != nil || rawCredentials == nil {
		return nil, false
	}
	credentials := make(map[string]string, len(rawCredentials))
	for name, rawValue := range rawCredentials {
		var value string
		if name == "" || len(rawValue) == 0 || string(rawValue) == "null" || json.Unmarshal(rawValue, &value) != nil {
			return nil, false
		}
		credentials[name] = value
	}
	return credentials, true
}

func mergeLegacyDNSCredentials(root map[string]interface{}, credentials map[string]string, dnsContext *dnsMigrationContext, encryptionKey string, canonicalPath, legacyPath []string) (bool, bool) {
	currentValue, hasCurrent := pathValue(root, canonicalPath...)
	current, ok := currentValue.(map[string]interface{})
	if hasCurrent && !ok {
		return false, true
	}
	if !ok {
		current = make(map[string]interface{})
	}
	if legacyDNSCredentialsCollide(credentials, current, dnsContext) {
		return false, true
	}
	encrypted, ok := encryptLegacyDNSCredentials(credentials, encryptionKey)
	if !ok {
		return false, false
	}
	for name, value := range encrypted {
		current[name] = value
	}
	setPathValue(root, current, canonicalPath...)
	deletePathValue(root, legacyPath...)
	return true, false
}

func legacyDNSCredentialsCollide(credentials map[string]string, current map[string]interface{}, dnsContext *dnsMigrationContext) bool {
	for name := range credentials {
		if dnsContext != nil {
			if _, exists := dnsContext.credentialNames[name]; exists {
				return true
			}
		}
		if _, exists := current[name]; exists {
			return true
		}
	}
	return false
}

func encryptLegacyDNSCredentials(credentials map[string]string, encryptionKey string) (map[string]interface{}, bool) {
	encryptedCredentials := make(map[string]interface{}, len(credentials))
	for name, value := range credentials {
		encrypted, err := encryptDNSCredential(value, encryptionKey)
		if err != nil {
			return nil, false
		}
		encryptedCredentials[name] = encrypted
	}
	return encryptedCredentials, true
}

func markConfigMigrationConflict(pending map[string]string, keys ...string) {
	pending[configConflictMigrationMarker] = "true"
	if len(keys) > 0 {
		fmt.Fprintf(os.Stderr, "Error: configuration migration could not safely convert %s\n", strings.Join(keys, ", "))
	}
}

func markConfigMigrationDegraded(pending map[string]string, keys ...string) {
	pending[configMigrationDegradedMarker] = "true"
	if len(keys) > 0 {
		fmt.Fprintf(os.Stderr, "Error: configuration migration could not safely convert %s\n", strings.Join(keys, ", "))
	}
}

func migrateLegacySchedulerSchedules(root map[string]interface{}) bool {
	legacy, ok := pathValue(root, "server", "schedule")
	if !ok {
		return false
	}
	legacyTasks, ok := legacy.(map[string]interface{})
	if !ok {
		warnLegacySchedulerSchedule("server.schedule", "malformed legacy scheduler section; preserving the value in the migration backup")
		deletePathValue(root, "server", "schedule")
		return true
	}
	defaults := DefaultAppConfig().Server.Schedule.Tasks
	changed := false
	for id, value := range legacyTasks {
		path := "server.schedule." + id
		schedule, valid := value.(string)
		if _, known := defaults[id]; !known || !valid || !validLegacySchedule(schedule) {
			warnLegacySchedulerSchedule(path, "unknown task or malformed schedule; preserving the value in the migration backup")
			delete(legacyTasks, id)
			changed = true
			continue
		}
		if _, exists := pathValue(root, "scheduler", id, "schedule"); !exists {
			setPathValue(root, schedule, "scheduler", id, "schedule")
		}
		delete(legacyTasks, id)
		changed = true
	}
	if len(legacyTasks) == 0 {
		deletePathValue(root, "server", "schedule")
	}
	return changed
}

func migrateLegacySchedulerLogCompression(root map[string]interface{}) bool {
	legacy, exists := pathValue(root, "scheduler", "log_rotation", "compress")
	if !exists {
		return false
	}
	_, globalExists := pathValue(root, "log", "compress")
	_, auditExists := pathValue(root, "log", "audit", "compress")
	if !globalExists && !auditExists {
		setPathValue(root, legacy, "log", "compress")
	}
	deletePathValue(root, "scheduler", "log_rotation", "compress")
	return true
}

func warnLegacySchedulerSchedule(key, message string) {
	if _, loaded := dropinPathWarnings.LoadOrStore("legacy-scheduler:"+key, struct{}{}); !loaded {
		fmt.Fprintf(os.Stderr, "Warning: %s: %s\n", key, message)
	}
}

func validLegacySchedule(schedule string) bool {
	schedule = strings.TrimSpace(schedule)
	if schedule == "" {
		return false
	}
	if schedule == "@hourly" || schedule == "@daily" || schedule == "@weekly" || schedule == "@monthly" {
		return true
	}
	if strings.HasPrefix(schedule, "@every ") {
		duration, err := time.ParseDuration(strings.TrimPrefix(schedule, "@every "))
		return err == nil && duration >= 10*time.Second
	}
	fields := strings.Fields(schedule)
	if len(fields) != 5 {
		return false
	}
	ranges := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}}
	for index, field := range fields {
		if !validLegacyCronField(field, ranges[index][0], ranges[index][1]) {
			return false
		}
	}
	return true
}

func validLegacyCronField(field string, minimum, maximum int) bool {
	for _, part := range strings.Split(field, ",") {
		base, stepText, hasStep := strings.Cut(part, "/")
		if hasStep {
			step, err := strconv.Atoi(stepText)
			if err != nil || step < 1 {
				return false
			}
		}
		if base == "*" {
			continue
		}
		first, last, isRange := strings.Cut(base, "-")
		start, err := strconv.Atoi(first)
		if err != nil {
			return false
		}
		end := start
		if isRange {
			end, err = strconv.Atoi(last)
			if err != nil {
				return false
			}
		}
		if start < minimum || end > maximum || start > end {
			return false
		}
	}
	return true
}

func migrateLegacyClearSiteData(root map[string]interface{}) bool {
	value, exists := pathValue(root, "server", "security", "headers", "clear_site_data")
	if !exists {
		return false
	}
	if settings, ok := value.(map[string]interface{}); ok {
		canonicalSettings := map[string]struct{}{
			"clear_site_data_on_consent_withdrawal": {},
			"clear_site_data_execution_contexts":    {},
			"clear_site_data_on_token_revocation":   {},
		}
		for key, setting := range settings {
			canonical := "clear_site_data_" + key
			if _, recognized := canonicalSettings[canonical]; !recognized {
				continue
			}
			if _, exists := pathValue(root, "web", "headers", canonical); !exists {
				setPathValue(root, setting, "web", "headers", canonical)
			}
		}
	}
	deletePathValue(root, "server", "security", "headers")
	return true
}

func migrateLegacyNEL(root map[string]interface{}) bool {
	value, exists := pathValue(root, "server", "security", "nel")
	if !exists {
		return false
	}
	if settings, ok := value.(map[string]interface{}); ok {
		for key, setting := range settings {
			canonical := "nel_" + key
			switch canonical {
			case "nel_enabled", "nel_max_age_seconds", "nel_include_subdomains", "nel_sample_rate":
				if _, exists := pathValue(root, "web", "headers", canonical); !exists {
					setPathValue(root, setting, "web", "headers", canonical)
				}
			}
		}
	}
	deletePathValue(root, "server", "security", "nel")
	return true
}

func migrateCanonicalLegacyKeys(root map[string]interface{}) bool {
	migration := canonicalLegacyMigration{root: root}
	migration.migrateLogSettings()
	migration.migrateDatabaseSettings()
	migration.migrateNotificationSettings()
	migration.migrateMetricTokens()
	migration.migrateLokiSettings()
	return migration.changed
}

type canonicalLegacyMigration struct {
	root    map[string]interface{}
	changed bool
}

func (migration *canonicalLegacyMigration) move(from, to []string) {
	if moveConfigPath(migration.root, from, to, false) {
		migration.changed = true
	}
}

func (migration *canonicalLegacyMigration) migrateLogSettings() {
	if moveConfigTree(migration.root, []string{"log", "loki"}, []string{"log", "remote", "loki"}) {
		migration.changed = true
	}
	for _, kind := range []string{"access", "server", "error", "audit", "security", "auth", "app", "debug"} {
		for _, alias := range []struct{ from, to string }{{"filename", "file"}, {"format", "type"}} {
			migration.move([]string{"log", kind, alias.from}, []string{"log", kind, alias.to})
		}
	}
}

func (migration *canonicalLegacyMigration) migrateDatabaseSettings() {
	migration.move([]string{"db", "type"}, []string{"db", "driver"})
	primary, ok := pathValue(migration.root, "db", "primary")
	settings, isMap := primary.(map[string]interface{})
	if ok && isMap {
		for key, value := range settings {
			if _, exists := pathValue(migration.root, "db", key); !exists {
				setPathValue(migration.root, value, "db", key)
			}
		}
		deletePathValue(migration.root, "db", "primary")
		migration.changed = true
	}
	migration.move([]string{"backup", "encryption_password"}, []string{"backup", "encryption", "password"})
}

func (migration *canonicalLegacyMigration) migrateNotificationSettings() {
	for _, key := range []string{"host", "port", "username", "password", "tls"} {
		migration.move([]string{"notify", "email", "smtp", key}, []string{"notify", "email", "smtp_" + key})
	}
	migration.move([]string{"notify", "email", "from", "name"}, []string{"notify", "email", "from_name"})
	migration.move([]string{"notify", "email", "from", "email"}, []string{"notify", "email", "from_email"})
	if events, ok := pathValue(migration.root, "notify", "email", "events"); ok {
		if settings, isMap := events.(map[string]interface{}); isMap {
			for key := range settings {
				migration.move([]string{"notify", "email", "events", key}, []string{"notify", "email", "events_" + key})
			}
			if len(settings) == 0 {
				deletePathValue(migration.root, "notify", "email", "events")
			}
		}
	}
}

func (migration *canonicalLegacyMigration) migrateMetricTokens() {
	if authTokens, ok := pathValue(migration.root, "metrics", "auth", "tokens"); ok {
		if tokens, isMap := authTokens.(map[string]interface{}); isMap {
			for service, value := range tokens {
				migration.migrateMetricToken(service, value)
				deletePathValue(migration.root, "metrics", "auth", "tokens", service)
				migration.changed = true
			}
			if len(tokens) == 0 {
				deletePathValue(migration.root, "metrics", "auth", "tokens")
			}
		}
	}
	if value, ok := pathValue(migration.root, "metrics", "loki", "token"); ok {
		if _, isMap := value.(map[string]interface{}); !isMap {
			migration.move([]string{"metrics", "loki", "token"}, []string{"metrics", "loki", "token", "push"})
		}
	}
}

func (migration *canonicalLegacyMigration) migrateMetricToken(service string, value interface{}) {
	target := []string{"metrics", service, "token"}
	if service == "loki" {
		target = []string{"metrics", "loki", "token", "pull"}
	}
	if _, exists := pathValue(migration.root, target...); !exists {
		setPathValue(migration.root, value, target...)
	}
}

func (migration *canonicalLegacyMigration) migrateLokiSettings() {
	remote, ok := pathValue(migration.root, "log", "remote")
	sinks, isMap := remote.(map[string]interface{})
	if !ok || !isMap {
		return
	}
	loki, isMap := sinks["loki"].(map[string]interface{})
	if !isMap {
		return
	}
	migration.migrateLokiAliases(loki)
	migration.migrateLokiAuth(loki)
	migration.migrateLokiFields(loki)
	if len(loki) == 0 {
		delete(sinks, "loki")
	}
	if len(sinks) == 0 {
		deletePathValue(migration.root, "log", "remote")
	}
}

func (migration *canonicalLegacyMigration) migrateLokiAliases(loki map[string]interface{}) {
	for _, alias := range []struct{ from, to string }{{"push_url", "url"}, {"tenant_id", "tenant"}, {"forward_debug", "debug"}, {"auth_bearer_token", "token.push"}} {
		if value, exists := loki[alias.from]; exists {
			targetPath := append([]string{"metrics", "loki"}, strings.Split(alias.to, ".")...)
			if _, canonicalExists := pathValue(migration.root, targetPath...); !canonicalExists {
				setPathValue(migration.root, value, targetPath...)
			}
			delete(loki, alias.from)
			migration.changed = true
		}
	}
}

func (migration *canonicalLegacyMigration) migrateLokiAuth(loki map[string]interface{}) {
	auth, isMap := loki["auth"].(map[string]interface{})
	if !isMap {
		return
	}
	for _, alias := range []struct{ from, to string }{{"bearer_token", "token.push"}, {"username", "username"}, {"password", "password"}} {
		if value, exists := auth[alias.from]; exists {
			path := append([]string{"metrics", "loki"}, strings.Split(alias.to, ".")...)
			if _, canonicalExists := pathValue(migration.root, path...); !canonicalExists {
				setPathValue(migration.root, value, path...)
			}
			delete(auth, alias.from)
			migration.changed = true
		}
	}
	if len(auth) == 0 {
		delete(loki, "auth")
	}
}

func (migration *canonicalLegacyMigration) migrateLokiFields(loki map[string]interface{}) {
	for _, field := range []string{"enabled", "labels", "batch_size", "flush_interval", "queue_capacity"} {
		if value, exists := loki[field]; exists {
			if _, canonicalExists := pathValue(migration.root, "metrics", "loki", field); !canonicalExists {
				setPathValue(migration.root, value, "metrics", "loki", field)
			}
			delete(loki, field)
			migration.changed = true
		}
	}
}

func sanitizeSchedulerTasks(root map[string]interface{}) bool {
	changed := false
	if scheduler, ok := pathValue(root, "server", "scheduler"); ok {
		if settings, ok := scheduler.(map[string]interface{}); ok {
			for key := range settings {
				if key != "timezone" && key != "catch_up_window" && key != "tasks" {
					delete(settings, key)
					changed = true
				}
			}
		}
	}
	tasks, ok := pathValue(root, "server", "scheduler", "tasks")
	if !ok {
		return changed
	}
	taskMap, ok := tasks.(map[string]interface{})
	if !ok {
		deletePathValue(root, "server", "scheduler", "tasks")
		return true
	}
	for name, value := range taskMap {
		settings, isMap := value.(map[string]interface{})
		if !isMap {
			delete(taskMap, name)
			changed = true
			continue
		}
		allowed := map[string]bool{"enabled": true, "schedule": true, "retry_on_fail": true, "retry_delay": true, "timeout": true}
		for key := range settings {
			if !allowed[key] {
				delete(settings, key)
				changed = true
			}
		}
		if defaultTask, exists := DefaultAppConfig().Server.Schedule.Tasks[name]; exists {
			encoded, err := marshalYAML(settings)
			if err == nil {
				configured := defaultTask
				if yaml.Unmarshal(encoded, &configured) == nil && reflect.DeepEqual(configured, defaultTask) {
					delete(taskMap, name)
					changed = true
				}
			}
		}
	}
	return changed
}

func htmlEscape(value string) string {
	return html.EscapeString(value)
}

func extractSecretSettings(root map[string]interface{}) map[string]interface{} {
	secrets := make(map[string]interface{})
	extractLegacySecretPaths(root, secrets)
	extractLegacyContactWebhooks(root, secrets)
	extractCredentialURLs(root, secrets, [][]string{{"server", "database", "url"}, {"server", "cache", "url"}, {"db", "url"}, {"cache", "url"}})
	return secrets
}

func extractLegacySecretPaths(root, secrets map[string]interface{}) {
	extractDNSCredentialSettings(root, secrets, []string{"server", "ssl", "letsencrypt", "dns_credentials"})
	extractDNSCredentialSettings(root, secrets, []string{"ssl", "letsencrypt", "dns_credentials"})
	for _, path := range [][]string{
		{"server", "token"}, {"server", "security", "encryption_key"}, {"server", "security", "encryption_key_version"},
		{"security", "encryption_key"}, {"security", "encryption_key_version"},
		{"server", "notifications", "email", "smtp", "password"}, {"server", "cache", "password"},
		{"notify", "email", "smtp_password"}, {"cache", "password"},
		{"server", "database", "password"}, {"server", "database", "token"}, {"server", "pages", "contact", "captcha_secret_key"},
		{"db", "password"}, {"db", "token"}, {"page", "contact", "captcha_secret_key"},
		{"data", "cve", "api_key"}, {"server", "backup", "encryption_password"},
		{"backup", "encryption", "password"}, {"backup", "encryption_password"},
		{"server", "metrics", "auth", "tokens", "prometheus"}, {"server", "metrics", "auth", "tokens", "grafana"},
		{"metrics", "prometheus", "token"}, {"metrics", "grafana", "token"}, {"metrics", "loki", "token", "pull"},
		{"server", "metrics", "auth", "tokens", "loki"},
		{"server", "logs", "remote", "loki", "auth", "bearer_token"},
		{"server", "logs", "remote", "loki", "auth", "username"},
		{"server", "logs", "remote", "loki", "auth", "password"},
		{"metrics", "loki", "token", "push"}, {"metrics", "loki", "username"}, {"metrics", "loki", "password"},
		{"server", "contact", "admin", "webhooks"}, {"server", "contact", "security", "webhooks"},
		{"server", "contact", "abuse", "webhooks"}, {"server", "contact", "general", "webhooks"},
		{"contact", "admin", "webhooks"}, {"contact", "security", "webhooks"},
		{"contact", "abuse", "webhooks"}, {"contact", "general", "webhooks"},
	} {
		if value, ok := pathValue(root, path...); ok {
			secretPath := path
			if len(path) == 4 && path[0] == "server" && path[1] == "ssl" && path[2] == "letsencrypt" && path[3] == "dns_credentials" {
				secretPath = path[1:]
			}
			setPathValue(secrets, value, secretPath...)
			deletePathValue(root, path...)
		}
	}
}

func extractDNSCredentialSettings(root, secrets map[string]interface{}, path []string) {
	value, exists := pathValue(root, path...)
	credentials, ok := value.(map[string]interface{})
	if !exists || !ok {
		return
	}
	secretCredentials := make(map[string]interface{}, len(credentials))
	for name, credential := range credentials {
		if name != "DNSUPDATE_TSIG_FILE" {
			secretCredentials[name] = credential
		}
	}
	if len(secretCredentials) > 0 {
		secretPath := path
		if len(path) == 4 && path[0] == "server" {
			secretPath = path[1:]
		}
		setPathValue(secrets, secretCredentials, secretPath...)
	}
	if len(secretCredentials) == 0 {
		return
	}
	if len(credentials) == len(secretCredentials) {
		deletePathValue(root, path...)
		return
	}
	for name := range secretCredentials {
		delete(credentials, name)
	}
}

func extractLegacyContactWebhooks(root, secrets map[string]interface{}) {
	for _, role := range []string{"admin", "security", "abuse", "general"} {
		value, exists := pathValue(root, "contact", role)
		settings, ok := value.(map[string]interface{})
		if !exists || !ok {
			continue
		}
		for key, value := range settings {
			if !strings.HasPrefix(key, "webhooks_") {
				continue
			}
			setPathValue(secrets, value, "contact", role, key)
			delete(settings, key)
		}
	}
}

func extractCredentialURLs(root, secrets map[string]interface{}, paths [][]string) {
	for _, path := range paths {
		value, ok := pathValue(root, path...)
		connectionURL, isString := value.(string)
		if !ok || !isString || !connectionURLHasCredential(connectionURL) {
			continue
		}
		setPathValue(secrets, connectionURL, path...)
		deletePathValue(root, path...)
	}
}

func connectionURLHasCredential(raw string) bool {
	if strings.Contains(raw, "://") {
		return connectionurl.HasPassword(raw)
	}
	if nativeConnectionHasPassword(raw) {
		return true
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nativeConnectionHasPassword(raw)
	}
	if parsed.Scheme == "" {
		return nativeConnectionHasPassword(raw)
	}
	if parsed.User != nil {
		if password, ok := parsed.User.Password(); ok && password != "" {
			return true
		}
	}
	for key, values := range parsed.Query() {
		switch strings.ToLower(key) {
		case "password", "pwd", "token", "authtoken":
			for _, value := range values {
				if value != "" {
					return true
				}
			}
		}
	}
	return false
}
