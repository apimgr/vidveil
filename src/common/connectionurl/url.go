// SPDX-License-Identifier: MIT
// Package connectionurl handles database URL user information that may contain
// literal characters which the standard URL parser requires callers to escape.
package connectionurl

import (
	"net/url"
	"strconv"
	"strings"
)

// NormalizeUserInfo percent-encodes URL user information while leaving the
// caller's host, path, and query untouched.
func NormalizeUserInfo(raw string) string {
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd < 1 {
		return raw
	}
	userinfoStart := schemeEnd + 3
	for searchFrom := userinfoStart; searchFrom < len(raw); {
		relativeAt := strings.IndexByte(raw[searchFrom:], '@')
		if relativeAt < 0 {
			break
		}
		at := searchFrom + relativeAt
		searchFrom = at + 1
		authorityEnd := len(raw)
		if offset := strings.IndexAny(raw[at+1:], "/?#"); offset >= 0 {
			authorityEnd = at + 1 + offset
		}
		host := raw[at+1 : authorityEnd]
		parsed, err := url.Parse("connection://" + host + "/")
		unixSocket := strings.EqualFold(raw[:schemeEnd], "unix") && host == ""
		if err != nil || (!unixSocket && parsed.Hostname() == "") || parsed.User != nil || strings.ContainsAny(host, " \t\r\n") || strings.HasSuffix(host, ":") {
			continue
		}
		if port := parsed.Port(); port != "" {
			portNumber, portErr := strconv.Atoi(port)
			if portErr != nil || portNumber < 1 || portNumber > 65535 {
				continue
			}
		}
		username, password, hasPassword := strings.Cut(raw[userinfoStart:at], ":")
		if !hasPassword {
			password = ""
		}
		username = decodeComponent(username)
		password = decodeComponent(password)
		userinfo := url.User(username)
		if hasPassword {
			userinfo = url.UserPassword(username, password)
		}
		return raw[:userinfoStart] + userinfo.String() + raw[at:]
	}
	return raw
}

// HasPassword reports whether a URL has a nonempty password or credential
// query value. It accepts literal reserved characters in user information.
func HasPassword(raw string) bool {
	parsed, err := url.Parse(NormalizeUserInfo(raw))
	if err != nil {
		return false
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

func decodeComponent(value string) string {
	var decoded strings.Builder
	decoded.Grow(len(value))
	for index := 0; index < len(value); index++ {
		if value[index] == '%' && index+2 < len(value) {
			if high, ok := fromHex(value[index+1]); ok {
				if low, ok := fromHex(value[index+2]); ok {
					decoded.WriteByte(high<<4 | low)
					index += 2
					continue
				}
			}
		}
		decoded.WriteByte(value[index])
	}
	return decoded.String()
}

func fromHex(value byte) (byte, bool) {
	switch {
	case value >= '0' && value <= '9':
		return value - '0', true
	case value >= 'a' && value <= 'f':
		return value - 'a' + 10, true
	case value >= 'A' && value <= 'F':
		return value - 'A' + 10, true
	default:
		return 0, false
	}
}
