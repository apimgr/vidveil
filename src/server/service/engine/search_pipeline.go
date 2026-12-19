// SPDX-License-Identifier: MIT
package engine

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/server/model"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
)

type collectedSearchResults struct {
	results       []model.VideoResult
	enginesUsed   []string
	enginesFailed []string
	engineStats   map[string]model.EngineStatInfo
}

type searchResultCollector struct {
	manager     *EngineManager
	ctx         context.Context
	query       string
	filterOpts  ResultFilterOptions
	minDuration int
	queryIntent QueryIntent
	seenURLs    map[string]bool
	seenTitles  []string
	collected   collectedSearchResults
}

func (m *EngineManager) acquireSearchSlot(ctx context.Context) bool {
	select {
	case m.searchSem <- struct{}{}:
		return true
	case <-time.After(searchQueueTimeout):
		return false
	case <-ctx.Done():
		return false
	}
}

func (m *EngineManager) selectedEngines(engineNames []string) []SearchEngine {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.getEnginesToUse(engineNames)
}

func (m *EngineManager) launchSearchRequests(ctx context.Context, query string, page int, engines []SearchEngine) (<-chan engineResult, context.CancelFunc) {
	fanCtx, cancel := context.WithCancel(ctx)
	results := make(chan engineResult, len(engines))
	var workers sync.WaitGroup
	for _, searchEngine := range engines {
		workers.Add(1)
		go m.searchEngine(fanCtx, query, page, searchEngine, results, &workers)
	}
	go func() {
		workers.Wait()
		close(results)
	}()
	return results, cancel
}

func (m *EngineManager) searchEngine(ctx context.Context, query string, page int, searchEngine SearchEngine, output chan<- engineResult, workers *sync.WaitGroup) {
	defer workers.Done()
	name := searchEngine.Name()
	started := time.Now()
	svcmetrics.EngineRequestsTotal.WithLabelValues(name).Inc()
	defer m.recordSearchEnginePanic(name, started, output)
	engineContext, cancel := context.WithTimeout(ctx, m.engineTimeout(name))
	defer cancel()
	results, err := searchEngine.Search(engineContext, query, page)
	svcmetrics.EngineResponseTime.WithLabelValues(name).Observe(time.Since(started).Seconds())
	if err != nil {
		svcmetrics.EngineErrorsTotal.WithLabelValues(name).Inc()
	}
	output <- engineResult{engine: name, results: results, err: err, responseTimeMS: time.Since(started).Milliseconds()}
}

func (m *EngineManager) recordSearchEnginePanic(name string, started time.Time, output chan<- engineResult) {
	if recovered := recover(); recovered != nil {
		svcmetrics.EngineErrorsTotal.WithLabelValues(name).Inc()
		svcmetrics.EngineResponseTime.WithLabelValues(name).Observe(time.Since(started).Seconds())
		log.Printf("[engine] panic in %s.Search: %v", name, recovered)
		output <- engineResult{engine: name, err: fmt.Errorf("engine panic: %v", recovered)}
	}
}

func newSearchResultCollector(manager *EngineManager, ctx context.Context, query string, filterOpts ResultFilterOptions) *searchResultCollector {
	minDuration := 0
	if manager.appConfig != nil {
		minDuration = manager.appConfig.Search.MinDurationSeconds
	}
	if filterOpts.UserMinDuration > minDuration {
		minDuration = filterOpts.UserMinDuration
	}
	return &searchResultCollector{
		manager: manager, ctx: ctx, query: query, filterOpts: filterOpts,
		minDuration: minDuration, queryIntent: DetectQueryIntent(query),
		seenURLs: make(map[string]bool), seenTitles: make([]string, 0, 64),
		collected: collectedSearchResults{engineStats: make(map[string]model.EngineStatInfo)},
	}
}

func (m *EngineManager) collectSearchResults(ctx context.Context, query string, filterOpts ResultFilterOptions, engines []SearchEngine, incoming <-chan engineResult) collectedSearchResults {
	collector := newSearchResultCollector(m, ctx, query, filterOpts)
	reported := make(map[string]bool, len(engines))
	deadline := time.NewTimer(m.batchDeadline(engines))
	defer deadline.Stop()

collect:
	for {
		select {
		case result, ok := <-incoming:
			if !ok {
				break collect
			}
			reported[result.engine] = true
			collector.addEngineResult(result)
		case <-deadline.C:
			break collect
		case <-ctx.Done():
			break collect
		}
	}
	collector.markUnreportedEngines(engines, reported)
	return collector.collected
}

func (collector *searchResultCollector) addEngineResult(result engineResult) {
	if result.err != nil {
		collector.addEngineFailure(result)
		return
	}
	collector.collected.enginesUsed = append(collector.collected.enginesUsed, result.engine)
	engine, _ := collector.manager.GetEngine(result.engine)
	resultCount := collector.collectEngineVideos(result, engine)
	collector.collected.engineStats[result.engine] = model.EngineStatInfo{
		ResponseTimeMS: result.responseTimeMS,
		ResultCount:    resultCount,
	}
}

func (collector *searchResultCollector) addEngineFailure(result engineResult) {
	collector.collected.enginesFailed = append(collector.collected.enginesFailed, result.engine)
	collector.collected.engineStats[result.engine] = model.EngineStatInfo{
		ResponseTimeMS: result.responseTimeMS,
		Error:          result.err.Error(),
	}
}

func (collector *searchResultCollector) markUnreportedEngines(engines []SearchEngine, reported map[string]bool) {
	for _, searchEngine := range engines {
		if reported[searchEngine.Name()] {
			continue
		}
		collector.collected.enginesFailed = append(collector.collected.enginesFailed, searchEngine.Name())
		collector.collected.engineStats[searchEngine.Name()] = model.EngineStatInfo{Error: "timeout"}
	}
}

func (collector *searchResultCollector) collectEngineVideos(result engineResult, searchEngine SearchEngine) int {
	count := 0
	for _, video := range result.results {
		normalizeResultSource(&video, result.engine, searchEngine)
		if !collector.isSearchResultEligible(&video) || collector.isDuplicateSearchResult(video) {
			continue
		}
		collector.collected.results = append(collector.collected.results, video)
		count++
	}
	return count
}

func (collector *searchResultCollector) isSearchResultEligible(video *model.VideoResult) bool {
	if !model.IsValidVideoMetadata(video.Title, video.Description) || isContentIDRestricted(collector.ctx, video.ID) {
		return false
	}
	if !isValidVideoURL(video.URL) || !isValidThumbnail(video.Thumbnail) {
		return false
	}
	if !collector.passesContentFilters(video) || !resultMatchesAllTerms(*video, collector.query) {
		return false
	}
	return ResultMatchesIntent(*video, collector.queryIntent)
}

func (collector *searchResultCollector) passesContentFilters(video *model.VideoResult) bool {
	if collector.manager.appConfig != nil && collector.manager.appConfig.Search.AIFilter.Enabled && !ShowAIContentFromContext(collector.ctx) && isAIGeneratedContent(strings.ToLower(video.Title), video.Tags, collector.manager.appConfig.Search.AIFilter.Keywords) {
		return false
	}
	if collector.minDuration > 0 && video.DurationSeconds > 0 && video.DurationSeconds < collector.minDuration {
		return false
	}
	if collector.filterOpts.MaxDuration > 0 && video.DurationSeconds > 0 && video.DurationSeconds > collector.filterOpts.MaxDuration {
		return false
	}
	if collector.filterOpts.MinQuality > 0 && !meetsMinQuality(video.Quality, collector.filterOpts.MinQuality) {
		return false
	}
	video.PreviewURL = sanitizePreviewURL(video.PreviewURL)
	return true
}

func (collector *searchResultCollector) isDuplicateSearchResult(video model.VideoResult) bool {
	url := normalizeURL(video.URL)
	title := normalizeTitle(video.Title)
	if collector.seenURLs[url] || titleMatchesSeenResult(title, collector.seenTitles) {
		return true
	}
	collector.seenURLs[url] = true
	if title != "" {
		collector.seenTitles = append(collector.seenTitles, title)
	}
	return false
}

func resolveSearchPageSize(requested int, manager *EngineManager) int {
	if requested > 0 {
		return requested
	}
	if manager.appConfig != nil && manager.appConfig.Search.ResultsPerPage > 0 {
		return manager.appConfig.Search.ResultsPerPage
	}
	return 50
}

func orderSearchResults(results []model.VideoResult, query string, manager *EngineManager, exactPhrases, exclusions, requiredTerms []string, filterOpts ResultFilterOptions, previewFirst bool) []model.VideoResult {
	minScore := 10.0
	if manager.appConfig != nil {
		minScore = manager.appConfig.Search.MinRelevanceScore
	}
	results = sortAndFilterByRelevanceWithOperators(results, query, minScore, exactPhrases, exclusions, requiredTerms, nil)
	results = sortResultsByFilterOption(results, filterOpts.SortBy)
	if previewFirst {
		results = sortResultsPreviewFirst(results)
	}
	return results
}

func paginateSearchResults(results []model.VideoResult, pageSize int, sessionID string, sessions *SessionDedupStore) ([]model.VideoResult, int, int) {
	total := len(results)
	pages := (total + pageSize - 1) / pageSize
	pageResults := make([]model.VideoResult, 0, pageSize)
	for _, result := range results {
		url := normalizeURL(result.URL)
		title := normalizeTitle(result.Title)
		if sessions.CheckAndMark(sessionID, url, title) {
			continue
		}
		pageResults = append(pageResults, result)
		if len(pageResults) >= pageSize {
			break
		}
	}
	return pageResults, total, pages
}

func buildSearchResponse(query string, page, pageSize, total, pages int, results []model.VideoResult, collection collectedSearchResults, started time.Time) *model.SearchResponse {
	return &model.SearchResponse{
		Ok: true,
		Data: model.SearchData{
			Query: query, Results: results,
			EnginesUsed: collection.enginesUsed, EnginesFailed: collection.enginesFailed,
			SearchTimeMS: time.Since(started).Milliseconds(), EngineStats: collection.engineStats,
		},
		Pagination: model.PaginationData{Page: page, Limit: pageSize, Total: total, Pages: pages},
	}
}
