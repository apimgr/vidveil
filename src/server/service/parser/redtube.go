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
	titleElem, title := redTubeTitle(s)
	if title == "" {
		return nil
	}
	videoURL := redTubeVideoURL(s, titleElem, p.BaseURL)
	if videoURL == "" {
		return nil
	}
	item := &VideoItem{Title: title, URL: videoURL}
	img, source, thumbnail := redTubeThumbnail(s, p.BaseURL)
	item.Thumbnail = thumbnail
	item.PreviewURL = redTubePreviewURL(s, titleElem, img, source, p.BaseURL)
	item.DownloadURL = redTubeDownloadURL(s, img, p.BaseURL)
	populateRedTubeMetadata(item, s)
	return item
}

func redTubeTitle(selection *goquery.Selection) (*goquery.Selection, string) {
	titleElement := selection.Find(".video-title-text, .tm_video_title").First()
	title := ExtractAttr(titleElement, "title")
	if title == "" {
		title = CleanText(titleElement.Text())
	}
	return titleElement, title
}

func redTubeVideoURL(selection, titleElement *goquery.Selection, baseURL string) string {
	href := ExtractAttr(titleElement, "href")
	if href == "" {
		link := selection.Find("a.video_link, a.tm_video_link, a").First()
		href = ExtractAttr(link, "href")
	}
	if href == "" {
		return ""
	}
	return MakeAbsoluteURL(href, baseURL)
}

func redTubeThumbnail(selection *goquery.Selection, baseURL string) (*goquery.Selection, *goquery.Selection, string) {
	source := selection.Find(".video_thumb_image source, picture source").First()
	image := selection.Find("img.js_thumbImageTag, img.thumb, img").First()
	thumbnail := firstSrcsetURL(ExtractAttr(source, "data-srcset", "srcset"))
	if thumbnail == "" {
		thumbnail = ExtractAttr(source, "data-src", "src")
	}
	if thumbnail == "" {
		thumbnail = ExtractAttr(image, "data-src", "data-original", "data-thumb", "src")
	}
	if thumbnail == "" {
		thumbnail = firstSrcsetURL(ExtractAttr(image, "data-srcset", "srcset"))
	}
	if thumbnail == "" {
		thumbnail = ExtractAttr(selection.Find("video").First(), "poster")
	}
	if thumbnail != "" && !strings.HasPrefix(thumbnail, "data:") {
		thumbnail = MakeAbsoluteURL(thumbnail, baseURL)
	}
	return image, source, thumbnail
}

func redTubePreviewURL(selection, titleElement, image, source *goquery.Selection, baseURL string) string {
	previewNodes := []*goquery.Selection{
		image, source, selection.Find("video").First(), selection.Find("video source").First(),
		selection.Find(".video_thumb_image").First(), selection.Find("a.video_link, a.tm_video_link").First(),
		titleElement, selection,
	}
	for _, node := range previewNodes {
		previewURL := ExtractAttr(node, "data-mediabook", "data-preview", "data-trailer", "data-video-preview", "data-preview-src", "data-preview-video", "data-trailer-url")
		if previewURL != "" {
			return MakeAbsoluteURL(previewURL, baseURL)
		}
	}
	return ""
}

func redTubeDownloadURL(selection, image *goquery.Selection, baseURL string) string {
	downloadURL := ExtractAttr(image, "data-video-url", "data-download", "data-mp4")
	if downloadURL == "" {
		downloadURL = ExtractAttr(selection, "data-video-url", "data-download")
	}
	if downloadURL == "" {
		return ""
	}
	return MakeAbsoluteURL(downloadURL, baseURL)
}

func populateRedTubeMetadata(item *VideoItem, selection *goquery.Selection) {
	durationElement := selection.Find(".video-properties, .tm_video_duration, .duration span")
	item.Duration, item.DurationSeconds = ParseDuration(CleanText(durationElement.Text()))
	viewsElement := selection.Find(".info-views")
	item.Views, item.ViewsCount = ParseViews(CleanText(viewsElement.First().Text()))
	item.Quality = ExtractQuality(selection)
	item.IsPremium = IsPremiumContent(selection, item.URL)
	item.Tags = ExtractTags(selection, ".tags a", ".video-tag", "a[href*='/categories/']", "a[href*='/tags/']")
	item.Uploader = ExtractUploader(selection, ".uploader a", ".video-uploader a", "a[href*='/pornstar/']", "a[href*='/channels/']")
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
