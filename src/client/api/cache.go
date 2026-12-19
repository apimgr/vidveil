// SPDX-License-Identifier: MIT
package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/client/paths"
)

type apiResponseCache struct {
	directory string
	ttl       time.Duration
	maxBytes  int64
	mutex     sync.Mutex
}

type cachedAPIResponse struct {
	StatusCode int         `json:"status_code"`
	Status     string      `json:"status"`
	Header     http.Header `json:"header"`
	Body       []byte      `json:"body"`
	StoredAt   time.Time   `json:"stored_at"`
}

func (cache *apiResponseCache) load(request *http.Request) (*http.Response, bool) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if !cache.ensurePrivateDirectory() {
		return nil, false
	}
	path := cache.pathForRequest(request)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > cache.maxBytes || !privateOutputPath(path, info) {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var cached cachedAPIResponse
	if json.Unmarshal(data, &cached) != nil || cached.StatusCode != http.StatusOK {
		_ = os.Remove(path)
		return nil, false
	}
	age := time.Since(cached.StoredAt)
	if age < 0 || age >= cache.ttl {
		_ = os.Remove(path)
		return nil, false
	}
	return &http.Response{
		StatusCode:    cached.StatusCode,
		Status:        cached.Status,
		Header:        cached.Header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(cached.Body)),
		ContentLength: int64(len(cached.Body)),
		Request:       request,
	}, true
}

func (cache *apiResponseCache) store(request *http.Request, response *http.Response) {
	if !cacheableAPIResponse(response) {
		return
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if !cache.ensurePrivateDirectory() {
		return
	}
	body, complete, err := readCacheableResponseBody(response, cache.maxBytes)
	if err != nil || !complete {
		return
	}
	entry := cachedAPIResponse{
		StatusCode: response.StatusCode,
		Status:     response.Status,
		Header:     cacheableResponseHeaders(response.Header),
		Body:       body,
		StoredAt:   time.Now().UTC(),
	}
	data, err := json.Marshal(entry)
	if err != nil || int64(len(data)) > cache.maxBytes {
		return
	}
	cache.evictFor(int64(len(data)))
	cache.write(cache.pathForRequest(request), data)
}

func cacheableAPIResponse(response *http.Response) bool {
	if response == nil || response.StatusCode != http.StatusOK || response.Body == nil || response.Header.Get("Set-Cookie") != "" {
		return false
	}
	if cacheControlDisablesStorage(response.Header.Values("Cache-Control")) {
		return false
	}
	for _, value := range response.Header.Values("Vary") {
		if strings.TrimSpace(value) == "*" {
			return false
		}
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	return err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"))
}

func cacheControlDisablesStorage(values []string) bool {
	for _, value := range values {
		for _, directive := range strings.Split(value, ",") {
			directive = strings.ToLower(strings.TrimSpace(strings.SplitN(directive, "=", 2)[0]))
			if directive == "no-store" || directive == "no-cache" {
				return true
			}
		}
	}
	return false
}

func readCacheableResponseBody(response *http.Response, maxBytes int64) ([]byte, bool, error) {
	if response == nil || response.Body == nil || maxBytes < 1 {
		return nil, false, nil
	}
	body := response.Body
	contents, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		response.Body = &replayReadCloser{Reader: io.MultiReader(bytes.NewReader(contents), body), closer: body}
		return contents, false, err
	}
	if int64(len(contents)) > maxBytes {
		response.Body = &replayReadCloser{Reader: io.MultiReader(bytes.NewReader(contents), body), closer: body}
		return nil, false, nil
	}
	_ = body.Close()
	response.Body = io.NopCloser(bytes.NewReader(contents))
	return contents, true, nil
}

type replayReadCloser struct {
	io.Reader
	closer io.Closer
}

func (body *replayReadCloser) Close() error {
	return body.closer.Close()
}

func cacheableResponseHeaders(header http.Header) http.Header {
	result := make(http.Header)
	for _, name := range []string{"Content-Type", "Content-Language", "ETag", "Last-Modified"} {
		for _, value := range header.Values(name) {
			result.Add(name, value)
		}
	}
	return result
}

func (cache *apiResponseCache) pathForRequest(request *http.Request) string {
	var identity strings.Builder
	identity.WriteString(request.Method)
	identity.WriteByte('\n')
	identity.WriteString(request.URL.String())
	keys := make([]string, 0, len(request.Header))
	for key := range request.Header {
		keys = append(keys, http.CanonicalHeaderKey(key))
	}
	sort.Strings(keys)
	for _, key := range keys {
		identity.WriteByte('\n')
		identity.WriteString(key)
		for _, value := range request.Header.Values(key) {
			identity.WriteByte(':')
			if strings.EqualFold(key, "Authorization") {
				digest := sha256.Sum256([]byte(value))
				identity.WriteString(hex.EncodeToString(digest[:]))
			} else {
				identity.WriteString(value)
			}
		}
	}
	digest := sha256.Sum256([]byte(identity.String()))
	return filepath.Join(cache.directory, hex.EncodeToString(digest[:])+".json")
}

func (cache *apiResponseCache) ensurePrivateDirectory() bool {
	if info, err := os.Lstat(cache.directory); err == nil && !info.IsDir() {
		return false
	}
	if err := os.MkdirAll(cache.directory, 0700); err != nil {
		return false
	}
	if err := os.Chmod(cache.directory, 0700); err != nil {
		return false
	}
	if err := paths.EnsurePathOwnership(cache.directory); err != nil {
		return false
	}
	info, err := os.Stat(cache.directory)
	return err == nil && privateOutputDirectory(cache.directory, info)
}

func (cache *apiResponseCache) write(path string, data []byte) {
	temporary, err := os.CreateTemp(cache.directory, ".api-cache-*.tmp")
	if err != nil {
		return
	}
	temporaryPath := temporary.Name()
	defer func() {
		_ = os.Remove(temporaryPath)
	}()
	if temporary.Chmod(0600) != nil || paths.EnsurePathOwnership(temporaryPath) != nil {
		_ = temporary.Close()
		return
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return
	}
	if temporary.Sync() != nil || temporary.Close() != nil {
		return
	}
	if os.Rename(temporaryPath, path) == nil {
		_ = os.Chmod(path, 0600)
	}
}

func (cache *apiResponseCache) evictFor(nextSize int64) {
	entries, err := os.ReadDir(cache.directory)
	if err != nil {
		return
	}
	type cacheFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	files := make([]cacheFile, 0, len(entries))
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(cache.directory, entry.Name())
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !privateOutputPath(path, info) {
			_ = os.Remove(path)
			continue
		}
		files = append(files, cacheFile{path: path, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
	}
	sort.Slice(files, func(left, right int) bool { return files[left].modTime.Before(files[right].modTime) })
	for _, file := range files {
		if total+nextSize <= cache.maxBytes {
			break
		}
		if os.Remove(file.path) == nil {
			total -= file.size
		}
	}
}
