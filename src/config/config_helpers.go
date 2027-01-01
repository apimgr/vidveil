// SPDX-License-Identifier: MIT
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/connectionurl"
)

const serverConfigHeader = "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n"

const CurrentSpecVersion = "202701010244"
const SpecResetCutoff = "202612311211"
const AppReset = true
const AppResetCutoff = "202701010808"
const AppResetFloor = ""

func SpecResetEnabled() bool {
	return specResetEnabled(AppReset, AppResetFloor)
}

func specResetEnabled(appReset bool, resetFloor string) bool {
	return appReset || validSpecVersion(resetFloor)
}

func SpecVersionRequiredAt(now time.Time) string {
	required := SpecResetCutoff
	if AppReset && validSpecVersion(AppResetCutoff) && AppResetCutoff <= now.UTC().Format("200601021504") && AppResetCutoff > required {
		required = AppResetCutoff
	}
	if validSpecVersion(AppResetFloor) && AppResetFloor > required {
		required = AppResetFloor
	}
	return required
}

func SpecVersionToRecord(now time.Time) string {
	recorded := CurrentSpecVersion
	required := SpecVersionRequiredAt(now)
	if required > recorded {
		recorded = required
	}
	return recorded
}

func SpecVersionRequiresReset(value string) bool {
	return specVersionRequiresResetAt(value, time.Now())
}

func specVersionRequiresResetAt(value string, now time.Time) bool {
	recorded := strings.TrimSpace(value)
	return !validSpecVersion(recorded) || recorded < SpecVersionRequiredAt(now)
}

func configDropinDir(configDir string) (string, error) {
	dir := filepath.Join(configDir, "server.d")
	info, err := os.Stat(dir)
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect %s: %w", dir, err)
	}
	if err == nil && !info.IsDir() {
		return "", fmt.Errorf("%s must be a directory", dir)
	}
	return dir, nil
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
	if len(path) == 0 {
		return
	}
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

func extractSecretSettings(root map[string]interface{}) map[string]interface{} {
	secrets := make(map[string]interface{})
	for _, path := range [][]string{
		{"server", "operator_token"},
		{"security", "encryption_key"}, {"security", "encryption_key_version"},
		{"notify", "email", "smtp", "password"},
		{"notify", "email", "smtp_password"},
		{"db", "cache", "password"}, {"db", "password"}, {"db", "token"},
		{"page", "contact", "captcha", "secret_key"},
		{"backup", "encryption", "password"},
		{"metric", "prometheus", "token"}, {"metric", "grafana", "token"},
		{"metric", "loki", "status_token"}, {"metric", "loki", "push_token"},
		{"metric", "loki", "password"},
		{"metrics", "prometheus", "token"}, {"metrics", "grafana", "token"},
		{"metrics", "loki", "status_token"}, {"metrics", "loki", "push_token"},
		{"metrics", "loki", "password"},
	} {
		if value, ok := pathValue(root, path...); ok {
			setPathValue(secrets, value, path...)
			deletePathValue(root, path...)
		}
	}
	extractDNSCredentialSettings(root, secrets, []string{"ssl", "letsencrypt", "dns", "credentials"})
	extractCredentialURLs(root, secrets, [][]string{{"db", "url"}, {"db", "cache", "url"}})
	for _, role := range []string{"admin", "security", "abuse", "general"} {
		for _, name := range []string{"telegram", "discord", "slack", "generic"} {
			for _, suffix := range []string{"", "_secret"} {
				key := "webhooks_" + name + suffix
				path := []string{"contact", role, key}
				if value, ok := pathValue(root, path...); ok {
					setPathValue(secrets, value, path...)
					deletePathValue(root, path...)
				}
			}
		}
	}
	return secrets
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
	if len(secretCredentials) == 0 {
		return
	}
	setPathValue(secrets, secretCredentials, path...)
	if len(credentials) == len(secretCredentials) {
		deletePathValue(root, path...)
		return
	}
	for name := range secretCredentials {
		delete(credentials, name)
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
	if err != nil || parsed.Scheme == "" {
		return false
	}
	if parsed.User != nil {
		password, ok := parsed.User.Password()
		if ok && password != "" {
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
