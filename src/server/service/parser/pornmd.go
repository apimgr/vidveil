// SPDX-License-Identifier: MIT
package parser

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// PornMDParser handles PornMD HTML parsing
type PornMDParser struct {
	BaseURL string
}

// NewPornMDParser creates a new PornMD parser
func NewPornMDParser() *PornMDParser {
	return &PornMDParser{BaseURL: "https://www.pornmd.com"}
}

// ItemSelector returns the CSS selector for video items
func (p *PornMDParser) ItemSelector() string {
	return "div.card.sub"
}

// Parse extracts video data from a selection
func (p *PornMDParser) Parse(s *goquery.Selection) *VideoItem {
	link := pornMDLink(s)
	href := ExtractAttr(link, "href")
	if href == "" {
		return nil
	}
	title := pornMDTitle(s, link)
	if title == "" {
		return nil
	}
	item := &VideoItem{URL: MakeAbsoluteURL(href, p.BaseURL), Title: title}
	populatePornMDMedia(item, s, link)
	populatePornMDMetadata(item, s)
	return item
}

func pornMDLink(selection *goquery.Selection) *goquery.Selection {
	link := selection.Find("a.item-link, a.rate-link").First()
	if link.Length() == 0 {
		return selection.Find("a").First()
	}
	return link
}

func pornMDTitle(selection, link *goquery.Selection) string {
	title := ExtractAttr(link, "title")
	if title == "" {
		title = ExtractAttr(selection.Find("img").First(), "alt")
	}
	return title
}

func populatePornMDMedia(item *VideoItem, selection, link *goquery.Selection) {
	img := selection.Find("img.item-image").First()
	if img.Length() == 0 {
		img = selection.Find("img").First()
	}
	item.Thumbnail = ExtractAttr(img, "data-src", "src")
	if item.Thumbnail != "" {
		item.Thumbnail = MakeAbsoluteURL(item.Thumbnail, "https:")
	}

	// Try to extract download URL from data attributes (if available in search results)
	item.DownloadURL = ExtractAttr(img, "data-video-url", "data-download")
	if item.DownloadURL == "" {
		item.DownloadURL = ExtractAttr(link, "data-video-url", "data-download")
	}
	if item.DownloadURL != "" {
		item.DownloadURL = MakeAbsoluteURL(item.DownloadURL, "https:")
	}

}

func populatePornMDMetadata(item *VideoItem, selection *goquery.Selection) {
	durBadge := selection.Find(".item-meta-container .badge.float-right").First()
	if durBadge.Length() > 0 {
		fullText := CleanText(durBadge.Text())
		item.Duration, item.DurationSeconds = ParseDuration(fullText)
	}

	ratingSpan := selection.Find(".item-score").First()
	if ratingSpan.Length() > 0 {
		ratingText := CleanText(ratingSpan.Text())
		if strings.HasSuffix(ratingText, "%") {
			item.Rating = ratingText
		}
	}

	// Get source info from .item-source
	sourceElem := selection.Find(".item-source").First()
	sourceText := CleanText(sourceElem.Text())
	if sourceText != "" {
		item.Description = "Source: " + sourceText
	}

	// Check for premium
	item.IsPremium = IsPremiumContent(selection, item.URL)
	item.Tags = ExtractTags(selection, ".item-tags a", ".tags a", "a[href*='/tag/']", "a[href*='/category/']")
	item.Uploader = ExtractUploader(selection, ".item-source a", ".uploader a")
}
