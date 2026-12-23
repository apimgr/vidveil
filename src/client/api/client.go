// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - API Client
package api

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// API client defaults
// Per AI.md PART 1: No magic strings/numbers - use named constants
const (
	APIClientDefaultServerURL      = ""
	APIClientDefaultAPIVersion     = "v1"
	APIClientDefaultTimeoutSeconds = 30
)

// APIClient is the API client for VidVeil
type APIClient struct {
	baseURL       string
	apiVersion    string
	token         string
	httpClient    *http.Client
	userAgent     string
	language      string
	tokenMu       sync.RWMutex
	saverMu       sync.RWMutex
	tokenSaver    func(string) error
	responseCache *apiResponseCache
	retryAttempts int
	retryDelay    time.Duration
}

type localizedAPIError struct {
	message string
	cause   error
}

func (err *localizedAPIError) Error() string { return err.message }

func (err *localizedAPIError) Unwrap() error { return err.cause }

func apiClientMessage(language, key string, args ...interface{}) string {
	if strings.TrimSpace(language) == "" {
		language = "en"
	}
	return i18n.TranslateFormat(language, key, args...)
}

func localizeAPIError(language string, err error) error {
	var connectionError *ConnectionError
	if errors.As(err, &connectionError) {
		return &localizedAPIError{
			message: apiClientMessage(language, "cli.api.connection_failed", "url", connectionError.BaseURL, "error", connectionError.Err),
			cause:   err,
		}
	}
	var statusError *StatusError
	if errors.As(err, &statusError) {
		message := apiClientMessage(language, "cli.api.status", "status", statusError.StatusCode)
		if statusError.Body != "" {
			message += " " + statusError.Body
		}
		return &localizedAPIError{message: message, cause: err}
	}
	return err
}

// DoAPIRequest sends a request to an API path and leaves the response body
// open for the caller to stream or decode.
func (c *APIClient) DoAPIRequest(method, apiPath string, body io.Reader) (*http.Response, error) {
	if !isSupportedAPIRequestMethod(method) {
		return nil, fmt.Errorf("%s", apiClientMessage(c.language, "cli.api.method_unsupported", "method", method))
	}
	parsedPath, err := validateAPIRequestPath(apiPath, c.language)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, strings.TrimRight(c.baseURL, "/")+parsedPath, body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.request_failed"), err)
	}
	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json, */*")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodGet && req.Body == nil && c.responseCache != nil {
		if response, ok := c.responseCache.load(req); ok {
			return response, nil
		}
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return nil, localizeAPIError(c.language, &ConnectionError{BaseURL: c.baseURL, Err: err})
	}
	if method == http.MethodGet && req.Body == nil && c.responseCache != nil {
		c.responseCache.store(req, resp)
	}
	return resp, nil
}

// SetResponseCache enables the user-scoped disk cache for successful JSON GETs.
func (c *APIClient) SetResponseCache(directory string, ttl time.Duration, maxBytes int64) {
	if strings.TrimSpace(directory) == "" || ttl <= 0 || maxBytes <= 0 {
		c.responseCache = nil
		return
	}
	c.responseCache = &apiResponseCache{directory: directory, ttl: ttl, maxBytes: maxBytes}
}

// Token returns the currently active API token.
func (c *APIClient) Token() string {
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.token
}

// SetToken replaces the active API token.
func (c *APIClient) SetToken(token string) {
	c.tokenMu.Lock()
	c.token = token
	c.tokenMu.Unlock()
}

// SetOwnerTokenSaver installs the secure storage handler for a newly issued
// primary owner token.
func (c *APIClient) SetOwnerTokenSaver(saver func(string) error) {
	c.saverMu.Lock()
	c.tokenSaver = saver
	c.saverMu.Unlock()
}

func (c *APIClient) saveOwnerToken(token string) error {
	c.saverMu.RLock()
	saver := c.tokenSaver
	c.saverMu.RUnlock()
	if saver != nil {
		return saver(token)
	}
	return persistIssuedOwnerToken(token)
}

func isSupportedAPIRequestMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func validateAPIRequestPath(apiPath, language string) (string, error) {
	parsed, err := url.ParseRequestURI(apiPath)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.Fragment != "" || !strings.HasPrefix(parsed.Path, "/api/") {
		return "", fmt.Errorf("%s", apiClientMessage(language, "cli.api.path_scope"))
	}
	decodedPath, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil || !strings.HasPrefix(decodedPath, "/api/") || path.Clean(decodedPath) != decodedPath {
		return "", fmt.Errorf("%s", apiClientMessage(language, "cli.api.path_invalid"))
	}
	for _, segment := range strings.Split(decodedPath, "/") {
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("%s", apiClientMessage(language, "cli.api.path_invalid"))
		}
	}
	return parsed.RequestURI(), nil
}

// SearchResult represents a single search result
// Per AI.md PART 32: field tags match the server's actual /api/v1/search
// result schema (src/server/model/result.go) - "source" is the engine slug.
type SearchResult struct {
	Title       string   `json:"title"`
	URL         string   `json:"url"`
	Thumbnail   string   `json:"thumbnail"`
	PreviewURL  string   `json:"preview_url"`
	DownloadURL string   `json:"download_url"`
	Duration    string   `json:"duration"`
	Views       string   `json:"views"`
	Engine      string   `json:"source"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

const (
	SearchFieldStatHasThumbnail   = "has_thumbnail"
	SearchFieldStatHasPreviewURL  = "has_preview_url"
	SearchFieldStatHasDownloadURL = "has_download_url"
	SearchFieldStatHasDuration    = "has_duration"
	SearchFieldStatHasViews       = "has_views"
)

// CountSearchResultFields reports how many results provide each optional
// media field; CLI and GUI probe screens use the same field definitions.
func CountSearchResultFields(results []SearchResult) map[string]int {
	counts := map[string]int{
		SearchFieldStatHasThumbnail:   0,
		SearchFieldStatHasPreviewURL:  0,
		SearchFieldStatHasDownloadURL: 0,
		SearchFieldStatHasDuration:    0,
		SearchFieldStatHasViews:       0,
	}
	for _, result := range results {
		if result.Thumbnail != "" {
			counts[SearchFieldStatHasThumbnail]++
		}
		if result.PreviewURL != "" {
			counts[SearchFieldStatHasPreviewURL]++
		}
		if result.DownloadURL != "" {
			counts[SearchFieldStatHasDownloadURL]++
		}
		if result.Duration != "" {
			counts[SearchFieldStatHasDuration]++
		}
		if result.Views != "" {
			counts[SearchFieldStatHasViews]++
		}
	}
	return counts
}

// SearchResponse is the API response for search.
// Per AI.md PART 14, the server wraps search results in an "ok"/"data"/
// "pagination" envelope, not a flat top-level object - see UnmarshalJSON.
type SearchResponse struct {
	Ok           bool           `json:"ok"`
	Query        string         `json:"query"`
	Results      []SearchResult `json:"results"`
	Count        int            `json:"count"`
	SearchTimeMS int64          `json:"search_time"`
	Error        string         `json:"error,omitempty"`
}

// searchResponseWire mirrors the actual wire shape returned by
// GET /api/{version}/search: {"ok":bool,"data":{...},"pagination":{...}}.
type searchResponseWire struct {
	Ok    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Data  struct {
		Query        string         `json:"query"`
		Results      []SearchResult `json:"results"`
		SearchTimeMS int64          `json:"search_time_ms"`
	} `json:"data"`
	Pagination struct {
		Total int `json:"total"`
	} `json:"pagination"`
}

// UnmarshalJSON adapts the server's nested ok/data/pagination envelope onto
// the flat SearchResponse fields consumed throughout src/client/cmd.
func (s *SearchResponse) UnmarshalJSON(raw []byte) error {
	var wire searchResponseWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}

	s.Ok = wire.Ok
	s.Error = wire.Error
	s.Query = wire.Data.Query
	s.Results = wire.Data.Results
	s.SearchTimeMS = wire.Data.SearchTimeMS
	if wire.Pagination.Total > 0 {
		s.Count = wire.Pagination.Total
	} else {
		s.Count = len(wire.Data.Results)
	}

	return nil
}

// VersionResponse is the API response for version
type VersionResponse struct {
	Ok   bool `json:"ok"`
	Data struct {
		Version      string `json:"version"`
		Commit       string `json:"commit"`
		Built        string `json:"build_date"`
		OfficialSite string `json:"official_site"`
	} `json:"data"`
	Version string `json:"-"`
	Commit  string `json:"-"`
	Built   string `json:"-"`
}

func (response *VersionResponse) UnmarshalJSON(data []byte) error {
	type versionResponseAlias VersionResponse
	var decoded versionResponseAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Data.Version == "" {
		var legacy struct {
			Version string `json:"version"`
			Commit  string `json:"commit"`
			Built   string `json:"build_date"`
		}
		if err := json.Unmarshal(data, &legacy); err != nil {
			return err
		}
		decoded.Data.Version, decoded.Data.Commit, decoded.Data.Built = legacy.Version, legacy.Commit, legacy.Built
	}
	response.Ok = decoded.Ok
	response.Data = decoded.Data
	response.Version, response.Commit, response.Built = decoded.Data.Version, decoded.Data.Commit, decoded.Data.Built
	return nil
}

// AutodiscoverResponse is the non-versioned client bootstrap response.
type AutodiscoverResponse struct {
	Ok      bool   `json:"ok"`
	Name    string `json:"name"`
	Version string `json:"version"`
	API     struct {
		CurrentVersion string `json:"current_version"`
	} `json:"api"`
	URLs          []string                  `json:"urls"`
	Onion         string                    `json:"onion,omitempty"`
	I2P           string                    `json:"i2p,omitempty"`
	CLIVersions   map[string]CLIVersionInfo `json:"cli_versions"`
	CLIMinVersion string                    `json:"cli_min_version"`
}

// CLIVersionInfo contains a release version and its published SHA-256 digest.
type CLIVersionInfo struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// NewAPIClient creates a new API client
func NewAPIClient(baseURL, token string, timeout int, apiVersion string) *APIClient {
	if baseURL == "" {
		baseURL = APIClientDefaultServerURL
	}
	apiVersion = strings.Trim(strings.TrimSpace(apiVersion), "/")
	if apiVersion == "" {
		apiVersion = APIClientDefaultAPIVersion
	}
	if timeout <= 0 {
		timeout = APIClientDefaultTimeoutSeconds
	}

	return &APIClient{
		baseURL:    baseURL,
		apiVersion: apiVersion,
		token:      token,
		httpClient: &http.Client{
			Timeout: time.Duration(timeout) * time.Second,
		},
		// AI.md PART 32: User-Agent always uses original project name
		userAgent: "vidveil-cli/dev",
	}
}

// SetUserAgent sets the user agent (called from main with version)
func (c *APIClient) SetUserAgent(version string) {
	c.userAgent = fmt.Sprintf("vidveil-cli/%s", version)
}

// SetRetryPolicy configures bounded retries for idempotent requests.
func (c *APIClient) SetRetryPolicy(attempts int, delay time.Duration) {
	if attempts < 0 {
		attempts = 0
	}
	if delay < 0 {
		delay = 0
	}
	c.retryAttempts = attempts
	c.retryDelay = delay
}

func (c *APIClient) doRequest(request *http.Request) (*http.Response, error) {
	canRetry := request.Method == http.MethodGet || request.Method == http.MethodHead || request.Method == http.MethodPut || request.Method == http.MethodDelete
	if request.Body != nil && request.GetBody == nil {
		canRetry = false
	}
	for attempt := 0; ; attempt++ {
		current := request
		if attempt > 0 {
			current = request.Clone(request.Context())
			if request.GetBody != nil {
				body, err := request.GetBody()
				if err != nil {
					return nil, err
				}
				current.Body = body
			}
		}
		response, err := c.httpClient.Do(current)
		if attempt >= c.retryAttempts || !canRetry || (!isRetryableError(err) && (response == nil || !isRetryableStatus(response.StatusCode))) {
			return response, err
		}
		delay := c.retryDelayFor(attempt, response)
		if deadline, ok := request.Context().Deadline(); ok && time.Until(deadline) < delay {
			return response, err
		}
		if response != nil {
			_ = response.Body.Close()
		}
		timer := time.NewTimer(delay)
		select {
		case <-request.Context().Done():
			timer.Stop()
			return nil, request.Context().Err()
		case <-timer.C:
		}
	}
}

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	var requestError *url.Error
	if errors.As(err, &requestError) {
		err = requestError.Err
	}
	var operationError *net.OpError
	var dnsError *net.DNSError
	if errors.As(err, &operationError) || errors.As(err, &dnsError) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return true
	}
	var tlsRecordError tls.RecordHeaderError
	var tlsAlertError tls.AlertError
	return errors.As(err, &tlsRecordError) || errors.As(err, &tlsAlertError)
}

func isRetryableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func (c *APIClient) retryDelayFor(attempt int, response *http.Response) time.Duration {
	if response != nil {
		if seconds, ok := retryAfterSeconds(response.Header.Get("Retry-After")); ok {
			return time.Duration(seconds) * time.Second
		}
		if retryAt, err := http.ParseTime(response.Header.Get("Retry-After")); err == nil {
			return max(time.Until(retryAt), 0)
		}
	}
	delay := c.retryDelay
	if delay >= 30*time.Second {
		return 30 * time.Second
	}
	for range attempt {
		delay *= 2
		if delay >= 30*time.Second {
			return 30 * time.Second
		}
	}
	if delay <= 0 {
		return 0
	}
	return time.Duration(float64(delay) * (0.5 + rand.Float64()*0.5))
}

func retryAfterSeconds(value string) (int64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	seconds := int64(0)
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		if seconds > (int64(^uint64(0)>>1)-int64(digit-'0'))/10 {
			return int64(^uint64(0)>>1) / int64(time.Second), true
		}
		seconds = seconds*10 + int64(digit-'0')
	}
	return seconds, true
}

// SetLanguage sets the Accept-Language value sent with every request.
// An empty or invalid value is ignored so no header is sent, which lets the
// server fall back to its configured default locale.
func (c *APIClient) SetLanguage(language string) {
	if normalized := normalizeAcceptLanguage(language); normalized != "" {
		c.language = normalized
	}
}

// normalizeAcceptLanguage validates a language tag before it is placed in an
// HTTP header. Header values must not contain CR, LF, or other control
// characters, and only a conservative BCP 47 subset is accepted.
func normalizeAcceptLanguage(language string) string {
	language = strings.TrimSpace(language)
	if language == "" || len(language) > 35 {
		return ""
	}
	for _, r := range language {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_':
		default:
			return ""
		}
	}
	return language
}

// RedactTokenFields replaces credential values in API JSON before display.
func RedactTokenFields(responseBody []byte) ([]byte, error) {
	if len(responseBody) == 0 {
		return nil, nil
	}
	var payload any
	if err := json.Unmarshal(responseBody, &payload); err != nil {
		return nil, err
	}
	redactTokenValue(payload)
	return json.Marshal(payload)
}

func redactTokenValue(value any) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch strings.ToLower(key) {
			case "owner_token", "linked_token", "operator_token", "server_token":
				typed[key] = "[redacted]"
			default:
				redactTokenValue(child)
			}
		}
	case []any:
		for _, child := range typed {
			redactTokenValue(child)
		}
	}
}

// applyCommonHeaders sets the headers shared by every outgoing request.
func (c *APIClient) applyCommonHeaders(req *http.Request) {
	req.Header.Set("User-Agent", c.userAgent)
	if c.language != "" {
		req.Header.Set("Accept-Language", c.language)
	}
}

// Search performs a video search
func (c *APIClient) Search(query string, page, limit int, engines []string) (*SearchResponse, error) {
	params := url.Values{}
	params.Set("q", query)
	if page > 0 {
		params.Set("page", fmt.Sprintf("%d", page))
	}
	if limit > 0 {
		params.Set("limit", fmt.Sprintf("%d", limit))
	}
	if len(engines) > 0 {
		for _, e := range engines {
			params.Add("engines", e)
		}
	}

	url := fmt.Sprintf("%s/search?%s", c.GetAPIBaseURL(), params.Encode())

	var resp SearchResponse
	if err := c.get(url, &resp); err != nil {
		return nil, err
	}

	return &resp, nil
}

// GetVersion gets server version info
func (c *APIClient) GetVersion() (*VersionResponse, error) {
	url := fmt.Sprintf("%s/version", c.GetAPIBaseURL())

	var resp VersionResponse
	if err := c.get(url, &resp); err != nil {
		return nil, err
	}

	return &resp, nil
}

// CheckAuth validates a configured bearer token without changing server state.
func (c *APIClient) CheckAuth() (string, error) {
	url := fmt.Sprintf("%s/server/auth/check", c.GetAPIBaseURL())
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Kind string `json:"kind"`
		} `json:"data"`
	}
	if err := c.get(url, &response); err != nil {
		return "", err
	}
	return response.Data.Kind, nil
}

// Autodiscover gets public server metadata from the non-versioned endpoint.
func (c *APIClient) Autodiscover() (*AutodiscoverResponse, error) {
	return c.AutodiscoverChannel("")
}

// AutodiscoverChannel is retained for source compatibility; update channels
// are selected by the server and are never sent by the client.
func (c *APIClient) AutodiscoverChannel(_ string) (*AutodiscoverResponse, error) {
	endpoint := fmt.Sprintf("%s/api/autodiscover", c.baseURL)

	var envelope struct {
		Ok   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if err := c.get(endpoint, &envelope); err != nil {
		return nil, err
	}
	if !envelope.Ok || len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return nil, fmt.Errorf("%s", apiClientMessage(c.language, "cli.api.autodiscover_metadata_missing"))
	}
	var resp AutodiscoverResponse
	if err := json.Unmarshal(envelope.Data, &resp); err != nil {
		return nil, fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.autodiscover_decode_failed"), err)
	}
	resp.Ok = envelope.Ok

	return &resp, nil
}

// Health checks if the server is reachable
func (c *APIClient) Health() (bool, error) {
	url := fmt.Sprintf("%s/server/healthz", c.GetAPIBaseURL())

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return false, fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.request_failed"), err)
	}
	c.applyCommonHeaders(req)

	resp, err := c.doRequest(req)
	if err != nil {
		return false, &localizedAPIError{
			message: apiClientMessage(c.language, "cli.api.connection_failed", "url", c.baseURL, "error", err),
			cause:   err,
		}
	}
	defer func() { _ = resp.Body.Close() }()

	return resp.StatusCode == 200, nil
}

// GetBaseURL returns the base URL of the server
func (c *APIClient) GetBaseURL() string {
	return c.baseURL
}

// GetAPIBaseURL returns the versioned API base URL.
func (c *APIClient) GetAPIBaseURL() string {
	return fmt.Sprintf("%s/api/%s", c.baseURL, url.PathEscape(c.apiVersion))
}

// FetchURLResponseBytes performs a GET request and returns response body as bytes
func (c *APIClient) FetchURLResponseBytes(url string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.request_failed"), err)
	}

	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json")
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, localizeAPIError(c.language, &ConnectionError{BaseURL: c.baseURL, Err: err})
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.response_read_failed"), err)
	}

	if resp.StatusCode != 200 {
		return nil, localizeAPIError(c.language, &StatusError{StatusCode: resp.StatusCode, Body: string(body)})
	}

	return body, nil
}

// get performs a GET request and decodes JSON response
func (c *APIClient) get(url string, result interface{}) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.request_failed"), err)
	}

	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json")
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return localizeAPIError(c.language, &ConnectionError{BaseURL: c.baseURL, Err: err})
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return localizeAPIError(c.language, &StatusError{StatusCode: resp.StatusCode, Body: string(body)})
	}

	if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
		return fmt.Errorf("%s: %w", apiClientMessage(c.language, "cli.api.response_decode_failed"), err)
	}

	return nil
}
