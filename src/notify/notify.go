// SPDX-License-Identifier: MIT
// AI.md PART 12: Webhook notification dispatcher.
// Resolves effective contact endpoints for each role (admin/security/abuse/general),
// signs every outbound POST with HMAC-SHA256, and retries with exponential backoff.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/apimgr/vidveil/src/config"
)

// Severity classifies notification urgency.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Role matches the four contact roles in AI.md PART 12.
type Role string

const (
	RoleAdmin    Role = "admin"
	RoleSecurity Role = "security"
	RoleAbuse    Role = "abuse"
	RoleGeneral  Role = "general"
)

// Payload is the canonical event payload sent to every transport.
type Payload struct {
	// Role is the dispatch role (admin/security/abuse/general).
	Role Role `json:"role"`
	// Event is the machine-readable event type, e.g. "admin.backup_failed".
	Event string `json:"event"`
	// Subject is the one-line summary.
	Subject string `json:"subject"`
	// Body is the full message text.
	Body string `json:"body"`
	// Severity classifies urgency.
	Severity Severity `json:"severity"`
	// Timestamp is the immutable event time in UTC with whole-second precision.
	Timestamp time.Time `json:"timestamp"`
	// ProjectName is the application name, injected by Dispatcher.
	ProjectName string `json:"project_name"`
	// ProjectVersion is injected by Dispatcher.
	ProjectVersion string `json:"project_version"`
	// AppURL is the canonical application URL, injected by Dispatcher.
	AppURL string `json:"app_url"`
	// TrackingID is an optional caller-supplied correlation ID.
	TrackingID string `json:"tracking_id,omitempty"`
	// Component is a sanitized security-report component summary.
	Component string `json:"component,omitempty"`
}

// retryDelays is the exponential backoff schedule per AI.md PART 12.
var retryDelays = []time.Duration{
	1 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	1 * time.Hour,
	6 * time.Hour,
	24 * time.Hour,
}

type webhookResponseError struct {
	statusCode int
	retryAfter time.Duration
}

func (e *webhookResponseError) Error() string {
	return fmt.Sprintf("webhook returned HTTP %d", e.statusCode)
}

type webhookTransportError struct {
	err error
}

func (e *webhookTransportError) Error() string { return e.err.Error() }
func (e *webhookTransportError) Unwrap() error { return e.err }

// Dispatcher routes notifications to the configured webhook transports.
type Dispatcher struct {
	mu      sync.RWMutex
	contact *config.ContactConfig
	// projectName / projectVersion / appURL are injected into every payload.
	projectName    string
	projectVersion string
	appURL         string
	// httpClient is shared across all sends.
	httpClient *http.Client
	// logFailure is an optional sink for permanent webhook failures. It is
	// invoked (when set) when a delivery fails permanently or exhausts retries,
	// per AI.md PART 12.
	logFailure func(event string, fields map[string]any)
	// failLogMu guards failLogLast, which rate-limits failures per role and
	// transport so a broken receiver cannot flood the logs.
	failLogMu   sync.Mutex
	failLogLast map[string]time.Time
}

// failLogInterval limits permanent failure logs by role and transport.
const failLogInterval = time.Minute

// NewDispatcher creates a Dispatcher. Call Update when the config changes (hot-reload safe).
func NewDispatcher(contact *config.ContactConfig, projectName, projectVersion, appURL string) *Dispatcher {
	d := &Dispatcher{
		projectName:    projectName,
		projectVersion: projectVersion,
		appURL:         appURL,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	if contact != nil {
		cp := *contact
		d.contact = &cp
	}
	return d
}

// SetFailureLogger installs a sink for permanent webhook failures. Pass nil to
// disable logging. Safe to call before dispatch begins (wiring time).
func (d *Dispatcher) SetFailureLogger(fn func(event string, fields map[string]any)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.logFailure = fn
}

// SetHTTPClient installs the outbound client during dispatcher wiring.
// The default client verifies TLS certificates and does not follow redirects.
func (d *Dispatcher) SetHTTPClient(client *http.Client) {
	if client == nil {
		return
	}
	configured := *client
	configured.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.httpClient = &configured
}

// Update swaps the contact config without restarting the dispatcher (hot-reload safe).
func (d *Dispatcher) Update(contact *config.ContactConfig) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if contact != nil {
		cp := *contact
		d.contact = &cp
	}
}

// HasConfiguredWebhook reports whether a role resolves to at least one
// configured transport after applying its fallback chain.
func (d *Dispatcher) HasConfiguredWebhook(role Role) bool {
	d.mu.RLock()
	contact := d.contact
	d.mu.RUnlock()
	if contact == nil {
		return false
	}
	for transport, endpoint := range d.resolveWebhooks(contact, role) {
		if !strings.HasSuffix(transport, "_secret") && endpoint != "" {
			return true
		}
	}
	return false
}

// Send dispatches payload to every configured transport for the given role.
// Retries happen asynchronously — Send returns as soon as all first attempts are
// launched. The return value reports whether any transport accepted a handoff.
// Pass ctx to bound the total retry lifetime.
func (d *Dispatcher) Send(ctx context.Context, role Role, p Payload) bool {
	d.mu.RLock()
	contact := d.contact
	d.mu.RUnlock()

	if contact == nil {
		return false
	}

	p.Role = role
	if p.Timestamp.IsZero() {
		p.Timestamp = time.Now().UTC().Truncate(time.Second)
	} else {
		p.Timestamp = p.Timestamp.UTC().Truncate(time.Second)
	}
	p.ProjectName = d.projectName
	p.ProjectVersion = d.projectVersion
	p.AppURL = d.appURL

	webhooks := d.resolveWebhooks(contact, role)
	handedOff := false
	for transport, url := range webhooks {
		if url == "" {
			continue
		}
		secret := webhooks[transport+"_secret"]
		go d.dispatchWithRetry(ctx, role, transport, url, secret, p)
		handedOff = true
	}
	return handedOff
}

// resolveWebhooks returns the effective webhook map for role, applying the
// fallback chain defined in AI.md PART 12:
//
//	admin    → no fallback (authoritative)
//	security → per-transport: security.webhooks.X → admin.webhooks.X
//	abuse    → per-transport: abuse.X → general.X → admin.X
//	general  → per-transport: general.X → admin.X
func (d *Dispatcher) resolveWebhooks(contact *config.ContactConfig, role Role) map[string]string {
	switch role {
	case RoleAdmin:
		return mergeWebhooks(contact.Admin.Webhooks)
	case RoleSecurity:
		return mergeWithFallback(contact.Security.Webhooks, contact.Admin.Webhooks)
	case RoleAbuse:
		return mergeWithFallback(contact.Abuse.Webhooks,
			mergeWithFallback(contact.General.Webhooks, contact.Admin.Webhooks))
	case RoleGeneral:
		return mergeWithFallback(contact.General.Webhooks, contact.Admin.Webhooks)
	default:
		return mergeWebhooks(contact.Admin.Webhooks)
	}
}

// mergeWebhooks returns a shallow copy of src.
func mergeWebhooks(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// mergeWithFallback returns a map where each key from primary is kept;
// keys from fallback fill in where primary has an empty value.
func mergeWithFallback(primary, fallback map[string]string) map[string]string {
	out := make(map[string]string, len(primary)+len(fallback))
	for k, v := range fallback {
		out[k] = v
	}
	for k, v := range primary {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// dispatchWithRetry fires the first attempt immediately, then retries on failure
// using the backoff schedule defined in AI.md PART 12.
func (d *Dispatcher) dispatchWithRetry(ctx context.Context, role Role, transport, url, secret string, p Payload) {
	id, err := uuid.NewV7()
	if err != nil {
		d.logWebhookFailed(role, transport, url, err)
		return
	}
	webhookID := id.String()
	for retries := 0; ; {
		err := d.send(ctx, transport, url, secret, webhookID, p)
		if err == nil {
			return
		}
		delay, retry := nextWebhookRetryDelay(err, retries)
		if !retry {
			d.logWebhookFailed(role, transport, url, err)
			return
		}
		retries++
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func webhookRetryPolicy(err error) (bool, time.Duration) {
	var responseErr *webhookResponseError
	if errors.As(err, &responseErr) {
		status := responseErr.statusCode
		return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 && status <= 599, responseErr.retryAfter
	}
	var transportErr *webhookTransportError
	return errors.As(err, &transportErr), 0
}

func nextWebhookRetryDelay(err error, retries int) (time.Duration, bool) {
	retry, retryAfter := webhookRetryPolicy(err)
	if !retry || retries >= len(retryDelays) {
		return 0, false
	}
	delay := retryDelays[retries]
	if retryAfter > delay {
		delay = retryAfter
	}
	return delay, true
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
		if seconds > 0 && seconds <= int64((1<<63-1)/int64(time.Second)) {
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	if delay := when.Sub(now); delay > 0 {
		return delay
	}
	return 0
}

// send formats and POSTs a single webhook attempt.
func (d *Dispatcher) send(ctx context.Context, transport, url, secret, webhookID string, p Payload) error {
	body, contentType, targetURL, err := formatWebhookPayload(transport, url, p)
	if err != nil {
		return err
	}
	return d.postWebhook(ctx, targetURL, secret, webhookID, contentType, body, p)
}

func formatWebhookPayload(transport, url string, payload Payload) ([]byte, string, string, error) {
	switch strings.ToLower(transport) {
	case "telegram":
		return formatTelegram(url, payload)
	case "discord":
		return formatDiscord(url, payload)
	case "slack":
		return formatSlack(url, payload)
	case "mattermost":
		return formatMattermost(url, payload)
	case "pushover":
		return formatPushover(url, payload)
	case "gotify":
		return formatGotify(url, payload)
	default:
		return formatGeneric(url, payload)
	}
}

func (d *Dispatcher) postWebhook(ctx context.Context, targetURL, secret, webhookID, contentType string, body []byte, p Payload) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", p.ProjectName, p.ProjectVersion))

	// Signing headers per AI.md PART 12.
	tsStr := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("X-Webhook-Timestamp", tsStr)
	req.Header.Set("X-Webhook-ID", webhookID)
	req.Header.Set("X-Webhook-Event", p.Event)
	if secret != "" {
		sig := computeHMAC([]byte(secret), body)
		req.Header.Set("X-Webhook-Signature", "sha256="+sig)
	}

	d.mu.RLock()
	client := d.httpClient
	d.mu.RUnlock()
	resp, err := client.Do(req)
	if err != nil {
		return &webhookTransportError{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return &webhookTransportError{err: fmt.Errorf("read webhook response: %w", err)}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &webhookResponseError{statusCode: resp.StatusCode, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	return nil
}

// computeHMAC returns the hex-encoded HMAC-SHA256 of body using secret.
func computeHMAC(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// GenerateWebhookSecret creates a random 32-byte hex-encoded signing secret.
func GenerateWebhookSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// logWebhookFailed reports a permanent webhook failure to the configured sink,
// rate-limited per role and transport (AI.md PART 12). URL query credentials
// are masked before logging.
func (d *Dispatcher) logWebhookFailed(role Role, transport, rawURL string, cause error) {
	d.mu.RLock()
	sink := d.logFailure
	d.mu.RUnlock()
	if sink == nil {
		return
	}

	masked := maskURL(rawURL)

	d.failLogMu.Lock()
	if d.failLogLast == nil {
		d.failLogLast = make(map[string]time.Time)
	}
	now := time.Now()
	key := string(role) + "." + transport
	if last, ok := d.failLogLast[key]; ok && now.Sub(last) < failLogInterval {
		d.failLogMu.Unlock()
		return
	}
	d.failLogLast[key] = now
	d.failLogMu.Unlock()

	errMsg := safeWebhookFailure(cause)
	sink("notify.webhook_failed", map[string]any{
		"role":      role,
		"transport": transport,
		"url":       masked,
		"error":     errMsg,
	})
}

func safeWebhookFailure(cause error) string {
	if cause == nil {
		return "webhook delivery failed"
	}
	var responseErr *webhookResponseError
	if errors.As(cause, &responseErr) {
		return responseErr.Error()
	}
	var transportErr *webhookTransportError
	if errors.As(cause, &transportErr) {
		if errors.Is(transportErr, context.DeadlineExceeded) {
			return "webhook request timed out"
		}
		return "webhook transport failed"
	}
	return "webhook request could not be prepared"
}

// maskURL strips the query string (which may carry tokens, chat IDs, or signing
// secrets) so a webhook URL can be logged without leaking credentials.
func maskURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	if parsed.RawQuery != "" {
		parsed.RawQuery = "xxxxx"
	}
	parsed.User = nil
	return parsed.String()
}
