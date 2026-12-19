// SPDX-License-Identifier: MIT
package engine

import (
	"bytes"
	"context"
	"fmt"

	"github.com/PuerkitoBio/goquery"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/parser"
)

// TubeGaloreEngine searches TubeGalore
type TubeGaloreEngine struct{ *BaseEngine }

// newTubeGaloreEngine creates a new TubeGalore engine
func newTubeGaloreEngine(appConfig *config.AppConfig) *TubeGaloreEngine {
	e := &TubeGaloreEngine{NewBaseEngine("tubegalore", "TubeGalore", "https://www.tubegalore.com", 3, appConfig)}
	// TubeGalore uses ttcache.com CDN; preview URL is constructed from data-public-id
	e.SetCapabilities(Capabilities{
		HasPreview:    true,
		HasDuration:   true,
		HasRating:     true,
		PreviewSource: "ttcache-constructed",
		APIType:       "html",
	})
	return e
}

// Search performs a search on TubeGalore
func (e *TubeGaloreEngine) Search(ctx context.Context, query string, page int) ([]model.VideoResult, error) {
	searchURL := e.BuildSearchURL("/search/{query}?page={page}", query, page)
	return searchTTCache(ctx, e.BaseEngine, searchURL)
}

// SupportsFeature returns whether the engine supports a feature
func (e *TubeGaloreEngine) SupportsFeature(feature Feature) bool {
	return feature == FeaturePagination
}

// searchTTCache is shared scraper logic for sites running on the ttcache.com CDN platform
// (TubeGalore, PornHD). Cards expose data-public-id which maps to preview URLs.
func searchTTCache(ctx context.Context, e *BaseEngine, url string) ([]model.VideoResult, error) {
	resp, err := e.MakeRequest(ctx, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readEngineBody(resp)
	if err != nil {
		return nil, err
	}

	debugLogEngineResponse(e.Name(), url, len(body))

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	var results []model.VideoResult
	doc.Find("div[data-public-id]").Each(func(_ int, card *goquery.Selection) {
		if result, ok := parseTTCacheCard(card, e); ok {
			results = append(results, result)
		}
	})

	// "preview" equals len(results) because every result gets a
	// constructed preview; "thumb" matches for the same reason.
	debugLogEngineParseResult(e.Name(), results, map[string]int{
		"preview": len(results),
		"thumb":   len(results),
	})

	return results, nil
}

func parseTTCacheCard(card *goquery.Selection, engine *BaseEngine) (model.VideoResult, bool) {
	videoID, exists := card.Attr("data-public-id")
	if !exists || videoID == "" {
		return model.VideoResult{}, false
	}
	link := card.Find("a").First()
	href := resolveSourceURL(engine.baseURL, parser.ExtractAttr(link, "href"))
	if href == "" {
		return model.VideoResult{}, false
	}
	title := ttCacheTitle(card, link)
	if title == "" {
		return model.VideoResult{}, false
	}
	duration, durationSeconds := parser.ParseDuration(ttCacheDurationText(card))
	return model.VideoResult{
		ID: GenerateResultID(href, engine.Name()), URL: href, Title: title,
		Thumbnail:  resolveSourceURL(engine.baseURL, parser.ExtractAttr(card.Find("img").First(), "src", "data-src", "data-original")),
		PreviewURL: fmt.Sprintf("https://c1.ttcache.com/thumbnail/%s/288x162/preview.mp4", videoID),
		Duration:   duration, DurationSeconds: durationSeconds,
		Rating: ttCacheRating(card), Source: engine.Name(), SourceDisplay: engine.DisplayName(),
	}, true
}

func ttCacheTitle(card, link *goquery.Selection) string {
	title := parser.ExtractAttr(link, "title")
	if title == "" {
		title = parser.CleanText(card.Find(".item-title, .title, h3, h4").First().Text())
	}
	if title == "" {
		title = parser.ExtractAttr(card.Find("img").First(), "alt")
	}
	if title == "" {
		title = parser.CleanText(link.Text())
	}
	return title
}

func ttCacheDurationText(card *goquery.Selection) string {
	text := parser.CleanText(card.Find(".item-duration, .video-duration, .duration, .time, .length, .thumb-icon.video-duration").First().Text())
	if text == "" {
		text = parser.ExtractAttr(card, "data-duration", "data-seconds", "data-length")
	}
	return text
}

func ttCacheRating(card *goquery.Selection) float64 {
	_, rating := parser.ParseRating(parser.CleanText(card.Find(".rating-badge, .rating, .score").First().Text()))
	return rating
}
