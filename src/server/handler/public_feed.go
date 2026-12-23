// SPDX-License-Identifier: MIT
package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

type rssFeedItem struct {
	Title       string `xml:"title"`
	Description string `xml:"description"`
	Link        string `xml:"link"`
	GUID        string `xml:"guid"`
	Date        string `xml:"pubDate"`
}

type rssFeed struct {
	XMLName xml.Name `xml:"rss"`
	Version string   `xml:"version,attr"`
	Channel struct {
		Title         string        `xml:"title"`
		Link          string        `xml:"link"`
		Description   string        `xml:"description"`
		LastBuildDate string        `xml:"lastBuildDate,omitempty"`
		Items         []rssFeedItem `xml:"item"`
	} `xml:"channel"`
}

func (h *SearchHandler) PublicFeed(w http.ResponseWriter, r *http.Request, atom bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	config := h.publicFeedConfig()
	title := publicFeedTitle(config)
	items := h.publicFeedItems(config.Server.SEO.Feed.MaxItems)
	generatedAt := time.Now().UTC().Truncate(time.Second)
	updatedAt := h.recentSearchFeedCreatedAt
	if updatedAt.IsZero() {
		updatedAt = generatedAt
	}
	if len(items) > 0 {
		updatedAt = items[0].At.UTC().Truncate(time.Second)
	}
	if atom {
		updatedAt = generatedAt
	}
	data, contentType := marshalPublicFeed(r, atom, title, items, updatedAt)
	writePublicFeed(w, r, data, contentType, updatedAt)
}

func (h *SearchHandler) publicFeedConfig() *config.AppConfig {
	if h.appConfig != nil {
		return h.appConfig
	}
	return config.DefaultAppConfig()
}

func publicFeedTitle(appConfig *config.AppConfig) string {
	title := strings.TrimSpace(appConfig.Server.SEO.Feed.Title)
	if title == "" {
		title = strings.TrimSpace(appConfig.Server.Branding.Title)
	}
	if title == "" {
		return "vidveil"
	}
	return title
}

func (h *SearchHandler) publicFeedItems(maxItems int) []recentSearch {
	items := h.recentSearchSnapshot()
	if maxItems >= 1 && maxItems <= 200 && len(items) > maxItems {
		return items[:maxItems]
	}
	return items
}

func marshalPublicFeed(r *http.Request, atom bool, title string, items []recentSearch, generatedAt time.Time) ([]byte, string) {
	if atom {
		return marshalAtomFeed(r, title, items, generatedAt), "application/atom+xml; charset=utf-8"
	}
	return marshalRSSFeed(r, title, items), "application/rss+xml; charset=utf-8"
}

func marshalAtomFeed(r *http.Request, title string, items []recentSearch, generatedAt time.Time) []byte {
	updatedAt := generatedAt.UTC().Truncate(time.Second)
	permalink := urlvar.BuildURL(r, "/feed.xml")
	feed := atomFeed{
		XMLNS: "http://www.w3.org/2005/Atom", Title: title, ID: permalink,
		Updated: updatedAt.Format(time.RFC3339),
		Link:    atomLink{Href: permalink, Rel: "self", Type: "application/atom+xml"},
	}
	for _, item := range items {
		itemPermalink := publicFeedItemURL(r, item.Query)
		entryTitle, summary := publicFeedItemText(item.Query)
		feed.Entries = append(feed.Entries, atomEntry{
			Title: entryTitle, Summary: summary, ID: itemPermalink,
			Published: item.At.UTC().Format(time.RFC3339), Updated: item.At.UTC().Format(time.RFC3339), Link: atomLink{Href: itemPermalink},
		})
	}
	data, _ := xml.Marshal(feed)
	return data
}

func marshalRSSFeed(r *http.Request, title string, items []recentSearch) []byte {
	feed := rssFeed{Version: "2.0"}
	feed.Channel.Title = title
	feed.Channel.Link = urlvar.BuildURL(r, "/rss.xml")
	feed.Channel.Description = title
	if len(items) > 0 {
		feed.Channel.LastBuildDate = items[0].At.UTC().Format(time.RFC822Z)
	}
	for _, item := range items {
		itemPermalink := publicFeedItemURL(r, item.Query)
		entryTitle, summary := publicFeedItemText(item.Query)
		feed.Channel.Items = append(feed.Channel.Items, rssFeedItem{
			Title: entryTitle, Description: summary, Link: itemPermalink,
			GUID: itemPermalink, Date: item.At.UTC().Format(time.RFC822Z),
		})
	}
	data, _ := xml.Marshal(feed)
	return data
}

func publicFeedItemURL(r *http.Request, query string) string {
	return urlvar.BuildURL(r, "/search?q="+url.QueryEscape(query))
}

func publicFeedItemText(query string) (string, string) {
	plainText := cleanXMLText(query)
	return truncateRunes(plainText, 140), truncateRunes(plainText, 280)
}

func writePublicFeed(w http.ResponseWriter, r *http.Request, data []byte, contentType string, lastModified time.Time) {
	body := append([]byte(xml.Header), data...)
	tag := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(tag[:]) + `"`
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", etag)
	w.Header().Set("Last-Modified", lastModified.Format(http.TimeFormat))
	if etagListMatches(r.Header.Get("If-None-Match"), etag) || (r.Header.Get("If-None-Match") == "" && r.Header.Get("If-Modified-Since") != "" && !lastModified.After(parseHTTPDate(r.Header.Get("If-Modified-Since")))) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(body); err != nil {
		return
	}
}

func etagListMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}

func cleanXMLText(value string) string {
	return strings.Map(func(r rune) rune {
		if r == 0x9 || r == 0xA || r == 0xD || r >= 0x20 && r <= 0xD7FF || r >= 0xE000 && r <= 0xFFFD || r >= 0x10000 && r <= 0x10FFFF {
			return r
		}
		return -1
	}, value)
}

func truncateRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

func parseHTTPDate(value string) time.Time {
	parsed, err := time.Parse(http.TimeFormat, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
