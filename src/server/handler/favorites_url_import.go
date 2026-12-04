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

func (h *SearchHandler) fetchFavoriteMetadata(ctx context.Context, raw string) (importFavoriteEntry, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || (parsed.Port() != "" && parsed.Port() != "443") || parsed.User != nil || isPrivateHost(parsed.Hostname()) {
		return importFavoriteEntry{}, false
	}
	name := ""
	if h.engineMgr == nil {
		return importFavoriteEntry{}, false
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
		if parseErr == nil && strings.EqualFold(parsed.Hostname(), base.Hostname()) {
			name = info.Name
			break
		}
	}
	if name == "" || !isAllowedProxyHost(parsed.Hostname()) {
		return importFavoriteEntry{}, false
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return importFavoriteEntry{}, false
	}
	request.Header.Set("User-Agent", "VidVeil/1.0 (+https://x.scour.li)")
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
		return importFavoriteEntry{}, false
	}
	defer func() { _ = response.Body.Close() }()
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode < 200 || response.StatusCode >= 300 || (mediaType != "text/html" && mediaType != "application/xhtml+xml") {
		return importFavoriteEntry{}, false
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadataBytes+1))
	if err != nil || len(body) > maxMetadataBytes {
		return importFavoriteEntry{}, false
	}
	title, description, thumbnail := extractFavoriteMetadata(body)
	if title == "" {
		return importFavoriteEntry{}, false
	}
	if thumbnail != "" {
		if imageURL, parseErr := url.Parse(thumbnail); parseErr == nil {
			thumbnail = parsed.ResolveReference(imageURL).String()
			if imageURL.Scheme != "" && imageURL.Scheme != "https" {
				thumbnail = ""
			}
		} else {
			thumbnail = ""
		}
	}
	if len(title) > 300 {
		title = title[:300]
	}
	if len(description) > 2000 {
		description = description[:2000]
	}
	return importFavoriteEntry{URL: parsed.String(), Title: title, Description: description, Thumbnail: thumbnail, Source: name}, true
}

func extractFavoriteMetadata(body []byte) (title, description, thumbnail string) {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return "", "", ""
	}
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode {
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
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(doc)
	return title, description, thumbnail
}
