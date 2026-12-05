// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - API Client
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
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
	baseURL    string
	apiVersion string
	token      string
	httpClient *http.Client
	userAgent  string
	language   string
	tokenMu    sync.RWMutex
	saverMu    sync.RWMutex
	tokenSaver func(string) error
}

// DoAPIRequest sends a request to an API path and leaves the response body
// open for the caller to stream or decode.
func (c *APIClient) DoAPIRequest(method, apiPath string, body io.Reader) (*http.Response, error) {
	if !isSupportedAPIRequestMethod(method) {
		return nil, fmt.Errorf("unsupported API method %q", method)
	}
	parsedPath, err := validateAPIRequestPath(apiPath)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, strings.TrimRight(c.baseURL, "/")+parsedPath, body)
	if err != nil {
		return nil, fmt.Errorf("creating API request: %w", err)
	}
	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json, */*")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &ConnectionError{BaseURL: c.baseURL, Err: err}
	}
	return resp, nil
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

func validateAPIRequestPath(apiPath string) (string, error) {
	parsed, err := url.ParseRequestURI(apiPath)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.Fragment != "" || !strings.HasPrefix(parsed.Path, "/api/") {
		return "", fmt.Errorf("API path must be a server-relative /api/... path")
	}
	decodedPath, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil || !strings.HasPrefix(decodedPath, "/api/") || path.Clean(decodedPath) != decodedPath {
		return "", fmt.Errorf("invalid API path")
	}
	for _, segment := range strings.Split(decodedPath, "/") {
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("invalid API path")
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
	Ok      bool   `json:"ok"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Built   string `json:"build_date"`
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
	Primary       string                    `json:"primary"`
	APIVersion    string                    `json:"api_version"`
	Timeout       int                       `json:"timeout"`
	Retry         int                       `json:"retry"`
	RetryDelay    int                       `json:"retry_delay"`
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

// Autodiscover gets server connection defaults from the non-versioned autodiscover endpoint.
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
	var resp AutodiscoverResponse
	if len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, &resp); err != nil {
			return nil, fmt.Errorf("decoding autodiscover data: %w", err)
		}
		resp.Ok = envelope.Ok
	} else if err := c.get(endpoint, &resp); err != nil {
		return nil, err
	}
	if resp.Primary == "" && len(resp.URLs) > 0 {
		resp.Primary = resp.URLs[0]
	}
	if resp.APIVersion == "" {
		resp.APIVersion = resp.API.CurrentVersion
	}

	return &resp, nil
}

// Health checks if the server is reachable
func (c *APIClient) Health() (bool, error) {
	url := fmt.Sprintf("%s/server/healthz", c.GetAPIBaseURL())

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return false, err
	}
	c.applyCommonHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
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
		return nil, fmt.Errorf("creating request: %w", err)
	}

	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json")
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &ConnectionError{BaseURL: c.baseURL, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, &StatusError{StatusCode: resp.StatusCode, Body: string(body)}
	}

	return body, nil
}

// get performs a GET request and decodes JSON response
func (c *APIClient) get(url string, result interface{}) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json")
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return &ConnectionError{BaseURL: c.baseURL, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return &StatusError{StatusCode: resp.StatusCode, Body: string(body)}
	}

	if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}

	return nil
}
