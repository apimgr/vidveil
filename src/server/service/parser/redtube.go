// SPDX-License-Identifier: MIT
package parser

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// RedTubeParser handles RedTube HTML parsing
type RedTubeParser struct {
	BaseURL string
}

// NewRedTubeParser creates a new RedTube parser
func NewRedTubeParser() *RedTubeParser {
	return &RedTubeParser{BaseURL: "https://www.redtube.com"}
}

// ItemSelector returns the CSS selector for video items
func (p *RedTubeParser) ItemSelector() string {
	return "li.videoblock_list, li.thumbnail-card, li.videoblock-default, li.video-box, ul.videos_grid > li[id]"
}

// Parse extracts video data from a selection
func (p *RedTubeParser) Parse(s *goquery.Selection) *VideoItem {
	item := &VideoItem{}

	// RedTube has used both linked title text and non-link .tm_video_title nodes.
	titleElem := s.Find(".video-title-text, .tm_video_title").First()
	item.Title = ExtractAttr(titleElem, "title")
	if item.Title == "" {
		item.Title = CleanText(titleElem.Text())
	}
	// No title = skip this item
	if item.Title == "" {
		return nil
	}

	// URL from title link or thumbnail link
	href := ExtractAttr(titleElem, "href")
	if href == "" {
		link := s.Find("a.video_link, a.tm_video_link, a").First()
		href = ExtractAttr(link, "href")
	}
	if href == "" {
		return nil
	}
	item.URL = MakeAbsoluteURL(href, p.BaseURL)

	// RedTube now lazy-loads many search thumbnails from <source srcset>.
	source := s.Find(".video_thumb_image source, picture source").First()
	img := s.Find("img.js_thumbImageTag, img.thumb, img").First()
	item.Thumbnail = firstSrcsetURL(ExtractAttr(source, "data-srcset", "srcset"))
	if item.Thumbnail == "" {
		item.Thumbnail = ExtractAttr(source, "data-src", "src")
	}
	if item.Thumbnail == "" {
		item.Thumbnail = ExtractAttr(img, "data-src", "data-original", "data-thumb", "src")
	}
	if item.Thumbnail == "" {
		item.Thumbnail = firstSrcsetURL(ExtractAttr(img, "data-srcset", "srcset"))
	}
	if item.Thumbnail == "" {
		item.Thumbnail = ExtractAttr(s.Find("video").First(), "poster")
	}
	if item.Thumbnail != "" && !strings.HasPrefix(item.Thumbnail, "data:") {
		item.Thumbnail = MakeAbsoluteURL(item.Thumbnail, p.BaseURL)
	}

	// RedTube markup has used both image and anchor attributes for previews.
	previewNodes := []*goquery.Selection{
		img,
		source,
		s.Find("video").First(),
		s.Find("video source").First(),
		s.Find(".video_thumb_image").First(),
		s.Find("a.video_link, a.tm_video_link").First(),
		titleElem,
		s,
	}
	for _, node := range previewNodes {
		item.PreviewURL = ExtractAttr(node, "data-mediabook", "data-preview", "data-trailer", "data-video-preview", "data-preview-src", "data-preview-video", "data-trailer-url")
		if item.PreviewURL != "" {
			break
		}
	}
	if item.PreviewURL != "" {
		item.PreviewURL = MakeAbsoluteURL(item.PreviewURL, p.BaseURL)
	}

	// Try to extract download URL from data attributes (if available in search results)
	item.DownloadURL = ExtractAttr(img, "data-video-url", "data-download", "data-mp4")
	if item.DownloadURL == "" {
		item.DownloadURL = ExtractAttr(s, "data-video-url", "data-download")
	}
	if item.DownloadURL != "" {
		item.DownloadURL = MakeAbsoluteURL(item.DownloadURL, p.BaseURL)
	}

	// Duration in .video-properties or .tm_video_duration
	durElem := s.Find(".video-properties, .tm_video_duration, .duration span")
	item.Duration, item.DurationSeconds = ParseDuration(CleanText(durElem.Text()))

	// Views in .info-views
	viewsElem := s.Find(".info-views")
	item.Views, item.ViewsCount = ParseViews(CleanText(viewsElem.First().Text()))

	// Get quality
	item.Quality = ExtractQuality(s)

	// Check for premium
	item.IsPremium = IsPremiumContent(s, item.URL)

	// Extract tags (if available in search results)
	item.Tags = ExtractTags(s, ".tags a", ".video-tag", "a[href*='/categories/']", "a[href*='/tags/']")

	// Extract uploader/performer
	item.Uploader = ExtractUploader(s, ".uploader a", ".video-uploader a", "a[href*='/pornstar/']", "a[href*='/channels/']")

	return item
}

func firstSrcsetURL(srcset string) string {
	if srcset == "" {
		return ""
	}
	candidate := strings.TrimSpace(strings.SplitN(srcset, ",", 2)[0])
	fields := strings.Fields(candidate)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
