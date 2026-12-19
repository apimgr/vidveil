// SPDX-License-Identifier: MIT
package parser

import (
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// extractViewsFromText extracts view count from metadata text like "10 min Gabiconkey - 6.4M Views -"
func extractViewsFromText(text string) (string, int64) {
	// Look for pattern like "6.4M Views" or "500K Views" or "1,234 Views"
	re := regexp.MustCompile(`([\d.,]+)\s*([KkMmBb]?)\s*[Vv]iews`)
	matches := re.FindStringSubmatch(text)
	if len(matches) >= 2 {
		viewStr := matches[1]
		if len(matches) >= 3 && matches[2] != "" {
			viewStr += strings.ToUpper(matches[2])
		}
		return viewStr, ParseViewCount(viewStr)
	}
	return "", 0
}

// XVideosParser handles XVideos HTML parsing
type XVideosParser struct {
	BaseURL string
}

// NewXVideosParser creates a new XVideos parser
func NewXVideosParser() *XVideosParser {
	return &XVideosParser{BaseURL: "https://www.xvideos.com"}
}

// ItemSelector returns the CSS selector for video items
func (p *XVideosParser) ItemSelector() string {
	return "div.thumb-block, div.mozaique div.thumb"
}

// Parse extracts video data from a selection
func (p *XVideosParser) Parse(s *goquery.Selection) *VideoItem {
	link := s.Find("a").First()
	href := ExtractAttr(link, "href")
	if href == "" {
		return nil
	}
	title := xVideosTitle(s, link)
	if title == "" {
		return nil
	}
	item := &VideoItem{URL: MakeAbsoluteURL(href, p.BaseURL), Title: title}
	populateXVideosMedia(item, s)
	populateXVideosMetadata(item, s)
	return item
}

func xVideosTitle(selection, link *goquery.Selection) string {
	titleElement := selection.Find("p.title a, a[title]")
	title := ExtractAttr(titleElement, "title")
	if title == "" {
		title = CleanText(titleElement.Text())
	}
	if title == "" {
		return ExtractAttr(link, "title")
	}
	return title
}

func populateXVideosMedia(item *VideoItem, selection *goquery.Selection) {
	image := selection.Find("img").First()
	item.Thumbnail = xVideosThumbnail(image)
	item.PreviewURL = xVideosPreview(selection, image)
	item.DownloadURL = xVideosDownload(selection, image)
}

func xVideosThumbnail(image *goquery.Selection) string {
	thumbnail := ExtractAttr(image, "data-mzl", "data-src", "src")
	if strings.Contains(thumbnail, "lightbox-blank.gif") {
		return ""
	}
	if thumbnail != "" {
		return MakeAbsoluteURL(thumbnail, "https:")
	}
	return ""
}

func xVideosPreview(selection, image *goquery.Selection) string {
	preview := ExtractAttr(image, "data-preview", "data-pvv", "data-spvv")
	if preview == "" {
		preview = ExtractAttr(selection.Find(".thumb-inside img").First(), "data-preview", "data-pvv", "data-spvv")
	}
	if preview != "" {
		return MakeAbsoluteURL(preview, "https:")
	}
	return ""
}

func xVideosDownload(selection, image *goquery.Selection) string {
	download := ExtractAttr(image, "data-video-url", "data-download", "data-src-video")
	if download == "" {
		download = ExtractAttr(selection, "data-video-url", "data-download")
	}
	if download != "" {
		return MakeAbsoluteURL(download, "https:")
	}
	return ""
}

func populateXVideosMetadata(item *VideoItem, selection *goquery.Selection) {
	durationElement := selection.Find(".duration").First()
	if durationElement.Length() == 0 {
		durationElement = selection.Find("span.duration").First()
	}
	item.Duration, item.DurationSeconds = ParseDuration(CleanText(durationElement.Text()))
	item.Views, item.ViewsCount = extractViewsFromText(CleanText(selection.Find(".metadata, .video-data").First().Text()))
	item.Quality = ExtractQuality(selection)
	item.IsPremium = IsPremiumContent(selection, item.URL)
	item.Tags = ExtractTags(selection, ".video-metadata a", ".tags a", "a[href*='/tags/']", "a[href*='/c/']")
	item.Uploader = ExtractUploader(selection, ".uploader-tag a", ".uploader a", "a[href*='/models/']", "a[href*='/pornstar/']", "a[href*='/channels/']")
}
