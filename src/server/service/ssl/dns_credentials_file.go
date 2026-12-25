// SPDX-License-Identifier: MIT
package ssl

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var bindKeyPattern = regexp.MustCompile(`(?s)^key\s+"([^"\r\n]+)"\s*\{(.*)\}\s*;?\s*$`)
var bindAlgorithmPattern = regexp.MustCompile(`(?i)\balgorithm\s+([^;\s]+)\s*;`)
var bindSecretPattern = regexp.MustCompile(`(?i)\bsecret\s+"([^"\r\n]+)"\s*;`)

// ReadRFC2136CredentialFile reads a BIND TSIG key or certbot RFC 2136 file.
// The returned boolean reports group or other read permission bits.
func ReadRFC2136CredentialFile(configDir, configuredPath string) (map[string]string, bool, error) {
	path := configuredPath
	if !filepath.IsAbs(path) {
		path = filepath.Join(configDir, "ssl", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, fmt.Errorf("missing")
		}
		return nil, false, fmt.Errorf("unreadable")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("symlink")
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("nonregular")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("unreadable")
	}
	defer func() { _ = file.Close() }()
	openedInfo, err := file.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("unreadable")
	}
	currentInfo, err := os.Lstat(path)
	if err != nil || currentInfo.Mode()&os.ModeSymlink != 0 || !currentInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || !os.SameFile(openedInfo, currentInfo) {
		return nil, false, fmt.Errorf("changed")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, false, fmt.Errorf("unreadable")
	}
	readableByGroupOrOther := info.Mode().Perm()&0044 != 0
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "key ") {
		credentials, parseErr := parseBINDTSIGKey(trimmed)
		return credentials, readableByGroupOrOther, parseErr
	}
	if strings.Contains(trimmed, "dns_rfc2136_") {
		credentials, parseErr := parseCertbotRFC2136(trimmed)
		return credentials, readableByGroupOrOther, parseErr
	}
	return nil, readableByGroupOrOther, fmt.Errorf("unknown_format")
}

func parseBINDTSIGKey(contents string) (map[string]string, error) {
	match := bindKeyPattern.FindStringSubmatch(contents)
	if len(match) != 3 {
		return nil, fmt.Errorf("invalid")
	}
	body := match[2]
	algorithmMatch := bindAlgorithmPattern.FindStringSubmatch(body)
	secretMatch := bindSecretPattern.FindStringSubmatch(body)
	if len(algorithmMatch) != 2 || len(secretMatch) != 2 || !validTSIGSecret(secretMatch[1]) {
		return nil, fmt.Errorf("invalid")
	}
	algorithm, err := normalizeTSIGAlgorithm(algorithmMatch[1])
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"DNSUPDATE_TSIG_KEY":       match[1],
		"DNSUPDATE_TSIG_SECRET":    secretMatch[1],
		"DNSUPDATE_TSIG_ALGORITHM": algorithm,
	}, nil
}

func parseCertbotRFC2136(contents string) (map[string]string, error) {
	values := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(contents))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if strings.HasPrefix(name, "dns_rfc2136_") {
			values[name] = strings.Trim(value, "\"'")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("invalid")
	}
	return certbotRFC2136Credentials(values)
}

func certbotRFC2136Credentials(values map[string]string) (map[string]string, error) {
	for _, required := range []string{"dns_rfc2136_server", "dns_rfc2136_name", "dns_rfc2136_secret"} {
		if strings.TrimSpace(values[required]) == "" {
			return nil, fmt.Errorf("missing_entry")
		}
	}
	if !validTSIGSecret(values["dns_rfc2136_secret"]) {
		return nil, fmt.Errorf("invalid")
	}
	algorithmName := values["dns_rfc2136_algorithm"]
	if algorithmName == "" {
		return nil, fmt.Errorf("unsupported_algorithm")
	}
	algorithm, err := normalizeTSIGAlgorithm(algorithmName)
	if err != nil {
		return nil, err
	}
	nameserver, err := certbotRFC2136Nameserver(values)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"DNSUPDATE_TSIG_KEY":       values["dns_rfc2136_name"],
		"DNSUPDATE_TSIG_SECRET":    values["dns_rfc2136_secret"],
		"DNSUPDATE_TSIG_ALGORITHM": algorithm,
		"DNSUPDATE_NAMESERVER":     nameserver,
	}, nil
}

func certbotRFC2136Nameserver(values map[string]string) (string, error) {
	server := values["dns_rfc2136_server"]
	port := values["dns_rfc2136_port"]
	if port == "" {
		port = "53"
	}
	portNumber, err := strconv.Atoi(port)
	host := strings.Trim(server, "[]")
	if err != nil || portNumber < 1 || portNumber > 65535 || host == "" {
		return "", fmt.Errorf("invalid")
	}
	return net.JoinHostPort(host, port), nil
}

func normalizeTSIGAlgorithm(value string) (string, error) {
	algorithm := strings.ToLower(strings.TrimSpace(value))
	algorithm = strings.TrimSuffix(algorithm, ".")
	if !strings.HasPrefix(algorithm, "hmac-") {
		algorithm = "hmac-" + algorithm
	}
	switch algorithm {
	case "hmac-sha256", "hmac-sha384", "hmac-sha512", "hmac-sha224", "hmac-sha1":
		return algorithm + ".", nil
	default:
		return "", fmt.Errorf("unsupported_algorithm")
	}
}

func validTSIGSecret(secret string) bool {
	if strings.TrimSpace(secret) == "" {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(secret)
	return err == nil
}
