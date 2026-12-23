// SPDX-License-Identifier: MIT
package engine

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/parser"
)

// YouPornEngine searches YouPorn
type YouPornEngine struct{ *BaseEngine }

// newYouPornEngine creates a new YouPorn engine
func newYouPornEngine(appConfig *config.AppConfig) *YouPornEngine {
	e := &YouPornEngine{NewBaseEngine("youporn", "YouPorn", "https://www.youporn.com", 2, appConfig)}
	// Set capabilities per IDEA.md
	e.SetCapabilities(Capabilities{
		HasPreview:    true,
		HasDownload:   true,
		HasDuration:   true,
		HasViews:      true,
		HasRating:     true,
		HasQuality:    true,
		HasUploadDate: false,
		PreviewSource: "data-mediabook",
		APIType:       "html",
	})
	return e
}

// Search performs a search on YouPorn
func (e *YouPornEngine) Search(ctx context.Context, query string, page int) ([]model.VideoResult, error) {
	// YouPorn search URL format
	searchURL := fmt.Sprintf("%s/search/?query=%s&page=%d", e.baseURL, url.QueryEscape(query), page)

	resp, err := e.MakeRequest(ctx, searchURL)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %w", err)
	}

	var results []model.VideoResult
	doc.Find(".video-box").Each(func(_ int, card *goquery.Selection) {
		if result, ok := parseYouPornCard(card, e); ok {
			results = append(results, result)
		}
	})

	return results, nil
}

func parseYouPornCard(card *goquery.Selection, engine *YouPornEngine) (model.VideoResult, bool) {
	link := card.Find("a.video-box-image, a.tm_video_link").First()
	videoURL := resolveSourceURL(engine.baseURL, parser.ExtractAttr(link, "href"))
	if videoURL == "" {
		return model.VideoResult{}, false
	}
	title := parser.CleanText(card.Find(".video-title-text").First().Text())
	if title == "" {
		title = parser.ExtractAttr(link, "title")
	}
	if title == "" {
		return model.VideoResult{}, false
	}
	img := card.Find("img.thumb-image").First()
	if img.Length() == 0 {
		img = card.Find("img").First()
	}
	views, viewsCount, rating := youPornMetrics(card)
	duration, durationSeconds := parser.ParseDuration(parser.CleanText(card.Find(".video-duration").First().Text()))
	downloadURL := parser.ExtractAttr(img, "data-video-url", "data-download", "data-mp4")
	if downloadURL == "" {
		downloadURL = parser.ExtractAttr(card, "data-video-url", "data-download")
	}
	if downloadURL == "" {
		downloadURL = videoURL
	}
	return model.VideoResult{
		ID: GenerateResultID(videoURL, engine.Name()), URL: videoURL, Title: title,
		Thumbnail:   resultThumbnail(card, img, engine.baseURL),
		PreviewURL:  resolveSourceURL(engine.baseURL, parser.ExtractAttr(img, "data-mediabook")),
		DownloadURL: resolveSourceURL(engine.baseURL, downloadURL), Duration: duration,
		DurationSeconds: durationSeconds, Views: views, ViewsCount: viewsCount, Rating: rating,
		Quality: parser.ExtractQuality(card), Performer: parser.ExtractAttr(card, "data-uploader-name"),
		Source: engine.Name(), SourceDisplay: engine.DisplayName(),
	}, true
}

func youPornMetrics(card *goquery.Selection) (string, int64, float64) {
	var viewsText, ratingText string
	card.Find(".info-views, .video-views").Each(func(_ int, info *goquery.Selection) {
		text := parser.CleanText(info.Text())
		lower := strings.ToLower(text)
		switch {
		case strings.HasPrefix(lower, "views:"):
			viewsText = strings.TrimSpace(text[len("views:"):])
		case strings.HasPrefix(lower, "rating:"):
			ratingText = strings.TrimSpace(text[len("rating:"):])
		case viewsText == "" && (strings.Contains(lower, "views") || info.Is(".video-views")):
			viewsText = text
		}
	})
	views, count := parser.ParseViews(viewsText)
	_, rating := parser.ParseRating(ratingText)
	return views, count, rating
}

// SupportsFeature returns whether the engine supports a feature
func (e *YouPornEngine) SupportsFeature(feature Feature) bool {
	return feature == FeaturePagination
}
