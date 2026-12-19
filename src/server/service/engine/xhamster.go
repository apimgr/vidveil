// SPDX-License-Identifier: MIT
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
)

// extractJSON extracts a JSON object from bytes by counting braces
func extractJSON(data []byte) []byte {
	if len(data) == 0 || data[0] != '{' {
		return nil
	}

	depth := 0
	inString := false
	escaped := false

	for i, b := range data {
		if escaped {
			escaped = false
			continue
		}

		if b == '\\' && inString {
			escaped = true
			continue
		}

		if b == '"' {
			inString = !inString
			continue
		}

		if inString {
			continue
		}

		switch b {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return data[:i+1]
			}
		}
	}

	return nil
}

// XHamsterEngine searches xHamster
type XHamsterEngine struct{ *BaseEngine }

// xhamsterInitials represents the window.initials JSON structure
type xhamsterInitials struct {
	SearchResult struct {
		VideoThumbProps []xhamsterVideo `json:"videoThumbProps"`
	} `json:"searchResult"`
}

type xhamsterVideo struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Duration int    `json:"duration"`
	Views    int    `json:"views"`
	PageURL  string `json:"pageURL"`
	ThumbURL string `json:"thumbURL"`
	Created  int64  `json:"created"`
}

// newXHamsterEngine creates a new xHamster engine
func newXHamsterEngine(appConfig *config.AppConfig) *XHamsterEngine {
	e := &XHamsterEngine{NewBaseEngine("xhamster", "xHamster", "https://xhamster.com", 1, appConfig)}
	// Set capabilities per IDEA.md
	e.SetCapabilities(Capabilities{
		// JSON extraction doesn't include preview URLs
		HasPreview:    false,
		HasDownload:   false,
		HasDuration:   true,
		HasViews:      true,
		HasRating:     false,
		HasQuality:    false,
		HasUploadDate: true,
		PreviewSource: "",
		APIType:       "json_extraction",
	})
	return e
}

// Search performs a search on xHamster by extracting JSON from the page
func (e *XHamsterEngine) Search(ctx context.Context, query string, page int) ([]model.VideoResult, error) {
	resp, err := e.MakeRequest(ctx, xHamsterSearchURL(e.baseURL, query, page))
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readEngineBody(resp)
	if err != nil {
		return nil, fmt.Errorf("failed to read body: %w", err)
	}

	initials, err := parseXHamsterInitials(body)
	if err != nil {
		return nil, err
	}
	return xHamsterResults(e, initials.SearchResult.VideoThumbProps), nil
}

func xHamsterSearchURL(baseURL, query string, page int) string {
	path := fmt.Sprintf("%s/search/%s", baseURL, strings.ReplaceAll(query, " ", "+"))
	if page > 1 {
		path += fmt.Sprintf("/%d", page)
	}
	return path
}

func parseXHamsterInitials(body []byte) (xhamsterInitials, error) {
	marker := []byte("window.initials=")
	index := strings.Index(string(body), string(marker))
	if index < 0 {
		return xhamsterInitials{}, fmt.Errorf("failed to find initials marker")
	}
	data := extractJSON(body[index+len(marker):])
	if data == nil {
		return xhamsterInitials{}, fmt.Errorf("failed to extract JSON")
	}
	var initials xhamsterInitials
	if err := json.Unmarshal(data, &initials); err != nil {
		return xhamsterInitials{}, fmt.Errorf("failed to parse initials: %w", err)
	}
	return initials, nil
}

func xHamsterResults(engine *XHamsterEngine, videos []xhamsterVideo) []model.VideoResult {
	var results []model.VideoResult
	for _, video := range videos {
		if video.Title == "" || video.PageURL == "" {
			continue
		}
		result := model.VideoResult{
			ID: GenerateResultID(video.PageURL, engine.Name()), URL: video.PageURL,
			Title: video.Title, Thumbnail: video.ThumbURL,
			Duration: formatDuration(video.Duration), DurationSeconds: video.Duration,
			Views: formatViewCount(video.Views), ViewsCount: int64(video.Views),
			Source: engine.Name(), SourceDisplay: engine.DisplayName(),
		}
		if video.Created > 0 {
			result.Published = time.Unix(video.Created, 0).UTC()
		}
		results = append(results, result)
	}
	return results
}

// SupportsFeature returns whether the engine supports a feature
func (e *XHamsterEngine) SupportsFeature(feature Feature) bool {
	return feature == FeaturePagination
}

// formatDuration formats seconds into MM:SS or HH:MM:SS
func formatDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	hours := seconds / 3600
	minutes := (seconds % 3600) / 60
	secs := seconds % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, minutes, secs)
	}
	return fmt.Sprintf("%d:%02d", minutes, secs)
}
