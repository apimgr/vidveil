// SPDX-License-Identifier: MIT
// AI.md PART 11: Security & Logging with Built-in Rotation
package logging

import (
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/common/outsan"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	chiMiddleware "github.com/go-chi/chi/v5/middleware"
)

// RotationInterval represents time-based rotation intervals
type RotationInterval int

// ConsoleMu is the shared console lock used by banner rendering and log output.
var ConsoleMu = &terminal.ConsoleMu

var consoleLoggerOnce sync.Once

type lockedConsoleWriter struct {
	writer io.Writer
}

func (w lockedConsoleWriter) Write(data []byte) (int, error) {
	ConsoleMu.Lock()
	defer ConsoleMu.Unlock()
	return w.writer.Write(data)
}

// UseLockedConsoleLogger makes standard log lines share the banner write lock.
func UseLockedConsoleLogger() {
	consoleLoggerOnce.Do(func() {
		logger := log.Default()
		logger.SetOutput(lockedConsoleWriter{writer: os.Stderr})
	})
}

const (
	RotationNone RotationInterval = iota
	RotationHourly
	RotationDaily
	RotationWeekly
	RotationMonthly
)

// RotatingFile implements io.Writer with automatic rotation
// AI.md PART 11: Built-in rotation support (no external logrotate needed)
type RotatingFile struct {
	mu         sync.Mutex
	path       string
	archiveDir string
	auditLog   bool
	file       *os.File
	// Max size in bytes before rotation
	maxSize int64
	// Time-based rotation interval
	interval RotationInterval
	// Whether to gzip rotated files
	compress bool
	// Current file size
	currentSize int64
	// Last rotation time
	lastRotation time.Time
	// Number of rotated files to keep (0 = delete immediately)
	keepCount    int
	keepDuration time.Duration
	keepForever  bool
	// Mode used when creating/reopening the file (0 defaults to 0644)
	fileMode     os.FileMode
	beforeRotate func() error
}

// RotationConfig holds rotation settings per PART 11
type RotationConfig struct {
	ArchiveDir string
	// e.g., "50MB", "100KB"
	MaxSize     string
	DisableSize bool
	// e.g., "daily", "weekly", "hourly"
	Interval string
	// Whether to gzip rotated files
	Compress bool
	// Number of rotated files to keep (0 = delete immediately)
	Keep        int
	KeepFor     time.Duration
	KeepForever bool
	// File mode for the log file (0 defaults to 0644). PART 11 requires
	// audit.log at 0640; other logs default to 0644.
	FileMode os.FileMode
}

// NewRotatingFile creates a new rotating file writer
func NewRotatingFile(path string, cfg RotationConfig) (*RotatingFile, error) {
	rf := newRotatingFileState(path, cfg)
	if err := prepareRotatingFileDirectories(rf); err != nil {
		return nil, err
	}
	if err := openRotatingFile(rf); err != nil {
		return nil, err
	}
	if rf.keepCount > 0 || rf.keepDuration > 0 || rf.keepForever {
		go rf.cleanupOldFiles()
	}
	return rf, nil
}

func newRotatingFileState(path string, cfg RotationConfig) *RotatingFile {
	rf := &RotatingFile{
		path:         path,
		archiveDir:   cfg.ArchiveDir,
		compress:     cfg.Compress,
		keepCount:    cfg.Keep,
		keepDuration: cfg.KeepFor,
		keepForever:  cfg.KeepForever,
		lastRotation: time.Now().UTC(),
		fileMode:     cfg.FileMode,
	}

	// Default file mode per PART 11 (audit.log is set to 0640 by its caller)
	if rf.fileMode == 0 {
		rf.fileMode = 0644
	}

	// Parse max size (e.g., "50MB", "100KB")
	rf.maxSize = parseSize(cfg.MaxSize)
	// Default 50MB
	if rf.maxSize == 0 && !cfg.DisableSize {
		rf.maxSize = 50 * 1024 * 1024
	}

	rf.interval = parseInterval(cfg.Interval)
	return rf
}

func prepareRotatingFileDirectories(rf *RotatingFile) error {
	dir := filepath.Dir(rf.path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if rf.archiveDir == "" {
		rf.archiveDir = dir
	}
	if err := os.MkdirAll(rf.archiveDir, 0755); err != nil {
		return err
	}
	return nil
}

func openRotatingFile(rf *RotatingFile) error {
	f, err := os.OpenFile(rf.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rf.fileMode)
	if err != nil {
		return err
	}
	rf.file = f

	// Get current file size
	if info, err := f.Stat(); err == nil {
		rf.currentSize = info.Size()
	}
	return nil
}

// parseSize parses size string like "50MB", "100KB" to bytes
func parseSize(s string) int64 {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0
	}

	var multiplier int64 = 1
	if strings.HasSuffix(s, "GB") {
		multiplier = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "GB")
	} else if strings.HasSuffix(s, "MB") {
		multiplier = 1024 * 1024
		s = strings.TrimSuffix(s, "MB")
	} else if strings.HasSuffix(s, "KB") {
		multiplier = 1024
		s = strings.TrimSuffix(s, "KB")
	} else if strings.HasSuffix(s, "B") {
		s = strings.TrimSuffix(s, "B")
	}

	val, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return val * multiplier
}

// parseInterval parses interval string to RotationInterval
func parseInterval(s string) RotationInterval {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "hourly":
		return RotationHourly
	case "daily":
		return RotationDaily
	case "weekly":
		return RotationWeekly
	case "monthly":
		return RotationMonthly
	default:
		return RotationNone
	}
}

// Write implements io.Writer with automatic rotation check
func (rf *RotatingFile) Write(p []byte) (n int, err error) {
	rf.mu.Lock()
	defer rf.mu.Unlock()

	// Check if rotation is needed (size OR time, whichever comes first per PART 11)
	if rf.needsRotation() {
		if err := rf.rotate(); err != nil {
			// Log rotation error but continue writing
			fmt.Fprintf(os.Stderr, "log rotation error: %v\n", err)
		}
	}

	n, err = rf.file.Write(p)
	rf.currentSize += int64(n)
	return n, err
}

func (rf *RotatingFile) Sync() error {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.file == nil {
		return os.ErrClosed
	}
	return rf.file.Sync()
}

// needsRotation checks if rotation is needed based on size or time
func (rf *RotatingFile) needsRotation() bool {
	// Size-based check
	if rf.maxSize > 0 && rf.currentSize >= rf.maxSize {
		return true
	}

	// Time-based check
	now := time.Now().UTC()
	lastRotation := rf.lastRotation.UTC()
	switch rf.interval {
	case RotationHourly:
		return now.Hour() != lastRotation.Hour() || now.Day() != lastRotation.Day()
	case RotationDaily:
		return now.YearDay() != lastRotation.YearDay() || now.Year() != lastRotation.Year()
	case RotationWeekly:
		_, lastWeek := lastRotation.ISOWeek()
		_, thisWeek := now.ISOWeek()
		return thisWeek != lastWeek || now.Year() != lastRotation.Year()
	case RotationMonthly:
		return now.Month() != lastRotation.Month() || now.Year() != lastRotation.Year()
	}

	return false
}

// rotate performs log rotation
func (rf *RotatingFile) rotate() error {
	if rf.beforeRotate != nil {
		if err := rf.beforeRotate(); err != nil {
			return fmt.Errorf("prepare audit log rotation: %w", err)
		}
	}
	// Close current file
	if rf.file != nil {
		if err := rf.file.Close(); err != nil {
			return fmt.Errorf("close log before rotation: %w", err)
		}
	}
	rotatedPath := rf.rotatedFilePath()
	if err := rf.renameCurrentLog(rotatedPath); err != nil {
		return err
	}
	rf.scheduleRotatedLogCleanup(rotatedPath)
	return rf.openCurrentLog()
}

func (rf *RotatingFile) rotatedFilePath() string {
	timestamp := time.Now().UTC().Format("20060102-150405")
	if rf.auditLog || filepath.Base(rf.path) == "audit.log" {
		timestamp = time.Now().UTC().Format("2006-01-02")
	}
	rotatedPath := filepath.Join(rf.archiveDir, filepath.Base(rf.path)+"."+timestamp)
	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath += "-" + time.Now().UTC().Format("150405")
	}
	return rotatedPath
}

func (rf *RotatingFile) renameCurrentLog(rotatedPath string) error {
	if err := os.Rename(rf.path, rotatedPath); err != nil {
		if f, openErr := os.OpenFile(rf.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rf.fileMode); openErr == nil {
			rf.file = f
		}
		return err
	}
	return nil
}

func (rf *RotatingFile) scheduleRotatedLogCleanup(rotatedPath string) {
	if rf.compress {
		go func() {
			rf.compressFile(rotatedPath)
			if rf.keepCount > 0 || rf.keepDuration > 0 || rf.keepForever {
				rf.cleanupOldFiles()
			}
		}()
	} else if rf.keepCount == 0 && rf.keepDuration == 0 && !rf.keepForever {
		// Delete immediately if not keeping rotated files (PART 11 default)
		go func() { _ = os.Remove(rotatedPath) }()
	} else if rf.keepCount > 0 || rf.keepDuration > 0 {
		go rf.cleanupOldFiles()
	}
}

func (rf *RotatingFile) openCurrentLog() error {
	f, err := os.OpenFile(rf.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rf.fileMode)
	if err != nil {
		return err
	}

	rf.file = f
	rf.currentSize = 0
	rf.lastRotation = time.Now().UTC()
	return nil
}

// compressFile compresses a rotated log file
func (rf *RotatingFile) compressFile(path string) {
	// Open source file
	src, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = src.Close() }()

	// Create gzip file
	dst, err := os.Create(path + ".gz")
	if err != nil {
		return
	}
	defer func() { _ = dst.Close() }()

	// Write compressed data
	gz := gzip.NewWriter(dst)
	if _, err := io.Copy(gz, src); err != nil {
		_ = gz.Close()
		_ = os.Remove(path + ".gz")
		return
	}
	if err := gz.Close(); err != nil {
		_ = os.Remove(path + ".gz")
		return
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(path + ".gz")
		return
	}

	// Remove original after successful compression
	if err := os.Remove(path); err != nil {
		return
	}

	// If not keeping files, remove compressed too (PART 11 default)
	if rf.keepCount == 0 && rf.keepDuration == 0 && !rf.keepForever {
		_ = os.Remove(path + ".gz")
	}
}

// cleanupOldFiles removes rotated files beyond keepCount
func (rf *RotatingFile) cleanupOldFiles() {
	if rf.keepForever {
		return
	}
	dir := rf.archiveDir
	if dir == "" {
		dir = filepath.Dir(rf.path)
	}
	files, err := listRotatedFiles(dir, filepath.Base(rf.path)+".*")
	if err != nil {
		return
	}
	if rf.keepDuration > 0 {
		removeExpiredRotatedFiles(files, time.Now().Add(-rf.keepDuration))
		return
	}
	removeExcessRotatedFiles(files, rf.keepCount)
}

type rotatedLogFile struct {
	path    string
	modTime time.Time
}

func listRotatedFiles(dir, pattern string) ([]rotatedLogFile, error) {
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return nil, err
	}
	files := make([]rotatedLogFile, 0, len(matches))
	for _, match := range matches {
		if info, err := os.Stat(match); err == nil {
			files = append(files, rotatedLogFile{path: match, modTime: info.ModTime()})
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].modTime.Before(files[j].modTime) })
	return files, nil
}

func removeExpiredRotatedFiles(files []rotatedLogFile, cutoff time.Time) {
	for _, file := range files {
		if file.modTime.Before(cutoff) {
			_ = os.Remove(file.path)
		}
	}
}

func removeExcessRotatedFiles(files []rotatedLogFile, keepCount int) {
	if len(files) > keepCount {
		for i := 0; i < len(files)-keepCount; i++ {
			_ = os.Remove(files[i].path)
		}
	}
}

// Close closes the rotating file
func (rf *RotatingFile) Close() error {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.file != nil {
		return rf.file.Close()
	}
	return nil
}

// MaskEmail masks an email address per AI.md PART 11
// "user@example.com" -> "u***@e***.com"
func MaskEmail(email string) string {
	if email == "" {
		return ""
	}
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return "***"
	}

	user := parts[0]
	domain := parts[1]

	// Mask user part: keep first char
	maskedUser := string(user[0]) + "***"

	// Mask domain: keep first char and TLD
	domainParts := strings.Split(domain, ".")
	if len(domainParts) >= 2 {
		maskedDomain := string(domainParts[0][0]) + "***." + domainParts[len(domainParts)-1]
		return maskedUser + "@" + maskedDomain
	}
	return maskedUser + "@***"
}

// MaskUsername masks a username per AI.md PART 11
// "johndoe" -> "joh***"
func MaskUsername(username string) string {
	if username == "" {
		return ""
	}
	if len(username) <= 3 {
		return username[:1] + "***"
	}
	return username[:3] + "***"
}

// MaskIP masks an IP address per AI.md PART 11
// "192.168.1.100" -> "192.168.xxx.xxx"
func MaskIP(ip string) string {
	if ip == "" {
		return ""
	}
	if ip == "tor" {
		return ip
	}
	if strings.HasPrefix(ip, "tor:") {
		circuitID := strings.TrimPrefix(ip, "tor:")
		if len(circuitID) == 8 {
			if _, err := strconv.ParseUint(circuitID, 16, 32); err == nil {
				return ip
			}
		}
	}
	// Handle IPv4
	if parts := strings.Split(ip, "."); len(parts) == 4 {
		return parts[0] + "." + parts[1] + ".xxx.xxx"
	}
	// Handle IPv6 (simplify)
	if strings.Contains(ip, ":") {
		parts := strings.Split(ip, ":")
		if len(parts) >= 4 {
			return parts[0] + ":" + parts[1] + ":xxxx:xxxx:..."
		}
	}
	return ip[:len(ip)/2] + "***"
}

// SanitizeLogFields masks sensitive fields in log data per AI.md PART 11
func SanitizeLogFields(fields map[string]interface{}) map[string]interface{} {
	if fields == nil {
		return nil
	}

	sanitized := make(map[string]interface{})
	for k, v := range fields {
		lowerKey := strings.ToLower(strings.NewReplacer("-", "_", ".", "_").Replace(k))
		switch {
		case strings.Contains(lowerKey, "email"):
			if s, ok := v.(string); ok {
				sanitized[k] = MaskEmail(s)
			} else {
				sanitized[k] = "***"
			}
		case lowerKey == "username" || lowerKey == "user" || lowerKey == "admin" || strings.HasSuffix(lowerKey, "_username"):
			if s, ok := v.(string); ok {
				sanitized[k] = MaskUsername(s)
			} else {
				sanitized[k] = "***"
			}
		case lowerKey == "token_prefix_sha256":
			if hash, ok := v.(string); ok && logTokenPrefixHashPattern.MatchString(hash) {
				sanitized[k] = hash
			} else {
				sanitized[k] = "[REDACTED]"
			}
		case isSensitiveLogField(lowerKey):
			sanitized[k] = "[REDACTED]"
		case lowerKey == "ip" || strings.HasSuffix(lowerKey, "_ip") || lowerKey == "remote_addr":
			if s, ok := v.(string); ok {
				sanitized[k] = MaskIP(s)
			} else {
				sanitized[k] = "***"
			}
		default:
			sanitized[k] = sanitizeLogValue(lowerKey, v)
		}
	}
	return sanitized
}

var (
	logCredentialPattern      = regexp.MustCompile(`(?i)\b(password|secret|(?:access_|refresh_|session_)?token|authorization|credential|api[_-]?key|session)\b\s*[:=]\s*("[^"]*"|'[^']*'|[^\s,;]+)`)
	logQueryCredentialPattern = regexp.MustCompile(`(?i)([?&](?:token|session|code|key|password|secret|auth|pwd|api_key|apikey|access_token|refresh_token)=)[^&#\s]*`)
	logTokenPrefixHashPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)
)

func isSensitiveLogField(key string) bool {
	for _, marker := range []string{"password", "secret", "token", "authorization", "credential", "api_key", "apikey", "session", "auth", "key"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}

func sanitizeLogValue(key string, value interface{}) interface{} {
	switch typed := value.(type) {
	case string:
		return sanitizeLogText(typed)
	case map[string]interface{}:
		return SanitizeLogFields(typed)
	case []interface{}:
		cleaned := make([]interface{}, len(typed))
		for index, item := range typed {
			cleaned[index] = sanitizeLogValue(key, item)
		}
		return cleaned
	default:
		return value
	}
}

func sanitizeLogText(value string) string {
	value = logQueryCredentialPattern.ReplaceAllString(value, "$1[REDACTED]")
	value = logCredentialPattern.ReplaceAllString(value, "$1=[REDACTED]")
	return outsan.RedactURL(value)
}

// cefVersion returns the version string used in the CEF deviceVersion field.
// "dev" is not a valid CEF version, so it degrades to "0" per the CEF spec.
func cefVersion() string {
	v := version.GetVersion()
	if v == "" || v == "dev" {
		return "0"
	}
	return v
}

// cefExtensions renders a CEF extension list ("key=value key2=value2") from the
// masked client IP and the sanitized detail fields per AI.md PART 11. CEF
// extension values may contain "=" and escaped pipes, so they go through
// cefEscape; control characters are stripped (the log-file raw-text rule in
// AI.md PART 11).
func cefExtensions(ip string, details map[string]interface{}) string {
	parts := []string{"src=" + cefEscape(ip)}
	sanitized := SanitizeLogFields(details)
	// Sorted so the rendered line is deterministic; Go map order is random.
	keys := make([]string, 0, len(sanitized))
	for k := range sanitized {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, cefEscape(k)+"="+cefEscape(fmt.Sprintf("%v", sanitized[k])))
	}
	return strings.Join(parts, " ")
}

// cefEscape sanitizes a CEF extension key or value: control characters are
// stripped (the log-file raw-text rule per AI.md PART 11), the backslash is
// doubled, and a pipe is replaced with an underscore, since a pipe terminates
// the CEF header and a value must never be able to forge a boundary.
func cefEscape(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '|':
			sb.WriteByte('_')
		case r == 0x7f || r < 0x20:
			// control characters are dropped
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// cefHeaderEscape sanitizes a CEF header field (version, signature, name,
// severity). Pipes are escaped as "\|" rather than replaced, so an event name
// containing a pipe can never forge an extra header boundary and desync a
// SIEM parser. Control characters are stripped per AI.md PART 11.
func cefHeaderEscape(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '|':
			sb.WriteString(`\|`)
		case r == 0x7f || r < 0x20:
			// stripped
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// stripLogControl removes ANSI escape sequences and control characters from a
// rendered log line, per AI.md PART 11 "All log files (every log listed above) —
// raw text only": no ANSI escape codes, no emojis, no control characters except
// the newlines the writers append themselves.
//
// This is defense-in-depth at the write boundary: request-controlled values
// (path, referer, user agent) reach the access log verbatim, so a crafted
// request could otherwise inject cursor codes into a file an operator tails.
func stripLogControl(s string) string {
	// Consume escape sequences first, so the sequence body does not survive as
	// harmless-looking text once the ESC byte itself is removed.
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = dropEscapeSequences(s)
	}
	// Tab is dropped too: the raw-text rule allows only newlines as separators.
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// dropEscapeSequences removes ESC-initiated sequences: CSI (ESC [ ... final
// byte) and OSC (ESC ] ... BEL or ST), plus any other bare ESC byte.
func dropEscapeSequences(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			i++
			continue
		}
		// Step past the ESC; a trailing ESC at end of string ends the walk.
		i++
		if i >= len(s) {
			break
		}
		switch s[i] {
		case '[':
			// CSI: parameter and intermediate bytes, then a final byte.
			i++
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				// Skip the final byte that closes the sequence.
				i++
			}
		case ']':
			// OSC: runs until BEL, or until the ESC backslash terminator.
			i++
			for i < len(s) && s[i] != 0x07 && s[i] != 0x1b {
				i++
			}
			if i < len(s) && s[i] == 0x1b {
				// Skip the ESC and its backslash terminator.
				i += 2
			} else if i < len(s) {
				// Skip the BEL terminator.
				i++
			}
		}
	}
	return b.String()
}

// Level represents log severity
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	default:
		return "UNKNOWN"
	}
}

// LogEntry represents a structured log entry
type LogEntry struct {
	Timestamp string                 `json:"timestamp"`
	Level     string                 `json:"level"`
	Message   string                 `json:"message"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// AuditActor represents who performed an action per AI.md PART 11 audit format
type AuditActor struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
}

// AuditTarget represents what was acted upon per AI.md PART 11 audit format
type AuditTarget struct {
	Type string `json:"type,omitempty"`
	ID   string `json:"id,omitempty"`
}

// AuditEntry represents a PART 11-compliant audit log entry (JSON Lines)
type AuditEntry struct {
	ID       string                 `json:"id"`
	Time     string                 `json:"time"`
	Event    string                 `json:"event"`
	Category string                 `json:"category"`
	Severity string                 `json:"severity"`
	Actor    AuditActor             `json:"actor"`
	Target   *AuditTarget           `json:"target,omitempty"`
	Details  map[string]interface{} `json:"details,omitempty"`
	Result   string                 `json:"result"`
	Reason   string                 `json:"reason,omitempty"`
	Prev     string                 `json:"prev"`
	Source   string                 `json:"source,omitempty"`
}

// generateAuditID generates a unique audit entry ID using the ULID format.
func generateAuditID() (string, error) {
	return generateAuditIDFrom(rand.Reader, time.Now())
}

func generateAuditIDFrom(random io.Reader, now time.Time) (string, error) {
	b := make([]byte, 10)
	if _, err := io.ReadFull(random, b); err != nil {
		return "", fmt.Errorf("read audit ID randomness: %w", err)
	}
	var value [16]byte
	millis := uint64(now.UnixMilli())
	value[0] = byte(millis >> 40)
	value[1] = byte(millis >> 32)
	value[2] = byte(millis >> 24)
	value[3] = byte(millis >> 16)
	value[4] = byte(millis >> 8)
	value[5] = byte(millis)
	copy(value[6:], b)
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	var id [26]byte
	for index := range id {
		var digit byte
		for bit := 0; bit < 5; bit++ {
			position := index*5 + bit - 2
			digit <<= 1
			if position >= 0 && position < 128 {
				digit |= (value[position/8] >> (7 - uint(position%8))) & 1
			}
		}
		id[index] = alphabet[digit]
	}
	return string(id[:]), nil
}

// auditCategory maps event prefixes to category names per PART 11
// Category strings match the JSON wire format shown in the PART 11 spec example:
// config.updated → "config", security.* → "security", etc.
func auditCategory(event string) string {
	prefix := strings.SplitN(event, ".", 2)[0]
	switch prefix {
	case "admin", "user", "oidc", "ldap":
		return "authentication"
	case "config", "branding", "ssl":
		return "config"
	case "security":
		return "security"
	case "token":
		return "tokens"
	case "backup":
		return "backup"
	case "server", "scheduler":
		return "server"
	case "org":
		return "organization"
	default:
		return "other"
	}
}

// auditSeverity maps events to severity levels per PART 11
func auditSeverity(event, result string) string {
	if strings.Contains(event, "audit_chain_broken") {
		return "critical"
	}
	if result == "failure" {
		switch {
		case strings.Contains(event, "brute_force") || strings.Contains(event, "suspicious"):
			return "critical"
		case strings.Contains(event, "login_failed") || strings.Contains(event, "csrf") ||
			strings.Contains(event, "rate_limit") || strings.Contains(event, "invalid_token"):
			return "warn"
		default:
			return "warn"
		}
	}
	// Success events
	switch {
	case strings.Contains(event, "maintenance_entered") || strings.Contains(event, "brute_force"):
		return "critical"
	case strings.Contains(event, "ip_blocked") || strings.Contains(event, "country_blocked"):
		return "warn"
	default:
		return "info"
	}
}

// AppLogger handles structured logging
type AppLogger struct {
	mu      sync.Mutex
	level   Level
	outputs map[string]io.Writer
	// output name → format ("text", "logfmt", "json")
	outputFormats       map[string]string
	appConfig           *config.AppConfig
	accessCustomWarn    sync.Once
	auditPrevious       string
	auditPath           string
	auditAnchor         string
	auditIssue          *auditChainIssue
	auditReportedBroken bool
	auditGenesis        bool
	auditMirror         func(AuditEntry) error
	remoteMu            sync.RWMutex
	lokiSink            *remotePipeline
	syslogSink          *remotePipeline
	remoteConfig        config.RemoteLogsConfig
	remoteClosed        bool
	remoteCloseOnce     sync.Once
}

// NewAppLogger creates a new logger
func NewAppLogger(appConfig *config.AppConfig) (*AppLogger, error) {
	l := &AppLogger{
		outputs:       make(map[string]io.Writer),
		outputFormats: make(map[string]string),
		appConfig:     appConfig,
	}
	l.level = configuredLogLevel(appConfig)
	if err := l.configureFileOutputs(appConfig); err != nil {
		return nil, err
	}
	if err := l.startRemoteSinks(); err != nil {
		l.Close()
		return nil, err
	}

	return l, nil
}

func configuredLogLevel(appConfig *config.AppConfig) Level {
	level := appConfig.Server.Logs.Level
	if level == "" {
		if appConfig.Server.Mode == "development" || appConfig.Server.Mode == "debug" {
			level = "debug"
		} else {
			level = "info"
		}
	}
	switch level {
	case "debug":
		return LevelDebug
	case "warn":
		return LevelWarn
	case "error":
		return LevelError
	default:
		return LevelInfo
	}
}

func (l *AppLogger) configureFileOutputs(appConfig *config.AppConfig) error {
	logs := appConfig.Server.Logs
	outputs := []struct {
		name, filename, rotate, format, keep string
		enabled, compress                    bool
	}{
		{"debug", logs.Debug.Filename, logs.Debug.Rotate, "text", logs.Debug.Keep, logs.Debug.Enabled, logs.Compress},
		{"access", logs.Access.Filename, logs.Access.Rotate, defaultLogFormat(logs.Access.Format, "apache_combined"), logs.Access.Keep, logs.Access.Enabled, logs.Compress},
		{"server", logs.Server.Filename, logs.Server.Rotate, "text", logs.Server.Keep, logs.Server.Enabled, logs.Compress},
		{"error", logs.Error.Filename, logs.Error.Rotate, "text", logs.Error.Keep, logs.Error.Enabled, logs.Compress},
		{"security", logs.Security.Filename, logs.Security.Rotate, defaultLogFormat(logs.Security.Format, "fail2ban"), logs.Security.Keep, logs.Security.Enabled, logs.Compress},
		{"auth", logs.Auth.Filename, logs.Auth.Rotate, "syslog", logs.Auth.Keep, logs.Auth.Enabled, logs.Compress},
		{"app", logs.App.Filename, logs.App.Rotate, "logfmt", logs.App.Keep, logs.App.Enabled, logs.Compress},
	}
	for _, output := range outputs {
		if err := l.addConfiguredOutput(output.name, output.filename, output.rotate, output.format, output.keep, output.compress, output.enabled); err != nil {
			return err
		}
	}
	return l.configureAuditOutput(appConfig)
}

func (l *AppLogger) addConfiguredOutput(name, filename, rotate, format, keep string, compress, enabled bool) error {
	if !enabled || filename == "" {
		return nil
	}
	if err := l.addFileOutput(name, filename, rotate, format, keep, compress); err != nil {
		return fmt.Errorf("failed to open %s log: %w", name, err)
	}
	return nil
}

func (l *AppLogger) configureAuditOutput(appConfig *config.AppConfig) error {
	audit := appConfig.Server.Logs.Audit
	if err := l.addConfiguredOutput("audit", audit.Filename, audit.Rotate, "json", audit.Keep, auditLogCompression(appConfig.Server.Logs.Compress, audit.Compress), audit.Enabled); err != nil {
		return err
	}
	if audit.Enabled && audit.Filename != "" {
		l.initializeAuditChain()
		if l.auditGenesis {
			l.Info("audit.log chain initialized at genesis", nil)
		}
	}
	return nil
}

func defaultLogFormat(format, fallback string) string {
	if format != "" {
		return format
	}
	return fallback
}

// addFileOutput adds a rotating file output per PART 11.
// format controls how log() writes to this output ("text", "logfmt", "json").
func (l *AppLogger) addFileOutput(name, path, rotate, format, keep string, compress bool) error {
	rotCfg := fileOutputRotationConfig(name, rotate, keep, compress)
	path = resolveFileOutputPath(path)
	rf, err := NewRotatingFile(path, rotCfg)
	if err != nil {
		return err
	}
	if err := l.configureFileOutputArchive(name, path, rf); err != nil {
		_ = rf.Close()
		return err
	}
	l.outputs[name] = rf
	if format != "" {
		l.outputFormats[name] = format
	}
	return nil
}

func fileOutputRotationConfig(name, rotate, keep string, compress bool) RotationConfig {
	rotCfg := parseRotationString(rotate)
	rotCfg.Compress = compress
	rotCfg.Keep, rotCfg.KeepFor, rotCfg.KeepForever = parseKeepRetention(keep)
	if name == "audit" {
		rotCfg.FileMode = 0600
		rotCfg.DisableSize = !rotationHasMaxSize(rotate)
		if rotCfg.DisableSize {
			rotCfg.MaxSize = ""
		}
	}
	return rotCfg
}

func resolveFileOutputPath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	appPaths := config.GetAppPaths("", "")
	return filepath.Join(appPaths.Log, path)
}

func (l *AppLogger) configureFileOutputArchive(name, path string, rf *RotatingFile) error {
	logDir := l.appConfig.Runtime.LogDir
	if logDir == "" {
		logDir = config.GetAppPaths("", "").Log
	}
	archiveName := "old"
	if name == "audit" {
		archiveName = "audit"
		rf.auditLog = true
	}
	rf.archiveDir = filepath.Join(logDir, archiveName)
	if err := os.MkdirAll(rf.archiveDir, 0755); err != nil {
		return fmt.Errorf("create %s log archive directory: %w", name, err)
	}

	// OpenFile's mode only applies on create; explicitly tighten an
	// existing audit log to the private default when no reader group is active.
	if name == "audit" {
		if err := os.Chmod(path, 0600); err != nil {
			_ = rf.Close()
			return fmt.Errorf("secure audit log %q: %w", path, err)
		}
		l.auditPath = path
		l.auditAnchor = AuditAnchorPath(path)
		rf.beforeRotate = l.prepareAuditRotation
	}

	return nil
}

func auditLogCompression(global bool, override string) bool {
	switch override {
	case "true":
		return true
	case "false":
		return false
	default:
		return global
	}
}

func (l *AppLogger) SetAuditFileMode(mode os.FileMode) error {
	if mode != 0600 && mode != 0640 {
		return fmt.Errorf("unsupported audit log mode %04o", mode)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rf, ok := l.outputs["audit"].(*RotatingFile)
	if !ok {
		return nil
	}
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if err := rf.file.Chmod(mode); err != nil {
		return fmt.Errorf("set audit log mode %04o: %w", mode, err)
	}
	rf.fileMode = mode
	return nil
}

func rotationHasMaxSize(rotation string) bool {
	for _, part := range strings.Split(rotation, ",") {
		part = strings.ToUpper(strings.TrimSpace(part))
		if strings.HasSuffix(part, "MB") || strings.HasSuffix(part, "KB") || strings.HasSuffix(part, "GB") || strings.HasSuffix(part, "B") {
			return true
		}
	}
	return false
}

// parseRotationString parses rotation string like "weekly,50MB" per PART 11
// Supports: "weekly,50MB" = rotate on weekly OR 50MB, whichever comes first
func parseRotationString(s string) RotationConfig {
	// Default per PART 11
	cfg := RotationConfig{
		MaxSize:  "50MB",
		Interval: "",
		Compress: false,
		// Delete immediately after rotation (default per PART 11)
		Keep: 0,
	}

	if s == "" {
		return cfg
	}

	parts := strings.Split(s, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		partUpper := strings.ToUpper(part)

		// Check if it's a size (has MB, KB, GB suffix)
		if strings.HasSuffix(partUpper, "MB") || strings.HasSuffix(partUpper, "KB") ||
			strings.HasSuffix(partUpper, "GB") || strings.HasSuffix(partUpper, "B") {
			cfg.MaxSize = part
		} else if strings.ToLower(part) == "compress" || strings.ToLower(part) == "gzip" {
			cfg.Compress = true
		} else {
			// Must be an interval (hourly, daily, weekly, monthly)
			cfg.Interval = part
		}
	}

	return cfg
}

// parseKeepString parses keep string to number of files to keep
func parseKeepString(s string) int {
	// Delete immediately (default)
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

func parseKeepRetention(value string) (int, time.Duration, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "none" {
		return 0, 0, false
	}
	if value == "forever" {
		return 0, 0, true
	}
	if count := parseKeepString(value); count > 0 {
		return count, 0, false
	}
	if len(value) < 2 {
		return 0, 0, false
	}
	count, err := strconv.Atoi(value[:len(value)-1])
	if err != nil || count <= 0 {
		return 0, 0, false
	}
	var unit time.Duration
	switch value[len(value)-1] {
	case 'd':
		unit = 24 * time.Hour
	case 'w':
		unit = 7 * 24 * time.Hour
	case 'm':
		unit = 365 * 24 * time.Hour / 12
	default:
		return 0, 0, false
	}
	return 0, time.Duration(count) * unit, false
}

// Close closes all log files
func (l *AppLogger) Close() {
	l.remoteCloseOnce.Do(func() {
		l.remoteMu.Lock()
		l.remoteClosed = true
		lokiSink, syslogSink := l.lokiSink, l.syslogSink
		l.lokiSink, l.syslogSink = nil, nil
		l.remoteMu.Unlock()
		closeRemotePipelines(lokiSink, syslogSink)
	})
	l.mu.Lock()
	defer l.mu.Unlock()

	for _, w := range l.outputs {
		if rf, ok := w.(*RotatingFile); ok {
			_ = rf.Close()
		} else if f, ok := w.(*os.File); ok {
			_ = f.Close()
		}
	}
}

// Reopen reopens all log files (called on SIGUSR1 for log rotation per AI.md PART 8)
func (l *AppLogger) Reopen() {
	l.mu.Lock()
	defer l.mu.Unlock()

	for name, w := range l.outputs {
		if rf, ok := w.(*RotatingFile); ok {
			_ = rf.Reopen()
		}
		// Suppress unused variable (used for future logging)
		_ = name
	}
}

// Reopen closes and reopens the log file (for SIGUSR1 log rotation per AI.md PART 8)
func (rf *RotatingFile) Reopen() error {
	rf.mu.Lock()
	defer rf.mu.Unlock()

	// Close current file
	if rf.file != nil {
		if err := rf.file.Close(); err != nil {
			return fmt.Errorf("close log before reopen: %w", err)
		}
	}

	// Reopen file
	f, err := os.OpenFile(rf.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rf.fileMode)
	if err != nil {
		return err
	}

	rf.file = f
	rf.currentSize = 0
	if info, err := f.Stat(); err == nil {
		rf.currentSize = info.Size()
	}

	return nil
}

// log writes a log entry
func (l *AppLogger) log(level Level, output string, message string, fields map[string]interface{}) {
	ConsoleMu.Lock()
	defer ConsoleMu.Unlock()
	if level < l.level {
		return
	}
	message = sanitizeLogText(message)
	fields = SanitizeLogFields(fields)

	now := time.Now()
	ts := now.Format("2006-01-02T15:04:05-07:00")

	l.mu.Lock()
	defer l.mu.Unlock()

	w, ok := l.outputs[output]
	if !ok {
		return
	}

	format := l.outputFormats[output]
	line, ok := formatLogLine(format, level, ts, message, fields)
	if !ok {
		return
	}
	l.enqueueRemote(level, output, message, fields, now)
	_, _ = w.Write([]byte(stripLogControl(line) + "\n"))
}

func formatLogLine(format string, level Level, ts, message string, fields map[string]interface{}) (string, bool) {
	var line string
	switch format {
	case "logfmt":
		// logfmt: time=... level=INFO msg="..." key=val per PART 11
		var sb strings.Builder
		sb.WriteString("time=")
		sb.WriteString(ts)
		sb.WriteString(" level=")
		sb.WriteString(strings.ToUpper(level.String()))
		sb.WriteString(" msg=")
		_, _ = fmt.Fprintf(&sb, "%q", message)
		for k, v := range fields {
			sb.WriteString(" ")
			sb.WriteString(k)
			sb.WriteString("=")
			_, _ = fmt.Fprintf(&sb, "%v", v)
		}
		line = sb.String()
	case "json":
		// JSON Lines per PART 11
		entry := LogEntry{
			Timestamp: ts,
			Level:     level.String(),
			Message:   message,
			Fields:    fields,
		}
		data, err := json.Marshal(entry)
		if err != nil {
			return "", false
		}
		line = string(data)
	default:
		// text: YYYY-MM-DDTHH:MM:SS±HH:MM [LEVEL] message key=val per PART 11
		var sb strings.Builder
		sb.WriteString(ts)
		sb.WriteString(" [")
		sb.WriteString(strings.ToUpper(level.String()))
		sb.WriteString("] ")
		sb.WriteString(message)
		for k, v := range fields {
			sb.WriteString(" ")
			sb.WriteString(k)
			sb.WriteString("=")
			_, _ = fmt.Fprintf(&sb, "%v", v)
		}
		line = sb.String()
	}
	return line, true
}

// Debug logs a debug message
func (l *AppLogger) Debug(message string, fields map[string]interface{}) {
	l.log(LevelDebug, "debug", message, fields)
}

// Info logs an info message to server.log (text) and app.log (logfmt) per PART 11.
func (l *AppLogger) Info(message string, fields map[string]interface{}) {
	l.log(LevelInfo, "server", message, fields)
	l.log(LevelInfo, "app", message, fields)
}

// Warn logs a warning message to server.log (text) and app.log (logfmt) per PART 11.
func (l *AppLogger) Warn(message string, fields map[string]interface{}) {
	l.log(LevelWarn, "server", message, fields)
	l.log(LevelWarn, "app", message, fields)
}

// Error logs an error message
func (l *AppLogger) Error(message string, fields map[string]interface{}) {
	l.log(LevelError, "server", message, fields)
}

// apacheLog formats an access log line in Apache Combined Log Format per AI.md PART 11.
// Format: %h %l %u %t "%r" %>s %b "%{Referer}i" "%{User-agent}i"
// Example: 127.0.0.1 - - [10/Oct/2024:13:55:36 -0700] "GET /health HTTP/1.1" 200 2326 "-" "curl/7.64.1" "request-id"
func apacheLog(remoteAddr, method, path, proto, referer, userAgent string, status, size int, requestIDs ...string) string {
	ts := time.Now().Format("02/Jan/2006:15:04:05 -0700")
	if referer == "" {
		referer = "-"
	}
	if userAgent == "" {
		userAgent = "-"
	}
	if proto == "" {
		proto = "HTTP/1.1"
	}
	return fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\" \"%s\" %q",
		remoteAddr, ts, method, path, proto, status, size, referer, userAgent, firstRequestID(requestIDs))
}

// nginxLog formats an access log line in Nginx Common Log Format per AI.md PART 11.
// Format: %h %l %u %t "%r" %>s %b
func nginxLog(remoteAddr, method, path, proto string, status, size int, requestIDs ...string) string {
	ts := time.Now().Format("02/Jan/2006:15:04:05 -0700")
	if proto == "" {
		proto = "HTTP/1.1"
	}
	return fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d %q",
		remoteAddr, ts, method, path, proto, status, size, firstRequestID(requestIDs))
}

func firstRequestID(requestIDs []string) string {
	if len(requestIDs) == 0 {
		return ""
	}
	return requestIDs[0]
}

// AccessLogDetails contains request values used by PART 11 custom access formats.
type AccessLogDetails struct {
	Time       string
	Date       string
	Datetime   string
	Query      string
	Latency    string
	LatencyMS  string
	FQDN       string
	TLSVersion string
	Country    string
	ASN        string
}

// Access logs an HTTP access log entry per AI.md PART 11.
// Format is determined by the configured access log format (apache, nginx, json, custom).
// Default: apache (Apache Combined Log Format).
func (l *AppLogger) Access(method, path, proto, remoteAddr, referer, userAgent string, status, size int, requestIDs ...string) {
	l.AccessWithDetails(method, path, proto, remoteAddr, referer, userAgent, status, size, firstRequestID(requestIDs), AccessLogDetails{})
}

// AccessWithDetails writes one access entry with the request metadata used by custom formats.
func (l *AppLogger) AccessWithDetails(method, path, proto, remoteAddr, referer, userAgent string, status, size int, requestID string, details AccessLogDetails) {
	_, localOutputEnabled := l.outputs["access"]
	referer = outsan.RedactURL(referer)
	line := l.accessLogLine(method, path, proto, remoteAddr, referer, userAgent, status, size, requestID, details)
	l.enqueueRemote(LevelInfo, "access", "HTTP request", map[string]interface{}{"method": method, "path": path, "status": status, "size": size, "request_id": requestID}, time.Now())
	if localOutputEnabled {
		l.mu.Lock()
		w := l.outputs["access"]
		_, _ = w.Write([]byte(stripLogControl(line)))
		_, _ = w.Write([]byte("\n"))
		l.mu.Unlock()
	}
}

func (l *AppLogger) accessLogLine(method, path, proto, remoteAddr, referer, userAgent string, status, size int, requestID string, details AccessLogDetails) string {
	format := "apache"
	if l.appConfig != nil {
		format = strings.ToLower(l.appConfig.Server.Logs.Access.Format)
	}
	switch format {
	case "nginx":
		return nginxLog(remoteAddr, method, path, proto, status, size, requestID)
	case "json":
		return jsonAccessLogLine(remoteAddr, method, path, status, size, userAgent, requestID)
	case "custom":
		return l.customAccessLogLine(method, path, proto, remoteAddr, referer, userAgent, status, size, requestID, details)
	default:
		return apacheLog(remoteAddr, method, path, proto, referer, userAgent, status, size, requestID)
	}
}

func jsonAccessLogLine(remoteAddr, method, path string, status, size int, userAgent, requestID string) string {
	entry := LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     "INFO",
		Message:   "HTTP request",
		Fields: map[string]interface{}{
			"ip":         remoteAddr,
			"method":     method,
			"path":       path,
			"status":     status,
			"size":       size,
			"ua":         userAgent,
			"request_id": requestID,
		},
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return ""
	}
	return string(data)
}

func (l *AppLogger) customAccessLogLine(method, path, proto, remoteAddr, referer, userAgent string, status, size int, requestID string, details AccessLogDetails) string {
	custom := ""
	if l.appConfig != nil {
		custom = l.appConfig.Server.Logs.Access.Custom
		if custom == "" {
			custom = l.appConfig.Server.Logs.Defaults.Custom
		}
	}
	if strings.TrimSpace(custom) == "" {
		l.accessCustomWarn.Do(func() {
			l.Warn("Custom log format is empty; using the default access format", map[string]interface{}{"kind": "access"})
		})
		return apacheLog(remoteAddr, method, path, proto, referer, userAgent, status, size, requestID)
	}
	return replaceAccessLogFields(custom, method, path, proto, remoteAddr, referer, userAgent, status, size, requestID, details)
}

func replaceAccessLogFields(custom, method, path, proto, remoteAddr, referer, userAgent string, status, size int, requestID string, details AccessLogDetails) string {
	line := strings.NewReplacer(
		"{time}", details.Time,
		"{date}", details.Date,
		"{datetime}", details.Datetime,
		"{remote_ip}", remoteAddr,
		"{method}", method,
		"{path}", path,
		"{query}", details.Query,
		"{status}", strconv.Itoa(status),
		"{bytes}", strconv.Itoa(size),
		"{latency}", details.Latency,
		"{latency_ms}", details.LatencyMS,
		"{user_agent}", userAgent,
		"{referer}", referer,
		"{request_id}", requestID,
		"{protocol}", proto,
		"{fqdn}", details.FQDN,
		"{tls_version}", details.TLSVersion,
		"{country}", details.Country,
		"{asn}", details.ASN,
	).Replace(custom)
	if !strings.Contains(custom, "{request_id}") {
		line += " request_id=" + requestID
	}
	return line
}

// Audit logs an audit event in PART 11-compliant JSON Lines format.
// Parameters:
//   - event: event type e.g. "admin.login", "config.updated"
//   - actorID: username or admin ID (will be masked if mask_usernames is true)
//   - actorType: "admin", "user", "system"
//   - actorIP: source IP address
//   - result: "success" or "failure"
//   - details: additional event-specific fields (sensitive values auto-redacted)
func (l *AppLogger) Audit(event, actorID, actorType, actorIP, result string, details map[string]interface{}) {
	if l == nil {
		return
	}
	if _, ok := l.outputs["audit"]; !ok {
		return
	}
	if err := l.AuditWithError(event, actorID, actorType, actorIP, result, details); err != nil {
		fmt.Fprintf(os.Stderr, "audit.log write failed: %v\n", err)
	}
}

// AuditWithError appends an audit event and reports failures to callers that
// must retain a durable retry marker until the event is recorded.
func (l *AppLogger) AuditWithError(event, actorID, actorType, actorIP, result string, details map[string]interface{}) error {
	if l == nil {
		return fmt.Errorf("audit logger is unavailable")
	}
	w, ok := l.outputs["audit"]
	if !ok {
		return fmt.Errorf("audit output is not configured")
	}
	l.mu.Lock()
	if l.auditPrevious == "" {
		l.auditPrevious = zeroAuditHash
	}
	entry, data, err := l.prepareAuditEntry(event, actorID, actorType, actorIP, result, details)
	if err != nil {
		fmt.Fprintf(os.Stderr, "audit.log entry preparation failed: %v\n", err)
		l.mu.Unlock()
		return err
	}
	if err := l.appendAuditEntry(w, data); err != nil {
		fmt.Fprintf(os.Stderr, "audit.log append failed: %v\n", err)
		l.mu.Unlock()
		return err
	}
	l.enqueueRemote(LevelInfo, "audit", "audit event: "+event, map[string]interface{}{"event": event, "result": entry.Result, "actor_type": entry.Actor.Type, "actor_id": entry.Actor.ID, "details": entry.Details}, time.Now())
	mirror := l.auditMirror
	l.mu.Unlock()
	l.finishAuditEntry(entry, event, mirror)
	return nil
}

func (l *AppLogger) prepareAuditEntry(event, actorID, actorType, actorIP, result string, details map[string]interface{}) (AuditEntry, []byte, error) {
	if details == nil {
		details = make(map[string]interface{})
	} else {
		copyOfDetails := make(map[string]interface{}, len(details)+1)
		for key, value := range details {
			copyOfDetails[key] = value
		}
		details = copyOfDetails
	}
	entryID, err := generateAuditID()
	if err != nil {
		return AuditEntry{}, nil, fmt.Errorf("generate audit ID: %w", err)
	}
	details["audit_id"] = entryID
	actorType, actorID, actorIP = normalizeAuditActor(actorType, actorID, actorIP)
	if result != "success" {
		result = "failure"
	}

	source, _ := details["source"].(string)
	entry := AuditEntry{
		ID:       entryID,
		Time:     time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Event:    event,
		Category: auditCategory(event),
		Severity: auditSeverity(event, result),
		Actor: AuditActor{
			Type: actorType,
			ID:   actorID,
			IP:   actorIP,
		},
		Result:  result,
		Details: SanitizeLogFields(details),
		Prev:    l.auditPrevious,
		Source:  source,
	}

	data, err := json.Marshal(entry)
	if err != nil {
		return AuditEntry{}, nil, fmt.Errorf("marshal audit entry: %w", err)
	}
	return entry, data, nil
}

func (l *AppLogger) appendAuditEntry(w io.Writer, data []byte) error {
	line := append(data, '\n')
	n, writeErr := w.Write(line)
	if writeErr == nil && n == len(line) {
		l.auditPrevious = auditLineHash(data)
		if syncer, ok := w.(interface{ Sync() error }); ok {
			writeErr = syncer.Sync()
		}
	} else if writeErr == nil {
		writeErr = io.ErrShortWrite
	}
	return writeErr
}

func (l *AppLogger) finishAuditEntry(entry AuditEntry, event string, mirror func(AuditEntry) error) {
	if mirror != nil && event != "audit.mirror_failed" {
		if err := mirror(entry); err != nil {
			l.Audit("audit.mirror_failed", "", "system", "", "failure", map[string]interface{}{"failed_audit_id": entry.ID, "error": err.Error()})
		}
	}
	l.mu.Lock()
	if l.auditIssue != nil {
		issue := *l.auditIssue
		l.auditIssue = nil
		l.auditReportedBroken = true
		l.mu.Unlock()
		l.Audit("security.audit_chain_broken", "", "system", "", "failure", map[string]interface{}{"file": filepath.Base(issue.file), "line": issue.line, "reason": issue.reason})
		return
	}
	l.mu.Unlock()
}

func normalizeAuditActor(actorType, actorID, actorIP string) (string, string, string) {
	switch strings.ToLower(strings.TrimSpace(actorType)) {
	case "owner":
		return "owner", actorID, actorIP
	case "user":
		return "owner", actorID, actorIP
	case "operator", "admin":
		return "operator", MaskUsername(actorID), actorIP
	case "anonymous":
		return "anonymous", "", actorIP
	default:
		return "system", "", ""
	}
}

func (l *AppLogger) SetAuditMirror(mirror func(AuditEntry) error) {
	l.mu.Lock()
	l.auditMirror = mirror
	l.mu.Unlock()
}

func (l *AppLogger) ReportAuditChainIssue() {
	l.mu.Lock()
	issue := l.auditIssue
	l.auditIssue = nil
	if issue != nil {
		l.auditReportedBroken = true
	}
	l.mu.Unlock()
	if issue != nil {
		l.Audit("security.audit_chain_broken", "", "system", "", "failure", map[string]interface{}{"file": filepath.Base(issue.file), "line": issue.line, "reason": issue.reason})
	}
}

// Auth logs an authentication event to auth.log in syslog RFC 3164 format per AI.md PART 11.
// Format: "May 13 10:58:00 hostname vidveil[pid]: auth: user=xxx ip=1.2.3.4 result=fail reason=invalid_credentials"
// user should be masked before calling; result is "success" or "fail"; reason is a stable machine code.
func (l *AppLogger) Auth(user, remoteAddr, result, reason string) {
	if _, ok := l.outputs["auth"]; !ok {
		return
	}

	// Determine format from config
	format := "syslog"
	if l.appConfig != nil {
		format = strings.ToLower(l.appConfig.Server.Logs.Auth.Format)
	}

	var line string
	switch format {
	case "json":
		entry := LogEntry{
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Level:     "INFO",
			Message:   "auth event",
			Fields: map[string]interface{}{
				"user":   MaskUsername(user),
				"ip":     remoteAddr,
				"result": result,
				"reason": reason,
			},
		}
		data, err := json.Marshal(entry)
		if err != nil {
			return
		}
		line = string(data)
	default:
		// syslog RFC 3164 (default) per AI.md PART 11
		ts := time.Now().Format("Jan _2 15:04:05")
		hostname, _ := os.Hostname()
		line = fmt.Sprintf("%s %s vidveil[%d]: auth: user=%s ip=%s result=%s reason=%s",
			ts, hostname, os.Getpid(), MaskUsername(user), remoteAddr, result, reason)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.outputs["auth"]
	_, _ = w.Write([]byte(stripLogControl(line)))
	_, _ = w.Write([]byte("\n"))
}

// Security logs a security event with automatic PII masking per AI.md PART 11
// Security logs a security event to security.log using the configured format
// (default: fail2ban per AI.md PART 11).
//
// Fail2ban format: "2024-10-10T13:55:36-04:00 [security] <message> from <ip>"
func (l *AppLogger) Security(event, remoteAddr string, details map[string]interface{}) {
	w, ok := l.outputs["security"]
	if !ok {
		l.logSecurityFallback(event, remoteAddr, details)
		return
	}

	format := l.securityLogFormat()
	maskedIP := MaskIP(remoteAddr)
	line := l.securityLogLine(format, event, maskedIP, details, time.Now())
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = w.Write([]byte(stripLogControl(line) + "\n"))
	l.enqueueRemote(LevelWarn, "security", "security event: "+event, map[string]interface{}{"event": event, "remote_addr": maskedIP, "details": details}, time.Now())
}

func (l *AppLogger) securityLogLine(format, event, maskedIP string, details map[string]interface{}, at time.Time) string {
	timestamp := at.Format("2006-01-02T15:04:05-07:00")
	switch format {
	case "fail2ban":
		// "YYYY-MM-DDTHH:MM:SS±HH:MM [security] <event description> from <ip>"
		if event == "security.report_received" {
			safe := SanitizeLogFields(details)
			return fmt.Sprintf("%s [security] %s tracking_id=%v notified=%v severity=%v component=%v from %s", timestamp, event, safe["tracking_id"], safe["notified"], safe["severity"], safe["component"], maskedIP)
		}
		return fmt.Sprintf("%s [security] %s from %s", timestamp, event, maskedIP)
	case "syslog":
		syslog := config.DefaultAppConfig().Server.Logs.Remote.Syslog
		if l.appConfig != nil {
			syslog = l.appConfig.Server.Logs.Remote.Syslog
		}
		return formatRFC5424(syslog, remoteLogEvent{
			timestamp: at, level: "warn", category: "security",
			message: "security event: " + event,
			fields:  map[string]interface{}{"event": event, "remote_addr": maskedIP, "details": SanitizeLogFields(details)},
		})
	case "json":
		entry := map[string]interface{}{
			"time":    timestamp,
			"event":   event,
			"ip":      maskedIP,
			"details": SanitizeLogFields(details),
		}
		b, _ := json.Marshal(entry)
		return string(b)
	case "text":
		return fmt.Sprintf("%s [WARN] security event=%s ip=%s", timestamp, event, maskedIP)
	case "cef":
		// Common Event Format per AI.md PART 11: "CEF:0|Vendor|Product|Version|
		// SignatureID|Name|Severity|extensions" for SIEM tools (ArcSight, Splunk).
		// Extensions are a space-joined key=value list; the "=" inside a value is
		// legal in CEF. Header fields (signature, name) are escaped with "\|" so
		// an event name can never forge a header boundary.
		ext := cefExtensions(maskedIP, details)
		return fmt.Sprintf("CEF:0|vidveil|vidveil|%s|%s|%s|5|%s",
			cefVersion(), cefHeaderEscape(event), cefHeaderEscape(event), ext)
	default:
		return fmt.Sprintf("%s [security] %s from %s", timestamp, event, maskedIP)
	}
}

func (l *AppLogger) securityLogFormat() string {
	if l.appConfig != nil && l.appConfig.Server.Logs.Security.Format != "" {
		return l.appConfig.Server.Logs.Security.Format
	}
	return "fail2ban"
}

func (l *AppLogger) logSecurityFallback(event, remoteAddr string, details map[string]interface{}) {
	fields := map[string]interface{}{"remote_addr": MaskIP(remoteAddr)}
	for key, value := range SanitizeLogFields(details) {
		fields[key] = value
	}
	l.log(LevelWarn, "server", "security: "+event, fields)
	l.log(LevelWarn, "app", "security: "+event, fields)
}

// AccessLogMiddleware creates middleware for access logging
type AccessLogMiddleware struct {
	logger *AppLogger
}

// newAccessLogMiddleware creates access log middleware
func newAccessLogMiddleware(logger *AppLogger) *AccessLogMiddleware {
	return &AccessLogMiddleware{logger: logger}
}

// responseWriter wraps http.ResponseWriter to capture status code and response size
type responseWriter struct {
	http.ResponseWriter
	status int
	size   int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.status = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	n, err := rw.ResponseWriter.Write(b)
	rw.size += n
	return n, err
}

// Ensure we implement http.Hijacker if the underlying ResponseWriter does
func (rw *responseWriter) Hijack() (interface{}, interface{}, error) {
	if h, ok := rw.ResponseWriter.(interface {
		Hijack() (interface{}, interface{}, error)
	}); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack not supported")
}

// isHealthCheckPath reports whether path is a health-check route whose
// successful hits are suppressed from access.log per AI.md PART 11. Matches
// /healthz, /server/healthz, /api/healthz, and versioned variants, with or
// without a .json/.txt extension.
func isHealthCheckPath(path string) bool {
	if idx := strings.LastIndex(path, "."); idx != -1 {
		switch path[idx:] {
		case ".json", ".txt":
			path = path[:idx]
		}
	}
	return path == "/healthz" || strings.HasSuffix(path, "/healthz")
}

// Handler wraps an http.Handler with access logging per AI.md PART 11.
// Captures method, path, protocol, remote address, referrer, user-agent, status, and size.
// Successful (2xx) health-check requests are suppressed; failures always log.
func (m *AccessLogMiddleware) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wrapped := &responseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(wrapped, r)

		// Suppress successful health checks from access.log per AI.md PART 11
		if wrapped.status >= 200 && wrapped.status < 300 && isHealthCheckPath(r.URL.Path) {
			return
		}

		clientIP := urlvar.ClientLogLabel(r)

		m.logger.Access(
			r.Method,
			r.URL.Path,
			r.Proto,
			clientIP,
			r.Referer(),
			r.UserAgent(),
			wrapped.status,
			wrapped.size,
			chiMiddleware.GetReqID(r.Context()),
		)
	})
}
