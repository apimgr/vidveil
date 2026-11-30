// SPDX-License-Identifier: MIT
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/client/paths"
)

// Favorite is a private item saved by the authenticated anonymous owner.
type Favorite struct {
	ID        int64     `json:"id"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Thumbnail string    `json:"thumbnail,omitempty"`
	Source    string    `json:"source,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ListFavorites returns favorites belonging to the configured owner token.
func (c *APIClient) ListFavorites() ([]Favorite, error) {
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Favorites []Favorite `json:"favorites"`
		} `json:"data"`
	}
	if err := c.request(http.MethodGet, "/favorites", nil, &response); err != nil {
		return nil, err
	}
	if !response.OK {
		return nil, fmt.Errorf("server could not list favorites")
	}
	return response.Data.Favorites, nil
}

// AddFavorite saves a URL and title for the configured anonymous owner.
func (c *APIClient) AddFavorite(favorite Favorite) error {
	requestBody := struct {
		URL       string `json:"url"`
		Title     string `json:"title"`
		Thumbnail string `json:"thumbnail,omitempty"`
		Source    string `json:"source,omitempty"`
	}{URL: favorite.URL, Title: favorite.Title, Thumbnail: favorite.Thumbnail, Source: favorite.Source}
	var response struct {
		OK bool `json:"ok"`
	}
	if err := c.request(http.MethodPost, "/favorites", requestBody, &response); err != nil {
		return err
	}
	if !response.OK {
		return fmt.Errorf("server could not add favorite")
	}
	return nil
}

// RemoveFavorite deletes one favorite owned by the configured token.
func (c *APIClient) RemoveFavorite(id int64) error {
	var response struct {
		OK bool `json:"ok"`
	}
	if err := c.request(http.MethodDelete, fmt.Sprintf("/favorites/%d", id), nil, &response); err != nil {
		return err
	}
	if !response.OK {
		return fmt.Errorf("server could not remove favorite")
	}
	return nil
}

// ClearFavorites deletes all favorites owned by the configured token.
func (c *APIClient) ClearFavorites() error {
	var response struct {
		OK bool `json:"ok"`
	}
	if err := c.request(http.MethodDelete, "/favorites", nil, &response); err != nil {
		return err
	}
	if !response.OK {
		return fmt.Errorf("server could not clear favorites")
	}
	return nil
}

func (c *APIClient) request(method, endpoint string, payload, result interface{}) error {
	if endpoint == "" || !strings.HasPrefix(endpoint, "/") || strings.HasPrefix(endpoint, "//") || strings.Contains(endpoint, "..") {
		return fmt.Errorf("invalid API endpoint")
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodDelete:
	default:
		return fmt.Errorf("unsupported API method %q", method)
	}
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encoding API request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	requestURL := c.GetAPIBaseURL() + endpoint
	req, err := http.NewRequest(method, requestURL, body)
	if err != nil {
		return fmt.Errorf("creating API request: %w", err)
	}
	c.applyCommonHeaders(req)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token := c.Token(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return &ConnectionError{BaseURL: c.baseURL, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading API response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &StatusError{StatusCode: resp.StatusCode, Body: string(responseBody)}
	}
	if err := c.CaptureIssuedOwnerToken(responseBody); err != nil {
		return err
	}
	if result != nil && len(responseBody) > 0 {
		if err := json.Unmarshal(responseBody, result); err != nil {
			return fmt.Errorf("decoding API response: %w", err)
		}
	}
	return nil
}

// CaptureIssuedOwnerToken stores a newly issued primary owner token without
// exposing it in command output or logs.
func (c *APIClient) CaptureIssuedOwnerToken(responseBody []byte) error {
	var envelope struct {
		Data struct {
			OwnerToken string `json:"owner_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		return nil
	}
	token := envelope.Data.OwnerToken
	if token == "" || c.Token() != "" {
		return nil
	}
	if !isValidIssuedOwnerToken(token) {
		return fmt.Errorf("server returned an invalid owner token")
	}
	if err := c.saveOwnerToken(token); err != nil {
		return fmt.Errorf("owner token was issued but could not be saved securely: %w", err)
	}
	c.SetToken(token)
	return nil
}

// SaveIssuedLinkedToken persists a newly issued linked token in an explicit
// user-selected file and never returns the token value.
func SaveIssuedLinkedToken(responseBody []byte, tokenFilePath string) error {
	var envelope struct {
		Data struct {
			LinkedToken string `json:"linked_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		return nil
	}
	token := envelope.Data.LinkedToken
	if token == "" {
		return nil
	}
	if !isValidIssuedOwnerToken(token) {
		return fmt.Errorf("server returned an invalid linked token")
	}
	if strings.TrimSpace(tokenFilePath) == "" {
		return fmt.Errorf("server issued a linked token; retry with --token-output-file to save it securely")
	}
	if err := PersistTokenFile(tokenFilePath, token); err != nil {
		return fmt.Errorf("linked token was issued but could not be saved securely: %w", err)
	}
	return nil
}

func isValidIssuedOwnerToken(token string) bool {
	if len(token) != 36 || !strings.HasPrefix(token, "own_") {
		return false
	}
	for _, char := range token[4:] {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') {
			return false
		}
	}
	return true
}

func persistIssuedOwnerToken(token string) error {
	return PersistTokenFile(paths.TokenFile(), token)
}

// PersistTokenFile stores a token in a user-only file without printing it.
func PersistTokenFile(tokenPath, token string) error {
	if strings.TrimSpace(tokenPath) == "" || token == "" {
		return fmt.Errorf("token file path and token are required")
	}
	absoluteTokenPath, err := filepath.Abs(tokenPath)
	if err != nil {
		return fmt.Errorf("resolving token file path: %w", err)
	}
	tokenPath = absoluteTokenPath
	tokenDir := filepath.Dir(tokenPath)
	if err := os.MkdirAll(tokenDir, 0700); err != nil {
		return fmt.Errorf("creating token directory: %w", err)
	}
	if err := verifyPrivateTokenDirectory(tokenDir); err != nil {
		return fmt.Errorf("verifying token directory ownership: %w", err)
	}
	return writePrivateFile(tokenPath, strings.NewReader(token), "token")
}

// PersistBinaryResponse streams a binary API response to a private user file.
func PersistBinaryResponse(outputPath string, responseBody io.Reader) error {
	if strings.TrimSpace(outputPath) == "" || responseBody == nil {
		return fmt.Errorf("binary output path and response body are required")
	}
	absoluteOutputPath, err := filepath.Abs(outputPath)
	if err != nil {
		return fmt.Errorf("resolving binary output path: %w", err)
	}
	outputPath = absoluteOutputPath
	outputDir := filepath.Dir(outputPath)
	if err := os.MkdirAll(outputDir, 0700); err != nil {
		return fmt.Errorf("creating binary output directory: %w", err)
	}
	if err := verifyPrivateTokenDirectory(outputDir); err != nil {
		return fmt.Errorf("verifying binary output directory: %w", err)
	}
	return writePrivateFile(outputPath, responseBody, "binary output")
}

func writePrivateFile(path string, contents io.Reader, label string) (returnErr error) {
	if err := verifyPrivateOutputFile(path, label); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".vidveil-private-*")
	if err != nil {
		return fmt.Errorf("creating temporary %s file: %w", label, err)
	}
	temporaryPath := file.Name()
	defer func() {
		if err := os.Remove(temporaryPath); err != nil && !os.IsNotExist(err) {
			returnErr = errors.Join(returnErr, fmt.Errorf("removing temporary %s file: %w", label, err))
		}
	}()
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return fmt.Errorf("securing temporary %s file: %w", label, err)
	}
	if _, err := io.Copy(file, contents); err != nil {
		_ = file.Close()
		return fmt.Errorf("writing temporary %s file: %w", label, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("syncing temporary %s file: %w", label, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("closing temporary %s file: %w", label, err)
	}
	if err := verifyPrivateOutputFile(path, label); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("replacing existing %s file: %w", label, err)
		}
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("installing %s file: %w", label, err)
	}
	return verifyPrivateOutputFile(path, label)
}

func verifyPrivateOutputFile(path, label string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking existing %s file: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%s file must be a regular file, not a symbolic link", label)
	}
	if !privateOutputPath(path, info) {
		return fmt.Errorf("%s file must be private and owned by the current user (mode %04o)", label, info.Mode().Perm())
	}
	return nil
}

func verifyPrivateTokenDirectory(tokenDir string) error {
	info, err := os.Stat(tokenDir)
	if err != nil {
		return err
	}
	if !privateOutputDirectory(tokenDir, info) {
		return fmt.Errorf("directory must be private and owned by the current user (mode %04o)", info.Mode().Perm())
	}
	return nil
}
