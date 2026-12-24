// SPDX-License-Identifier: MIT
package handler

import (
	"crypto/tls"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

func TestPublicFeedFormatsAndConditionalRequests(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.SEO.Feed.MaxItems = 5
	h := &SearchHandler{appConfig: cfg, recentSearches: []recentSearch{{Query: `privacy & safety`, At: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}}}
	request := publicFeedRequest(http.MethodGet, "/feed.xml")
	response := httptest.NewRecorder()
	h.PublicFeed(response, request, true)
	if response.Code != http.StatusOK {
		t.Fatalf("Atom status = %d, want 200", response.Code)
	}
	for _, expected := range []string{"application/atom+xml; charset=utf-8", urlvar.BuildURL(request, "/feed.xml"), "privacy &amp; safety", urlvar.BuildURL(request, "/search?q=privacy+%26+safety")} {
		if !strings.Contains(response.Header().Get("Content-Type")+response.Body.String(), expected) {
			t.Errorf("Atom response missing %q: %s", expected, response.Body.String())
		}
	}
	if response.Header().Get("Cache-Control") != "public, max-age=300" || response.Header().Get("ETag") == "" || response.Header().Get("Last-Modified") == "" {
		t.Fatalf("missing feed cache validators: %#v", response.Header())
	}
	var atom struct {
		Updated string `xml:"updated"`
		Entries []struct {
			Published string `xml:"published"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(response.Body.Bytes(), &atom); err != nil {
		t.Fatalf("parse Atom feed: %v", err)
	}
	updatedAt, err := time.Parse(time.RFC3339, atom.Updated)
	if err != nil {
		t.Fatalf("parse Atom feed updated time %q: %v", atom.Updated, err)
	}
	generatedAfter := time.Now().UTC().Truncate(time.Second)
	if updatedAt.After(generatedAfter) || generatedAfter.Sub(updatedAt) >= publicFeedCacheMaxAge {
		t.Fatalf("Atom feed updated = %q, want a response-generation time within the cache window", atom.Updated)
	}
	if len(atom.Entries) != 1 || atom.Entries[0].Published != "2026-11-14T12:00:00Z" {
		t.Fatalf("Atom entry published = %#v, want recent-search creation time", atom.Entries)
	}
	repeatedAtom := httptest.NewRecorder()
	h.PublicFeed(repeatedAtom, publicFeedRequest(http.MethodGet, "/feed.xml"), true)
	if repeatedAtom.Header().Get("ETag") != response.Header().Get("ETag") {
		t.Fatalf("unchanged Atom ETag = %q, want stable %q", repeatedAtom.Header().Get("ETag"), response.Header().Get("ETag"))
	}
	rssResponse := httptest.NewRecorder()
	h.PublicFeed(rssResponse, publicFeedRequest(http.MethodGet, "/rss.xml"), false)
	unchanged := publicFeedRequest(http.MethodGet, "/rss.xml")
	unchanged.Header.Set("If-None-Match", rssResponse.Header().Get("ETag"))
	unchangedResponse := httptest.NewRecorder()
	h.PublicFeed(unchangedResponse, unchanged, false)
	if unchangedResponse.Code != http.StatusNotModified {
		t.Fatalf("unchanged RSS feed response = %d, want 304", unchangedResponse.Code)
	}

	conditional := publicFeedRequest(http.MethodGet, "/rss.xml")
	conditional.Header.Set("If-Modified-Since", rssResponse.Header().Get("Last-Modified"))
	notModified := httptest.NewRecorder()
	h.PublicFeed(notModified, conditional, false)
	if notModified.Code != http.StatusNotModified || notModified.Body.Len() != 0 {
		t.Fatalf("conditional RSS response = %d %q, want empty 304", notModified.Code, notModified.Body.String())
	}

	head := publicFeedRequest(http.MethodHead, "/rss.xml")
	feed := httptest.NewRecorder()
	h.PublicFeed(feed, head, false)
	if feed.Code != http.StatusOK || feed.Body.Len() != 0 || !strings.Contains(feed.Header().Get("Content-Type"), "application/rss+xml") {
		t.Fatalf("RSS HEAD response = %d, content-type %q, body %q", feed.Code, feed.Header().Get("Content-Type"), feed.Body.String())
	}
}

func TestPublicFeedEmptyIsValid(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	for _, atom := range []bool{true, false} {
		path := "/rss.xml"
		if atom {
			path = "/feed.xml"
		}
		response := httptest.NewRecorder()
		h.PublicFeed(response, publicFeedRequest(http.MethodGet, path), atom)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "<?xml") {
			t.Fatalf("empty feed atom=%t: status=%d body=%q", atom, response.Code, response.Body.String())
		}
		if response.Header().Get("Last-Modified") == "" {
			t.Fatalf("empty feed atom=%t omitted the HTTP Last-Modified validator", atom)
		}
		if atom && !strings.Contains(response.Body.String(), "<updated>") {
			t.Fatalf("empty Atom feed must include its required feed update timestamp: %s", response.Body.String())
		}
		if atom {
			var emptyAtom struct {
				Updated string `xml:"updated"`
			}
			if err := xml.Unmarshal(response.Body.Bytes(), &emptyAtom); err != nil || emptyAtom.Updated == "" {
				t.Fatalf("empty Atom feed update timestamp = %q, parse error = %v", emptyAtom.Updated, err)
			}
		}
		if !atom && strings.Contains(response.Body.String(), "<lastBuildDate>") {
			t.Fatalf("empty RSS feed must omit lastBuildDate: %s", response.Body.String())
		}
		if !atom {
			conditional := publicFeedRequest(http.MethodGet, path)
			conditional.Header.Set("If-None-Match", response.Header().Get("ETag"))
			unchanged := httptest.NewRecorder()
			h.PublicFeed(unchanged, conditional, false)
			if unchanged.Code != http.StatusNotModified {
				t.Fatalf("unchanged empty RSS feed status = %d, want 304", unchanged.Code)
			}
		}
	}
}

func TestPublicFeedRejectsOtherMethods(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	response := httptest.NewRecorder()
	h.PublicFeed(response, publicFeedRequest(http.MethodPost, "/feed.xml"), true)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST feed response = %d Allow=%q, want 405 GET, HEAD", response.Code, response.Header().Get("Allow"))
	}
}

func publicFeedRequest(method, path string) *http.Request {
	request := httptest.NewRequest(method, path, nil)
	request.Host = "vidveil.example"
	request.TLS = &tls.ConnectionState{}
	return request
}
