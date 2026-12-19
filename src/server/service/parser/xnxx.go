// SPDX-License-Identifier: MIT
package parser

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// XNXXParser handles XNXX HTML parsing
type XNXXParser struct {
	BaseURL string
}

// NewXNXXParser creates a new XNXX parser
func NewXNXXParser() *XNXXParser {
	return &XNXXParser{BaseURL: "https://www.xnxx.com"}
}

// ItemSelector returns the CSS selector for video items
func (p *XNXXParser) ItemSelector() string {
	return "div.thumb-block"
}

// Parse extracts video data from a selection
func (p *XNXXParser) Parse(s *goquery.Selection) *VideoItem {
	link, href := xnxxPrimaryLink(s)
	if href == "" {
		return nil
	}
	videoURL := MakeAbsoluteURL(href, p.BaseURL)
	if strings.Contains(videoURL, "xnxx.gold") || strings.Contains(videoURL, "/gold/") {
		return nil
	}
	title := xnxxTitle(link)
	if title == "" {
		return nil
	}
	item := &VideoItem{URL: videoURL, Title: title}
	populateXNXXMedia(item, s)
	if populateXNXXMetadata(item, s) {
		return nil
	}
	return item
}

func xnxxPrimaryLink(selection *goquery.Selection) (*goquery.Selection, string) {
	link := selection.Find("div.thumb-under p a[href]").First()
	href := ExtractAttr(link, "href")
	if href == "" {
		link = selection.Find("a[href]").First()
		href = ExtractAttr(link, "href")
	}
	return link, href
}

func xnxxTitle(link *goquery.Selection) string {
	title := ExtractAttr(link, "title")
	if title == "" {
		return CleanText(link.Text())
	}
	return title
}

func populateXNXXMedia(item *VideoItem, selection *goquery.Selection) {
	img := selection.Find("div.thumb-inside img").First()
	item.Thumbnail = secureXNXXURL(ExtractAttr(img, "data-src", "data-webp", "src"))
	item.DownloadURL = ExtractAttr(img, "data-video-url", "data-download", "data-src-video")
	if item.DownloadURL == "" {
		item.DownloadURL = ExtractAttr(selection, "data-video-url", "data-download")
	}
	item.DownloadURL = secureXNXXURL(item.DownloadURL)
}

func secureXNXXURL(value string) string {
	if value != "" && !strings.HasPrefix(value, "http") {
		return "https:" + value
	}
	return value
}

func populateXNXXMetadata(item *VideoItem, selection *goquery.Selection) bool {
	metaElem := selection.Find("p.metadata")
	if metaElem.Length() > 0 {
		metaText := metaElem.Contents().FilterFunction(func(_ int, node *goquery.Selection) bool {
			return goquery.NodeName(node) == "#text"
		}).Text()
		item.Duration, item.DurationSeconds = ParseDuration(metaText)
	}
	if hdElem := selection.Find("span.video-hd"); hdElem.Length() > 0 {
		item.Quality = CleanText(hdElem.Text())
	}
	if viewSpan := selection.Find("p.metadata span.right"); viewSpan.Length() > 0 {
		item.Views, item.ViewsCount = ParseViews(CleanText(viewSpan.Contents().First().Text()))
	}
	item.IsPremium = IsPremiumContent(selection, item.URL)
	if item.IsPremium {
		return true
	}
	item.Tags = ExtractTags(selection, ".video-metadata a", ".tags a", "a[href*='/tags/']", "a[href*='/c/']")
	item.Uploader = ExtractUploader(selection, ".uploader a", "a[href*='/model/']", "a[href*='/pornstar/']", "a[href*='/channel/']")
	return false
}
