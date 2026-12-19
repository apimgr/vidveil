// SPDX-License-Identifier: MIT
package parser

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// MotherlessParser handles Motherless HTML parsing
type MotherlessParser struct {
	BaseURL string
}

// NewMotherlessParser creates a new Motherless parser
func NewMotherlessParser() *MotherlessParser {
	return &MotherlessParser{BaseURL: "https://motherless.com"}
}

// ItemSelector returns the CSS selector for video items
// Motherless uses div.thumb-container for video cards
func (p *MotherlessParser) ItemSelector() string {
	return "div.thumb-container, div.thumb"
}

// Parse extracts video data from a selection
// Motherless structure: <a href="/CODE"><img src="thumb" alt="title"/></a>
// Note: Motherless does NOT provide video preview URLs in search results
func (p *MotherlessParser) Parse(s *goquery.Selection) *VideoItem {
	link, videoURL := motherlessLink(s, p.BaseURL)
	if videoURL == "" {
		return nil
	}
	img := s.Find("img").First()
	title := motherlessTitle(img, link)
	if title == "" {
		return nil
	}
	item := &VideoItem{
		URL:       videoURL,
		Thumbnail: motherlessThumbnail(img, p.BaseURL),
		Title:     title,
	}
	item.Duration, item.DurationSeconds = motherlessDuration(s)
	item.Views, item.ViewsCount = motherlessViews(s)
	item.Uploader = motherlessUploader(s)
	item.IsPremium = IsPremiumContent(s, item.URL)
	return item
}

func motherlessLink(selection *goquery.Selection, baseURL string) (*goquery.Selection, string) {
	link := selection.Find("a").First()
	href := ExtractAttr(link, "href")
	if href == "" {
		return link, ""
	}
	return link, MakeAbsoluteURL(href, baseURL)
}

func motherlessThumbnail(image *goquery.Selection, baseURL string) string {
	thumbnail := ExtractAttr(image, "src")
	if strings.Contains(thumbnail, "plc.gif") || thumbnail == "" {
		thumbnail = ExtractAttr(image, "data-src", "data-original")
	}
	if thumbnail != "" {
		thumbnail = MakeAbsoluteURL(thumbnail, "https:")
	}
	return thumbnail
}

func motherlessTitle(image, link *goquery.Selection) string {
	title := ExtractAttr(image, "alt")
	if title == "" {
		title = ExtractAttr(link, "title")
	}
	return title
}

func motherlessDuration(selection *goquery.Selection) (string, int) {
	durationElement := selection.Find(".duration, .dur, .time, .video-time")
	if durationElement.Length() > 0 {
		duration, seconds := ParseDuration(CleanText(durationElement.First().Text()))
		if seconds > 0 {
			return duration, seconds
		}
	}
	var duration string
	var seconds int
	selection.Find("span, small, div").Each(func(_ int, element *goquery.Selection) {
		text := CleanText(element.Text())
		if seconds == 0 && len(text) >= 4 && len(text) <= 8 && strings.Contains(text, ":") {
			duration, seconds = ParseDuration(text)
		}
	})
	return duration, seconds
}

func motherlessViews(selection *goquery.Selection) (string, int64) {
	viewsElement := selection.Find(".views, .view-count, .stats")
	if viewsElement.Length() > 0 {
		views, count := ParseViews(CleanText(viewsElement.First().Text()))
		if count > 0 {
			return views, count
		}
	}
	var views string
	var count int64
	selection.Find("span, small, div").Each(func(_ int, element *goquery.Selection) {
		text := CleanText(element.Text())
		lowerText := strings.ToLower(text)
		if count == 0 && (strings.Contains(lowerText, "view") || (len(text) <= 10 && (strings.Contains(text, "K") || strings.Contains(text, "M")))) {
			views, count = ParseViews(text)
		}
	})
	return views, count
}

func motherlessUploader(selection *goquery.Selection) string {
	uploaderLink := selection.Find("a[href*='/m/'], a[href*='/u/']")
	if uploaderLink.Length() == 0 {
		return ""
	}
	return CleanText(uploaderLink.First().Text())
}
