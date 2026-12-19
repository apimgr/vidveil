// SPDX-License-Identifier: MIT
package engine

import (
	"bytes"
	"context"

	"github.com/PuerkitoBio/goquery"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/parser"
)

// TNAFlixEngine searches TNAFlix
type TNAFlixEngine struct{ *BaseEngine }

// newTNAFlixEngine creates a new TNAFlix engine
func newTNAFlixEngine(appConfig *config.AppConfig) *TNAFlixEngine {
	e := &TNAFlixEngine{NewBaseEngine("tnaflix", "TNAFlix", "https://www.tnaflix.com", 3, appConfig)}
	// TNAFlix has preview URLs in data attributes
	e.SetCapabilities(Capabilities{
		HasPreview:    true,
		HasDownload:   false,
		HasDuration:   true,
		HasViews:      true,
		HasRating:     false,
		HasQuality:    false,
		PreviewSource: "data-trailer",
		APIType:       "html",
	})
	return e
}

// Search performs a search on TNAFlix with preview URL extraction
func (e *TNAFlixEngine) Search(ctx context.Context, query string, page int) ([]model.VideoResult, error) {
	searchURL := e.BuildSearchURL("/search.php?what={query}&page={page}", query, page)

	resp, err := e.MakeRequest(ctx, searchURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readEngineBody(resp)
	if err != nil {
		return nil, err
	}

	debugLogEngineResponse(e.Name(), searchURL, len(body))

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	var results []model.VideoResult
	doc.Find("div.col-xs-6.col-md-4").Each(func(_ int, card *goquery.Selection) {
		if result, ok := parseTNAFlixCard(card, e); ok {
			results = append(results, result)
		}
	})

	debugLogEngineParseResult(e.Name(), results, nil)
	return results, nil
}

func parseTNAFlixCard(card *goquery.Selection, engine *TNAFlixEngine) (model.VideoResult, bool) {
	link := card.Find("a").First()
	href := resolveSourceURL(engine.baseURL, parser.ExtractAttr(link, "href"))
	title := parser.ExtractAttr(link, "title")
	if title == "" {
		title = parser.CleanText(card.Find(".title, .video-title, h4").First().Text())
	}
	if href == "" || title == "" {
		return model.VideoResult{}, false
	}
	img := card.Find("img").First()
	duration, durationSeconds := parser.ParseDuration(parser.CleanText(card.Find(".thumb-icon.video-duration, .video-duration, .duration, .time, .length").First().Text()))
	views, count := tnaFlixViews(card)
	return model.VideoResult{
		ID: GenerateResultID(href, engine.Name()), URL: href, Title: title,
		Thumbnail:  resolveSourceURL(engine.baseURL, parser.ExtractAttr(img, "data-src", "data-original", "src")),
		PreviewURL: tnaFlixPreview(card, link, img, engine.baseURL),
		Duration:   duration, DurationSeconds: durationSeconds, Views: views, ViewsCount: count,
		Performer: tnaFlixPerformer(card), Source: engine.Name(), SourceDisplay: engine.DisplayName(),
	}, true
}

func tnaFlixPreview(card, link, image *goquery.Selection, baseURL string) string {
	attrs := []string{"data-trailer", "data-preview", "data-video-preview", "data-rollover"}
	for _, item := range []*goquery.Selection{link, card, image} {
		if preview := parser.ExtractAttr(item, attrs...); preview != "" {
			return resolveSourceURL(baseURL, preview)
		}
	}
	return ""
}

func tnaFlixViews(card *goquery.Selection) (string, int64) {
	views, count := parser.ParseViews(parser.CleanText(card.Find(".views, .cnt, .info-views").First().Text()))
	if count != 0 {
		return views, count
	}
	eye := card.Find(".icon-eye").First()
	if eye.Length() == 0 {
		return views, count
	}
	return parser.ParseViews(parser.CleanText(eye.Parent().Text()))
}

func tnaFlixPerformer(card *goquery.Selection) string {
	var performer string
	card.Find("a[href^='/p/']").EachWithBreak(func(_ int, link *goquery.Selection) bool {
		performer = parser.CleanText(link.Text())
		return performer == ""
	})
	return performer
}

// SupportsFeature returns whether the engine supports a feature
func (e *TNAFlixEngine) SupportsFeature(feature Feature) bool {
	return feature == FeaturePagination
}
