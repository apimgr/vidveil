// SPDX-License-Identifier: MIT
package handler

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/model"
	"golang.org/x/net/html"
)

const (
	maxFavoriteImportBytes       = 1 << 20
	maxFavoriteImportURLs        = 200
	maxFavoriteImportConcurrency = 8
	maxMetadataBytes             = 2 << 20
)

var importURLPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)

type favoriteImportEngine interface {
	BaseURL() string
	IsAvailable() bool
}

func parseFavoriteImportURLs(reader io.Reader) ([]string, error) {
	content, err := io.ReadAll(io.LimitReader(reader, maxFavoriteImportBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxFavoriteImportBytes {
		return nil, fmt.Errorf("favorites import exceeds size limit")
	}

	seen := make(map[string]struct{})
	urls := make([]string, 0)
	add := func(raw string) {
		raw = strings.TrimSpace(strings.TrimRight(raw, `.,;:!?)]}"'`))
		parsed, parseErr := url.Parse(raw)
		if parseErr != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil {
			return
		}
		if _, exists := seen[raw]; exists {
			return
		}
		seen[raw] = struct{}{}
		urls = append(urls, raw)
	}

	if strings.Contains(strings.ToLower(string(content)), "<") {
		doc, parseErr := html.Parse(strings.NewReader(string(content)))
		if parseErr != nil {
			return nil, parseErr
		}
		var visit func(*html.Node)
		visit = func(node *html.Node) {
			if node.Type == html.ElementNode && node.Data == "a" {
				for _, attr := range node.Attr {
					if attr.Key == "href" {
						add(attr.Val)
					}
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				visit(child)
			}
		}
		visit(doc)
	}
	for _, match := range importURLPattern.FindAll(content, maxFavoriteImportURLs+1) {
		add(string(match))
	}
	if len(urls) > maxFavoriteImportURLs {
		return nil, fmt.Errorf("favorites import exceeds %d URLs", maxFavoriteImportURLs)
	}
	return urls, nil
}

func (h *SearchHandler) importFavoriteURLs(ctx context.Context, urls []string) []importFavoriteEntry {
	if len(urls) == 0 {
		return []importFavoriteEntry{}
	}
	fetch := h.favoriteMetadataFetcher
	if fetch == nil {
		fetch = h.fetchFavoriteMetadata
	}
	workerCount := min(maxFavoriteImportConcurrency, len(urls))
	entriesByIndex := make([]importFavoriteEntry, len(urls))
	accepted := make([]bool, len(urls))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range workerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					continue
				}
				entry, ok := fetch(ctx, urls[index])
				if ok {
					entriesByIndex[index] = entry
					accepted[index] = true
				}
			}
		}()
	}
	for index := range urls {
		select {
		case jobs <- index:
		case <-ctx.Done():
			close(jobs)
			workers.Wait()
			return collectFavoriteImportEntries(entriesByIndex, accepted)
		}
	}
	close(jobs)
	workers.Wait()
	return collectFavoriteImportEntries(entriesByIndex, accepted)
}

func collectFavoriteImportEntries(entries []importFavoriteEntry, accepted []bool) []importFavoriteEntry {
	collected := make([]importFavoriteEntry, 0, len(entries))
	for index, ok := range accepted {
		if ok {
			collected = append(collected, entries[index])
		}
	}
	return collected
}

func (h *SearchHandler) enrichFavoriteMedia(ctx context.Context, entries []importFavoriteEntry) []importFavoriteEntry {
	urls := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Thumbnail == "" || entry.PreviewURL == "" {
			urls = append(urls, entry.URL)
		}
	}
	if len(urls) == 0 {
		return entries
	}

	fetched := make(map[string]importFavoriteEntry, len(urls))
	for _, entry := range h.importFavoriteURLs(ctx, urls) {
		fetched[entry.URL] = entry
	}
	for i := range entries {
		metadata, ok := fetched[entries[i].URL]
		if !ok {
			continue
		}
		if entries[i].Thumbnail == "" {
			entries[i].Thumbnail = metadata.Thumbnail
		}
		if entries[i].PreviewURL == "" {
			entries[i].PreviewURL = metadata.PreviewURL
		}
	}
	return entries
}

func (h *SearchHandler) fetchFavoriteMetadata(ctx context.Context, raw string) (importFavoriteEntry, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || (parsed.Port() != "" && parsed.Port() != "443") || parsed.User != nil || isPrivateHost(parsed.Hostname()) {
		return importFavoriteEntry{}, false
	}
	name := h.favoriteImportSource(parsed.Hostname())
	if name == "" || !isAllowedProxyHost(parsed.Hostname()) {
		return importFavoriteEntry{}, false
	}
	body, ok := h.fetchFavoritePage(ctx, parsed.String())
	if !ok {
		return importFavoriteEntry{}, false
	}
	return favoriteImportEntryFromPage(parsed, name, body)
}

func (h *SearchHandler) favoriteImportSource(hostname string) string {
	if h.engineMgr == nil {
		return ""
	}
	for _, info := range h.engineMgr.ListEngines() {
		eng, ok := h.engineMgr.GetEngine(info.Name)
		if !ok || !eng.IsAvailable() {
			continue
		}
		engineWithURL, ok := eng.(favoriteImportEngine)
		if !ok {
			continue
		}
		base, parseErr := url.Parse(engineWithURL.BaseURL())
		if parseErr == nil && strings.EqualFold(hostname, base.Hostname()) {
			return info.Name
		}
	}
	return ""
}

func (h *SearchHandler) fetchFavoritePage(ctx context.Context, pageURL string) ([]byte, bool) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, false
	}
	request.Header.Set("User-Agent", paths.ProjectName+"/"+version.GetVersion())
	request.Header.Set("Accept", "text/html,application/xhtml+xml")
	client := h.getProxyClient(8 * time.Second)
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || (next.URL.Port() != "" && next.URL.Port() != "443") {
			return fmt.Errorf("redirect to unsupported URL blocked")
		}
		return proxyCheckRedirect(next, via)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, false
	}
	defer func() { _ = response.Body.Close() }()
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode < 200 || response.StatusCode >= 300 || (mediaType != "text/html" && mediaType != "application/xhtml+xml") {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadataBytes+1))
	if err != nil || len(body) > maxMetadataBytes {
		return nil, false
	}
	return body, true
}

func favoriteImportEntryFromPage(parsed *url.URL, name string, body []byte) (importFavoriteEntry, bool) {
	title, description, thumbnail, preview := extractFavoriteMetadata(body)
	if title == "" || !model.IsValidVideoMetadata(title, description) {
		return importFavoriteEntry{}, false
	}
	thumbnail = normalizeFavoriteMediaURL(thumbnail, parsed.String())
	preview = normalizeFavoriteMediaURL(preview, parsed.String())
	if len(title) > 300 {
		title = title[:300]
	}
	if len(description) > 2000 {
		description = description[:2000]
	}
	return importFavoriteEntry{URL: parsed.String(), Title: title, Description: description, Thumbnail: thumbnail, PreviewURL: preview, Source: name}, true
}

func normalizeFavoriteMediaURL(raw, pageURL string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	mediaURL, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if pageURL != "" {
		baseURL, err := url.Parse(pageURL)
		if err != nil {
			return ""
		}
		mediaURL = baseURL.ResolveReference(mediaURL)
	}
	if mediaURL.Scheme != "https" || mediaURL.Hostname() == "" || mediaURL.User != nil ||
		(mediaURL.Port() != "" && mediaURL.Port() != "443") || !isAllowedProxyHost(mediaURL.Hostname()) {
		return ""
	}
	return mediaURL.String()
}

func extractFavoriteMetadata(body []byte) (title, description, thumbnail, preview string) {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return "", "", "", ""
	}
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode {
			if node.Data == "video" || (node.Data == "source" && node.Parent != nil && node.Parent.Data == "video") {
				if value, exists := favoriteHTMLAttribute(node, "src"); exists && preview == "" {
					preview = value
				}
			}
			if node.Data == "title" && title == "" && node.FirstChild != nil {
				title = strings.TrimSpace(node.FirstChild.Data)
			}
			if node.Data == "meta" {
				var key, value string
				for _, attr := range node.Attr {
					switch strings.ToLower(attr.Key) {
					case "property", "name":
						key = strings.ToLower(attr.Val)
					case "content":
						value = strings.TrimSpace(attr.Val)
					}
				}
				switch key {
				case "og:title", "twitter:title":
					if value != "" {
						title = value
					}
				case "og:description", "description", "twitter:description":
					if description == "" {
						description = value
					}
				case "og:image", "twitter:image":
					if thumbnail == "" {
						thumbnail = value
					}
				case "og:video", "og:video:url", "og:video:secure_url", "twitter:player:stream":
					if preview == "" {
						preview = value
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(doc)
	return title, description, thumbnail, preview
}

func favoriteHTMLAttribute(node *html.Node, key string) (string, bool) {
	for _, attr := range node.Attr {
		if strings.EqualFold(attr.Key, key) {
			return strings.TrimSpace(attr.Val), true
		}
	}
	return "", false
}
