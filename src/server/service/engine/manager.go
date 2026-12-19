// SPDX-License-Identifier: MIT
package engine

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
)

// EngineManager manages all search engines
// Per PART 31: Supports Tor outbound network for anonymized engine queries
type EngineManager struct {
	engines   map[string]SearchEngine
	appConfig *config.AppConfig
	// Per PART 31: Tor client provider for outbound
	torProvider TorClientProvider
	mu          sync.RWMutex
	// Cross-page dedup state for infinite-scroll search sessions (server-side
	// per AI.md PART 14 "State management -> Server (sessions)")
	sessionDedup *SessionDedupStore
	// relatedTermMu guards relatedTermCache, the per-instance result-validation
	// cache for related/suggested search terms. Per-instance (not package
	// global) so background validation goroutines only ever mutate the cache of
	// the manager that spawned them — matching the sessionDedup pattern above.
	relatedTermMu        sync.Mutex
	relatedTermCache     map[string]relatedTermStatus
	relatedTermInFlight  map[string]bool
	relatedValidationSem chan struct{}
	// searchSem bounds how many SearchWithOperators fan-outs may run at once
	// (sized from Search.ConcurrentRequests). See searchSem acquisition in
	// SearchWithOperators for why this exists.
	searchSem chan struct{}
}

// defaultSearchConcurrency is used when Search.ConcurrentRequests is unset
// or invalid (<=0) — matches the documented config default (PART 5/6).
const defaultSearchConcurrency = 10

// NewEngineManager creates a new engine manager
func NewEngineManager(appConfig *config.AppConfig) *EngineManager {
	capacity := defaultSearchConcurrency
	if appConfig != nil && appConfig.Search.ConcurrentRequests > 0 {
		capacity = appConfig.Search.ConcurrentRequests
	}
	return &EngineManager{
		engines:              make(map[string]SearchEngine),
		appConfig:            appConfig,
		sessionDedup:         NewSessionDedupStore(),
		relatedTermCache:     make(map[string]relatedTermStatus),
		relatedTermInFlight:  make(map[string]bool),
		relatedValidationSem: make(chan struct{}, 2),
		searchSem:            make(chan struct{}, capacity),
	}
}

// SetTorProvider sets the Tor client provider for all engines
// Per PART 31: When set and UseNetwork is enabled, engine queries are anonymized through Tor
func (m *EngineManager) SetTorProvider(provider TorClientProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.torProvider = provider

	// Update all existing engines with the Tor provider
	for _, engine := range m.engines {
		// Use the TorConfigurableEngine interface
		if torEngine, ok := engine.(TorConfigurableEngine); ok {
			torEngine.SetTorProvider(provider)
		}
	}
}

// InitializeEngines sets up all available engines
func (m *EngineManager) InitializeEngines() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.registerTierOneEngines()
	m.registerTierTwoEngines()
	m.registerTierThreeEngines()
	m.registerTierFourEngines()
	m.registerTierFiveEngines()
	m.registerTierSixEngines()
	m.applyConfig()
}

func (m *EngineManager) registerTierOneEngines() {
	m.engines["pornhub"] = NewPornHubEngine(m.appConfig)
	m.engines["xvideos"] = newXVideosEngine(m.appConfig)
	m.engines["xnxx"] = newXNXXEngine(m.appConfig)
	m.engines["redtube"] = newRedTubeEngine(m.appConfig)
	m.engines["xhamster"] = newXHamsterEngine(m.appConfig)
}

func (m *EngineManager) registerTierTwoEngines() {
	m.engines["eporner"] = newEpornerEngine(m.appConfig)
	m.engines["youporn"] = newYouPornEngine(m.appConfig)
	// pornmd removed - site returns HTTP 403 Cloudflare challenge (no bypass)
}

func (m *EngineManager) registerTierThreeEngines() {
	// 4tube removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	// fux removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	m.engines["youjizz"] = newYouJizzEngine(m.appConfig)
	m.engines["sunporno"] = newSunPornoEngine(m.appConfig)
	m.engines["nuvid"] = newNuvidEngine(m.appConfig)
	m.engines["tnaflix"] = newTNAFlixEngine(m.appConfig)
	m.engines["drtuber"] = newDrTuberEngine(m.appConfig)
	// empflix removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	m.engines["alphaporno"] = newAlphaPornoEngine(m.appConfig)
	m.engines["pornflip"] = newPornFlipEngine(m.appConfig)
	// gotporn removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	m.engines["xxxymovies"] = newXXXYMoviesEngine(m.appConfig)
	m.engines["lovehomeporn"] = newLoveHomePornEngine(m.appConfig)
}

func (m *EngineManager) registerTierFourEngines() {
	// pornerbros removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	m.engines["nubilesporn"] = newNubilesPornEngine(m.appConfig)
	m.engines["porntop"] = newPornTopEngine(m.appConfig)
	// pornotube removed - site returns HTTP 410 Gone (dead)
	// vporn removed - site inaccessible (geo-blocked/Cloudflare)
	// pornhd removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	m.engines["xbabe"] = newXBabeEngine(m.appConfig)
	m.engines["pornone"] = newPornOneEngine(m.appConfig)
	m.engines["pornhat"] = newPornHatEngine(m.appConfig)
	m.engines["porntrex"] = newPornTrexEngine(m.appConfig)
	m.engines["hqporner"] = newHqpornerEngine(m.appConfig)
	m.engines["flyflv"] = newFlyflvEngine(m.appConfig)
	m.engines["tube8"] = newTube8Engine(m.appConfig)
}

func (m *EngineManager) registerTierFiveEngines() {
	m.engines["anyporn"] = newAnyPornEngine(m.appConfig)
	// tubegalore removed - site returns HTTP 403 Cloudflare challenge (no bypass)
	// motherless removed - site uses aggressive TLS fingerprinting that blocks automated requests
}

func (m *EngineManager) registerTierSixEngines() {
	m.engines["3movs"] = newThreeMovsEngine(m.appConfig)
}

// applyConfig applies engine-specific configuration
func (m *EngineManager) applyConfig() {
	if m.appConfig == nil {
		return
	}
	// All engines are enabled by default
	// DefaultEngines config can limit which engines to use
	defaultEngines := m.appConfig.Search.DefaultEngines

	// If default_engines is specified, only enable those
	if len(defaultEngines) > 0 {
		enabledSet := make(map[string]bool)
		for _, name := range defaultEngines {
			enabledSet[name] = true
		}

		for name, engine := range m.engines {
			if configurable, ok := engine.(ConfigurableSearchEngine); ok {
				configurable.SetEnabled(enabledSet[name])
			}
		}
	}

}

// Search performs a search across enabled engines.
// sessionID, when non-empty, scopes cross-page result deduplication to a
// single client search session (see AI.md PART 14 "State management ->
// Server (sessions)") so that page=2, page=3, ... of the same infinite-scroll
// search never resurface a result already returned on an earlier page.
func (m *EngineManager) Search(ctx context.Context, query string, page int, engineNames []string, sessionID string) *model.SearchResponse {
	return m.SearchWithOperators(ctx, query, page, engineNames, nil, nil, nil, false, sessionID, 0, ResultFilterOptions{})
}

func (m *EngineManager) currentBangMapping() map[string]string {
	if m == nil {
		return BangMapping
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	available := make(map[string]bool, len(m.engines))
	for name, e := range m.engines {
		if e.IsAvailable() {
			available[name] = true
		}
	}

	mapping := make(map[string]string)
	for bang, name := range BangMapping {
		if available[name] {
			mapping[bang] = name
		}
	}
	return mapping
}

// ParseBangs resolves shortcuts only for engines that are currently available.
func (m *EngineManager) ParseBangs(query string) ParsedQuery {
	return parseBangs(query, m.currentBangMapping())
}

// ListBangs returns shortcuts only for engines that are currently available.
func (m *EngineManager) ListBangs() []BangInfo {
	return listBangs(m.currentBangMapping())
}

// AutocompleteBangs suggests shortcuts only for engines that are currently available.
func (m *EngineManager) AutocompleteBangs(prefix string) []AutocompleteSuggestion {
	return autocomplete(prefix, m.currentBangMapping())
}

// ResultFilterOptions carries the server-authoritative result-shaping filters
// driven by the visitor's search-results filter panel (duration/quality/sort
// controls in filters.tmpl). These are applied here, not in client JS, per
// AI.md PART 16 ("JavaScript enhances, it does not enable") — the filter
// panel is a GET form so the exact same filtering/sorting works with JS
// disabled. The zero value applies no additional filtering or sorting.
type ResultFilterOptions struct {
	// MinQuality is the minimum acceptable quality level (Quality360p..Quality4K
	// constants below); 0 means no minimum.
	MinQuality int
	// UserMinDuration is the visitor's minimum-duration preference in seconds
	// (Preferences page "prefs.min_duration"), merged with the config-level
	// minimum; 0 means none.
	UserMinDuration int
	// MaxDuration, in seconds, rejects results longer than this; 0 means no maximum.
	MaxDuration int
	// SortBy reorders the final result set: "duration-desc", "duration-asc",
	// "views", "quality", or "" for relevance (default) order.
	SortBy string
}

type restrictedContentIDsContextKey struct{}

const videoContentResourceType = "video"

// WithRestrictedContentIDs carries operator policy into every search path.
func WithRestrictedContentIDs(ctx context.Context, ids []string) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	blocked := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		blocked[id] = struct{}{}
	}
	return context.WithValue(ctx, restrictedContentIDsContextKey{}, blocked)
}

func isContentIDRestricted(ctx context.Context, id string) bool {
	blocked, _ := ctx.Value(restrictedContentIDsContextKey{}).(map[string]struct{})
	_, found := blocked[videoContentResourceType+":"+id]
	return found
}

// SearchWithOperators is identical to Search but additionally applies
// exact-phrase, exclusion, and required-term operators (parsed via
// engine.ParseBangs) to the non-streaming search paths (JSON/HTML/RSS/Atom/
// batch), matching the operator support already present in
// SearchStreamWithOperators. Without this, "-word", "+word", and
// "\"exact phrase\"" queries silently had no effect on every endpoint except
// SSE streaming. previewFirst additionally applies the IDEA.md "Preview
// First" sort (preview-capable results ranked to the top, relative order
// otherwise preserved) to the full, deduplicated result set before
// pagination — giving a definitive global order for JSON/HTML/RSS/Atom/batch
// clients, unlike the SSE path's necessarily per-engine-only ordering.
// resultsPerPage, when > 0, overrides the configured Search.ResultsPerPage
// default for this call — this is how the server honors a visitor's
// `results_per_page` preference cookie (IDEA.md "Search Settings": server
// is authoritative for pagination, not client-side JS). Pass 0 to use the
// configured default. All selected engines are collected until they complete
// or the bounded batch deadline expires so pagination totals and global sort
// reflect every available source response.
func (m *EngineManager) SearchWithOperators(ctx context.Context, query string, page int, engineNames []string, exactPhrases []string, exclusions []string, requiredTerms []string, previewFirst bool, sessionID string, resultsPerPage int, filterOpts ResultFilterOptions) *model.SearchResponse {
	started := time.Now()
	if !m.acquireSearchSlot(ctx) {
		return overloadedSearchResponse(started)
	}
	defer func() { <-m.searchSem }()

	engines := m.selectedEngines(engineNames)
	engineResults, cancel := m.launchSearchRequests(ctx, query, page, engines)
	defer cancel()
	collection := m.collectSearchResults(ctx, query, filterOpts, engines, engineResults)
	pageSize := resolveSearchPageSize(resultsPerPage, m)
	ordered := orderSearchResults(collection.results, query, m, exactPhrases, exclusions, requiredTerms, filterOpts, previewFirst)
	pageResults, total, pages := paginateSearchResults(ordered, pageSize, sessionID, m.sessionDedup)
	return buildSearchResponse(query, page, pageSize, total, pages, pageResults, collection, started)
}

// sortResultsPreviewFirst stably reorders results so preview-capable results
// (PreviewURL != "") come first, preserving relative order within each group
// (IDEA.md: "Preview First ... sort priority, not exclusive filter").
func sortResultsPreviewFirst(results []model.VideoResult) []model.VideoResult {
	sort.SliceStable(results, func(i, j int) bool {
		iHas := results[i].PreviewURL != ""
		jHas := results[j].PreviewURL != ""
		return iHas && !jHas
	})
	return results
}

// sortResultsByFilterOption reorders results per the filter panel's "sort"
// field (filters.tmpl option values: "duration-desc", "duration-asc",
// "views", "quality", or "" for relevance/default order, left untouched).
// Results with unknown/zero values for the chosen field are stable-sorted to
// the end rather than dropped, since the sort is a re-ordering, not a filter.
func sortResultsByFilterOption(results []model.VideoResult, sortBy string) []model.VideoResult {
	switch sortBy {
	case "duration-desc":
		sort.SliceStable(results, func(i, j int) bool {
			return results[i].DurationSeconds > results[j].DurationSeconds
		})
	case "duration-asc":
		sort.SliceStable(results, func(i, j int) bool {
			iZero := results[i].DurationSeconds <= 0
			jZero := results[j].DurationSeconds <= 0
			if iZero != jZero {
				return jZero
			}
			return results[i].DurationSeconds < results[j].DurationSeconds
		})
	case "views":
		sort.SliceStable(results, func(i, j int) bool {
			return results[i].ViewsCount > results[j].ViewsCount
		})
	case "quality":
		sort.SliceStable(results, func(i, j int) bool {
			return ParseQualityLevel(results[i].Quality) > ParseQualityLevel(results[j].Quality)
		})
	}
	return results
}

// scoredResult holds a result with its relevance score for sorting
type scoredResult struct {
	result model.VideoResult
	score  float64
}

// sortAndFilterByRelevance sorts results by relevance score and filters by minimum score
// Returns filtered results that meet the minimum relevance threshold
func sortAndFilterByRelevance(results []model.VideoResult, query string, minScore float64) []model.VideoResult {
	return sortAndFilterByRelevanceWithOperators(results, query, minScore, nil, nil, nil, nil)
}

// sortAndFilterByRelevanceWithOperators sorts results by relevance and applies search operators
// exactPhrases requires results to contain all specified phrases
// exclusions removes results containing any excluded word
// requiredTerms requires results to contain every specified term (AND match)
// performers filters by performer name (OR match)
func sortAndFilterByRelevanceWithOperators(results []model.VideoResult, query string, minScore float64, exactPhrases []string, exclusions []string, requiredTerms []string, performers []string) []model.VideoResult {
	queryLower := strings.ToLower(query)
	results = filterSearchOperators(results, exactPhrases, exclusions, requiredTerms, performers)
	queryWords := strings.Fields(queryLower)
	if len(queryWords) == 0 {
		return results
	}
	return scoreAndFilterResults(results, queryLower, queryWords, minScore)
}

func filterSearchOperators(results []model.VideoResult, exactPhrases, exclusions, requiredTerms, performers []string) []model.VideoResult {
	if len(exactPhrases)+len(exclusions)+len(requiredTerms)+len(performers) == 0 {
		return results
	}
	filtered := make([]model.VideoResult, 0, len(results))
	for _, result := range results {
		if searchOperatorsMatch(result, exactPhrases, exclusions, requiredTerms, performers) {
			filtered = append(filtered, result)
		}
	}
	return filtered
}

func searchOperatorsMatch(result model.VideoResult, exactPhrases, exclusions, requiredTerms, performers []string) bool {
	titleLower := strings.ToLower(result.Title)
	if containsAny(titleLower, exclusions) || !containsAllPhrases(titleLower, exactPhrases) || !containsAllTerms(titleLower, requiredTerms) {
		return false
	}
	return matchesAnyPerformer(result.Performer, performers)
}

func containsAny(value string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(value, term) {
			return true
		}
	}
	return false
}

func containsAllPhrases(value string, phrases []string) bool {
	for _, phrase := range phrases {
		if !strings.Contains(value, strings.ToLower(phrase)) {
			return false
		}
	}
	return true
}

func containsAllTerms(value string, terms []string) bool {
	for _, term := range terms {
		if !strings.Contains(value, term) {
			return false
		}
	}
	return true
}

func matchesAnyPerformer(value string, performers []string) bool {
	if len(performers) == 0 {
		return true
	}
	performerLower := strings.ToLower(value)
	for _, performer := range performers {
		if strings.Contains(performerLower, performer) {
			return true
		}
	}
	return false
}

func scoreAndFilterResults(results []model.VideoResult, queryLower string, queryWords []string, minScore float64) []model.VideoResult {
	scored := make([]scoredResult, len(results))
	for i, result := range results {
		scored[i] = scoredResult{result: result, score: calculateRelevanceScore(result, queryLower, queryWords)}
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
	filtered := make([]model.VideoResult, 0, len(scored))
	for _, item := range scored {
		if minScore <= 0 || item.score >= minScore {
			filtered = append(filtered, item.result)
		}
	}
	return filtered
}

// calculateRelevanceScore computes a relevance score for a result
func calculateRelevanceScore(r model.VideoResult, queryLower string, queryWords []string) float64 {
	titleLower := strings.ToLower(r.Title)
	return exactAndWordRelevance(titleLower, queryLower, queryWords) +
		qualityRelevance(r.Quality) + viewsRelevance(r.ViewsCount) + durationAndTitleRelevance(r)
}

func exactAndWordRelevance(titleLower, queryLower string, queryWords []string) float64 {
	score := 0.0
	if strings.Contains(titleLower, queryLower) {
		score += 100
	}
	matchedWords := 0
	for _, word := range queryWords {
		if len(word) < 2 || !strings.Contains(titleLower, word) {
			continue
		}
		matchedWords++
		if strings.HasPrefix(titleLower, word) {
			score += 5
		}
	}
	if len(queryWords) > 0 {
		score += float64(matchedWords) / float64(len(queryWords)) * 50
	}
	return score
}

func qualityRelevance(value string) float64 {
	quality := strings.ToUpper(value)
	switch {
	case strings.Contains(quality, "4K"), strings.Contains(quality, "2160"):
		return 10
	case strings.Contains(quality, "1080"), strings.Contains(quality, "HD"):
		return 5
	case strings.Contains(quality, "720"):
		return 2
	default:
		return 0
	}
}

func viewsRelevance(views int64) float64 {
	switch {
	case views >= 1000000:
		return 6
	case views >= 100000:
		return 5
	case views >= 10000:
		return 4
	case views >= 1000:
		return 3
	case views >= 100:
		return 2
	case views > 0:
		return 1
	default:
		return 0
	}
}

func durationAndTitleRelevance(result model.VideoResult) float64 {
	score := 0.0
	if result.DurationSeconds >= 300 && result.DurationSeconds <= 1800 {
		score += 2
	}
	if len(result.Title) > 0 && len(result.Title) < 60 {
		score++
	}
	return score
}

// QualityLevel represents video quality as a numeric value for comparison
// Higher values = better quality
const (
	QualityUnknown = 0
	Quality240p    = 240
	Quality360p    = 360
	Quality480p    = 480
	Quality720p    = 720
	Quality1080p   = 1080
	Quality1440p   = 1440
	Quality4K      = 2160
)

// ParseQualityLevel converts a quality string to a numeric level
// Returns QualityUnknown (0) if quality cannot be determined
func ParseQualityLevel(quality string) int {
	if quality == "" {
		return QualityUnknown
	}

	q := strings.ToUpper(quality)

	// Check for explicit resolution numbers
	if strings.Contains(q, "4K") || strings.Contains(q, "2160") || strings.Contains(q, "UHD") {
		return Quality4K
	}
	if strings.Contains(q, "1440") || strings.Contains(q, "2K") || strings.Contains(q, "QHD") {
		return Quality1440p
	}
	if strings.Contains(q, "1080") || strings.Contains(q, "FHD") {
		return Quality1080p
	}
	if strings.Contains(q, "720") {
		return Quality720p
	}
	if strings.Contains(q, "480") || strings.Contains(q, "SD") {
		return Quality480p
	}
	if strings.Contains(q, "360") {
		return Quality360p
	}
	if strings.Contains(q, "240") {
		return Quality240p
	}

	// "HD" without specific resolution typically means 720p+
	if strings.Contains(q, "HD") {
		return Quality720p
	}

	return QualityUnknown
}

// meetsMinQuality checks if a result meets the minimum quality requirement
// Unknown quality (0) passes the filter to avoid excluding videos without quality info
func meetsMinQuality(resultQuality string, minQuality int) bool {
	if minQuality <= 0 {
		// No minimum set
		return true
	}

	level := ParseQualityLevel(resultQuality)
	if level == QualityUnknown {
		// Unknown quality passes (we don't want to filter videos without quality info)
		return true
	}

	return level >= minQuality
}

// getEnginesToUse returns the engines to use for search
// engineTimeout returns the per-engine search timeout for the named engine,
// honoring Search.EngineTimeouts overrides and falling back to the global
// Search.EngineTimeout (default 15s). Used to bound each engine's context so a
// single slow engine cannot exceed its own budget.
func (m *EngineManager) engineTimeout(name string) time.Duration {
	secs := 15
	if m.appConfig != nil {
		if m.appConfig.Search.EngineTimeout > 0 {
			secs = m.appConfig.Search.EngineTimeout
		}
		if m.appConfig.Search.EngineTimeouts != nil {
			if override, ok := m.appConfig.Search.EngineTimeouts[name]; ok && override > 0 {
				secs = override
			}
		}
	}
	return time.Duration(secs) * time.Second
}

// batchDeadline returns how long the collector waits for the whole fan-out
// before returning with whatever has arrived. It is the largest per-engine
// timeout among the selected engines plus a small grace, so one hung engine
// (e.g. one that ignores context cancellation) can never block the response
// beyond the slowest engine's own budget.
//
// The result is additionally hard-capped at the HTTP server's configured
// Server.Limits.WriteTimeout (default 30s per AI.md PART 5/6) minus a
// writeTimeoutSafetyMargin. Without this cap, nothing ties the engine-timeout
// configuration to the server's actual write deadline: under concurrent load
// (many simultaneous searches contending for goroutine scheduling and
// outbound network I/O), total handler time — batch collection plus
// post-processing plus writing the response — can creep past WriteTimeout.
// When that happens, net/http aborts the response mid-write with a raw
// connection reset instead of a normal HTTP response; browsers surface this
// as net::ERR_FAILED / ERR_EMPTY_RESPONSE. Capping batchDeadline guarantees
// the handler always has margin left to finish sorting/rendering/writing a
// (possibly degraded) 200 response before the server's write deadline fires.
// Reproduced live: an 80-way concurrent burst against /search pushed total
// handler time to ~30-32s (server access log, 200 status but a 2KB truncated
// body instead of the normal ~17KB), matching curl's "(52) Empty reply from
// server" on the client side.
func (m *EngineManager) batchDeadline(engines []SearchEngine) time.Duration {
	longest := time.Duration(0)
	for _, e := range engines {
		if t := m.engineTimeout(e.Name()); t > longest {
			longest = t
		}
	}
	if longest == 0 {
		longest = 15 * time.Second
	}
	deadline := longest + 2*time.Second

	writeTimeout := 30 * time.Second
	if m.appConfig != nil && m.appConfig.Server.Limits.WriteTimeout != "" {
		if wt, err := time.ParseDuration(m.appConfig.Server.Limits.WriteTimeout); err == nil && wt > 0 {
			writeTimeout = wt
		}
	}
	if maxAllowed := writeTimeout - writeTimeoutSafetyMargin; maxAllowed > 0 && deadline > maxAllowed {
		deadline = maxAllowed
	}
	return deadline
}

// writeTimeoutSafetyMargin is the time reserved, below the server's
// WriteTimeout, for post-collection work (sort, dedup, filter, template
// render, response write) to complete after the engine fan-out returns. See
// batchDeadline above.
const writeTimeoutSafetyMargin = 5 * time.Second

// searchQueueTimeout bounds how long a request waits for a free searchSem
// slot before giving up and returning an overload response. Kept short and
// fixed (not tied to WriteTimeout) so a caller always gets a fast answer —
// queuing itself must never become the reason a request runs long.
const searchQueueTimeout = 2 * time.Second

// overloadedSearchResponse builds the canonical error envelope (AI.md PART
// 14/PART 12 "Rate Limiting") returned when SearchWithOperators cannot
// acquire a searchSem slot within searchQueueTimeout. Ok:false + a stable
// RATE_LIMITED error code lets every caller (SearchPage, APISearch,
// BatchSearch, SSE) react the same way HTTP rate limiting already does
// elsewhere: fail fast and retryable, never hang until the connection resets.
func overloadedSearchResponse(startTime time.Time) *model.SearchResponse {
	return &model.SearchResponse{
		Ok: false,
		Data: model.SearchData{
			Results:       []model.VideoResult{},
			EnginesUsed:   []string{},
			EnginesFailed: []string{},
			SearchTimeMS:  time.Since(startTime).Milliseconds(),
		},
		Pagination: model.PaginationData{},
		Error:      "RATE_LIMITED",
		Message:    "Search capacity temporarily exceeded, please retry shortly",
	}
}

func (m *EngineManager) getEnginesToUse(engineNames []string) []SearchEngine {
	if hasNoEngineSelection(engineNames) {
		return nil
	}
	if len(engineNames) == 0 {
		return m.availableEngines()
	}
	if maxTier, ok := engineTierFilter(engineNames); ok {
		return m.availableEnginesThroughTier(maxTier)
	}
	return m.availableEnginesByName(engineNames)
}

func hasNoEngineSelection(engineNames []string) bool {
	for _, name := range engineNames {
		if name == "__none__" {
			return true
		}
	}
	return false
}

func engineTierFilter(engineNames []string) (int, bool) {
	maxTier := 0
	for _, name := range engineNames {
		switch name {
		case "tier1":
			if maxTier == 0 || maxTier > 1 {
				maxTier = 1
			}
		case "tier12":
			if maxTier == 0 || maxTier > 2 {
				maxTier = 2
			}
		}
	}
	return maxTier, maxTier > 0
}

func (m *EngineManager) availableEngines() []SearchEngine {
	var engines []SearchEngine
	for _, engine := range m.engines {
		if engine.IsAvailable() {
			engines = append(engines, engine)
		}
	}
	return engines
}

func (m *EngineManager) availableEnginesThroughTier(maxTier int) []SearchEngine {
	var engines []SearchEngine
	for _, engine := range m.engines {
		if engine.IsAvailable() && engine.Tier() <= maxTier {
			engines = append(engines, engine)
		}
	}
	return engines
}

func (m *EngineManager) availableEnginesByName(engineNames []string) []SearchEngine {
	var engines []SearchEngine
	for _, name := range engineNames {
		if engine, ok := m.engines[name]; ok && engine.IsAvailable() {
			engines = append(engines, engine)
		}
	}
	return engines
}

// GetEngine returns a specific engine by name
func (m *EngineManager) GetEngine(name string) (SearchEngine, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	engine, ok := m.engines[name]
	return engine, ok
}

// UnknownEngineNames returns names that are neither registered engines nor
// recognized special filters.
// Per IDEA.md Validation: "Engine names must be valid registered engines" -
// getEnginesToUse silently drops unrecognized names instead of erroring, so
// callers (APISearch, batch search, SSE) must validate up front and reject
// the request rather than returning a misleadingly-empty success response.
func (m *EngineManager) UnknownEngineNames(engineNames []string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var unknown []string
	for _, name := range engineNames {
		if name == "tier1" || name == "tier12" || name == "__none__" {
			continue
		}
		if _, ok := m.engines[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	return unknown
}

// ListEngines returns information about all engines
func (m *EngineManager) ListEngines() []model.EngineInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var infos []model.EngineInfo
	for _, engine := range m.engines {
		caps := engine.Capabilities()
		infos = append(infos, model.EngineInfo{
			Name:        engine.Name(),
			DisplayName: engine.DisplayName(),
			Enabled:     engine.IsAvailable(),
			Available:   engine.IsAvailable(),
			Tier:        engine.Tier(),
			Features:    getFeatures(engine),
			Capabilities: &model.EngineCapabilities{
				HasPreview:  caps.HasPreview,
				HasDownload: caps.HasDownload,
				HasDuration: caps.HasDuration,
				HasViews:    caps.HasViews,
			},
			Privacy: getEnginePrivacyScore(engine.Name()),
		})
	}
	return infos
}

// ListEnginesWithHealth returns engine info combined with runtime health stats
func (m *EngineManager) ListEnginesWithHealth() []model.EngineHealthInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	infos := make([]model.EngineHealthInfo, 0, len(m.engines))
	for _, eng := range m.engines {
		caps := eng.Capabilities()
		info := model.EngineHealthInfo{
			EngineInfo: model.EngineInfo{
				Name:        eng.Name(),
				DisplayName: eng.DisplayName(),
				Enabled:     eng.IsAvailable(),
				Available:   eng.IsAvailable(),
				Tier:        eng.Tier(),
				Features:    getFeatures(eng),
				Capabilities: &model.EngineCapabilities{
					HasPreview:  caps.HasPreview,
					HasDownload: caps.HasDownload,
					HasDuration: caps.HasDuration,
					HasViews:    caps.HasViews,
				},
				Privacy: getEnginePrivacyScore(eng.Name()),
			},
		}
		if ht, ok := eng.(HealthTracker); ok {
			info.Health = ht.GetStats()
		}
		infos = append(infos, info)
	}
	return infos
}

// ResetEngine resets the circuit breaker for a named engine.
// Returns true if the engine was found.
func (m *EngineManager) ResetEngine(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, eng := range m.engines {
		if eng.Name() == name {
			if cr, ok := eng.(CircuitResetter); ok {
				cr.ResetCircuitBreaker()
			}
			return true
		}
	}
	return false
}

// SetEngineEnabled enables or disables a named engine at runtime.
// Returns true if the engine was found.
func (m *EngineManager) SetEngineEnabled(name string, enabled bool) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, eng := range m.engines {
		if eng.Name() == name {
			if c, ok := eng.(ConfigurableSearchEngine); ok {
				c.SetEnabled(enabled)
				return true
			}
		}
	}
	return false
}

// EnabledCount returns the number of enabled engines
func (m *EngineManager) EnabledCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	count := 0
	for _, engine := range m.engines {
		if engine.IsAvailable() {
			count++
		}
	}
	return count
}

// SpellCorrect returns a spelling suggestion for the query, or "" if none.
// It uses Levenshtein distance against engine bang names and a small built-in
// word list. A suggestion is only returned when edit distance is 1-2 AND the
// suggestion differs from the input. Queries longer than 4 words are skipped.
func (m *EngineManager) SpellCorrect(query string) string {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(words) == 0 || len(words) > 4 {
		return ""
	}

	// Build word list from engine bang names + common search terms
	candidates := m.spellWordList()

	// Try to suggest correction for each word independently
	suggested := make([]string, len(words))
	anyChanged := false
	for i, word := range words {
		if len(word) <= 2 {
			suggested[i] = word
			continue
		}
		best := word
		// threshold: only suggest if dist <= 2
		bestDist := 3
		for _, candidate := range candidates {
			d := levenshtein(word, candidate)
			if d > 0 && d < bestDist {
				bestDist = d
				best = candidate
			}
		}
		suggested[i] = best
		if best != word {
			anyChanged = true
		}
	}

	if !anyChanged {
		return ""
	}
	return strings.Join(suggested, " ")
}

// spellWordList builds the spell correction vocabulary from engine names + builtins.
func (m *EngineManager) spellWordList() []string {
	m.mu.RLock()
	names := make([]string, 0, len(m.engines)+50)
	for _, eng := range m.engines {
		names = append(names, strings.ToLower(eng.Name()))
		names = append(names, strings.ToLower(eng.DisplayName()))
	}
	m.mu.RUnlock()

	// Common adult video search terms
	builtins := []string{
		"amateur", "amateur", "blonde", "brunette", "redhead", "milf", "teen",
		"lesbian", "threesome", "hardcore", "softcore", "solo", "couple",
		"anal", "blowjob", "handjob", "creampie", "cumshot", "facial",
		"interracial", "asian", "latina", "ebony", "european", "japanese",
		"german", "french", "british", "russian", "casting", "audition",
		"homemade", "pov", "hd", "4k", "compilation", "massage", "shower",
		"outdoor", "public", "office", "college", "babysitter", "stepsister",
		"stepbrother", "stepmother", "stepfather", "teacher", "doctor",
		"nurse", "secretary", "maid", "cheerleader", "yoga", "gym",
		"lingerie", "stockings", "heels", "tattoo", "piercing",
		"big", "huge", "tiny", "natural", "fake", "real", "perfect",
		"boobs", "tits", "ass", "butt", "booty", "legs",
	}
	return append(names, builtins...)
}

// levenshtein computes the Levenshtein edit distance between two strings.
func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	// Use two rows to save memory
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = min(min(prev[j]+1, curr[j-1]+1), prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// EngineDebugInfo contains detailed debug information for a single engine
type EngineDebugInfo struct {
	Name           string   `json:"name"`
	DisplayName    string   `json:"display_name"`
	Tier           int      `json:"tier"`
	Enabled        bool     `json:"enabled"`
	ResponseTimeMS int64    `json:"response_time_ms"`
	Error          string   `json:"error,omitempty"`
	RawResults     int      `json:"raw_results"`
	AfterThumbnail int      `json:"after_thumbnail_filter"`
	AfterDuration  int      `json:"after_duration_filter"`
	AfterANDMatch  int      `json:"after_and_match_filter"`
	FinalResults   int      `json:"final_results"`
	SampleTitles   []string `json:"sample_titles,omitempty"`
	SampleTags     []string `json:"sample_tags,omitempty"`
}

// DebugSearchResult contains comprehensive debug info for all engines
type DebugSearchResult struct {
	Query          string            `json:"query"`
	MinDuration    int               `json:"min_duration_seconds"`
	TotalEngines   int               `json:"total_engines"`
	EnabledEngines int               `json:"enabled_engines"`
	SuccessEngines int               `json:"success_engines"`
	FailedEngines  int               `json:"failed_engines"`
	TotalRaw       int               `json:"total_raw_results"`
	TotalFinal     int               `json:"total_final_results"`
	SearchTimeMS   int64             `json:"search_time_ms"`
	Engines        []EngineDebugInfo `json:"engines"`
}

// DebugSearch performs a search across ALL engines (ignoring disabled state) and returns detailed debug info
// This helps identify why results are low by showing filtering at each stage
func (m *EngineManager) DebugSearch(ctx context.Context, query string, page int) *DebugSearchResult {
	startTime := time.Now()
	allEngines := m.snapshotAllEngines()
	results := m.searchAllForDebug(ctx, query, page, allEngines)
	minDuration := m.searchMinDuration()
	engineInfos, successCount, failedCount, totalRaw, totalFinal := summarizeDebugResults(results, query, minDuration)
	enabledCount := countAvailableEngines(allEngines)

	return &DebugSearchResult{
		Query:          query,
		MinDuration:    minDuration,
		TotalEngines:   len(allEngines),
		EnabledEngines: enabledCount,
		SuccessEngines: successCount,
		FailedEngines:  failedCount,
		TotalRaw:       totalRaw,
		TotalFinal:     totalFinal,
		SearchTimeMS:   time.Since(startTime).Milliseconds(),
		Engines:        engineInfos,
	}
}

func countAvailableEngines(engines []SearchEngine) int {
	count := 0
	for _, engine := range engines {
		if engine.IsAvailable() {
			count++
		}
	}
	return count
}

type debugSearchResult struct {
	engine         SearchEngine
	results        []model.VideoResult
	err            error
	responseTimeMS int64
}

func (m *EngineManager) snapshotAllEngines() []SearchEngine {
	m.mu.RLock()
	defer m.mu.RUnlock()
	engines := make([]SearchEngine, 0, len(m.engines))
	for _, engine := range m.engines {
		engines = append(engines, engine)
	}
	return engines
}

func (m *EngineManager) searchAllForDebug(ctx context.Context, query string, page int, engines []SearchEngine) []debugSearchResult {
	results := make(chan debugSearchResult, len(engines))
	var wg sync.WaitGroup
	for _, engine := range engines {
		wg.Add(1)
		go runDebugEngineSearch(ctx, query, page, engine, &wg, results)
	}
	go func() { wg.Wait(); close(results) }()
	var collected []debugSearchResult
	for result := range results {
		collected = append(collected, result)
	}
	return collected
}

func runDebugEngineSearch(ctx context.Context, query string, page int, engine SearchEngine, wg *sync.WaitGroup, results chan<- debugSearchResult) {
	go func() {
		defer wg.Done()
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("[engine] panic in debug %s.Search: %v", engine.Name(), recovered)
				results <- debugSearchResult{engine: engine, err: fmt.Errorf("engine panic: %v", recovered)}
			}
		}()
		started := time.Now()
		found, err := engine.Search(ctx, query, page)
		results <- debugSearchResult{engine: engine, results: found, err: err, responseTimeMS: time.Since(started).Milliseconds()}
	}()
}

func (m *EngineManager) searchMinDuration() int {
	if m.appConfig == nil {
		return 0
	}
	return m.appConfig.Search.MinDurationSeconds
}

func summarizeDebugResults(results []debugSearchResult, query string, minDuration int) ([]EngineDebugInfo, int, int, int, int) {
	var infos []EngineDebugInfo
	var successes, failures, totalRaw, totalFinal int
	for _, result := range results {
		info := debugInfoForResult(result, query, minDuration)
		if result.err != nil {
			failures++
		} else {
			successes++
			totalRaw += info.RawResults
			totalFinal += info.FinalResults
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].Tier != infos[j].Tier {
			return infos[i].Tier < infos[j].Tier
		}
		return infos[i].Name < infos[j].Name
	})
	return infos, successes, failures, totalRaw, totalFinal
}

func debugInfoForResult(result debugSearchResult, query string, minDuration int) EngineDebugInfo {
	engine := result.engine
	info := EngineDebugInfo{Name: engine.Name(), DisplayName: engine.DisplayName(), Tier: engine.Tier(), Enabled: engine.IsAvailable(), ResponseTimeMS: result.responseTimeMS}
	if result.err != nil {
		info.Error = result.err.Error()
		return info
	}
	info.RawResults = len(result.results)
	info.AfterThumbnail, info.AfterDuration, info.AfterANDMatch, info.SampleTitles, info.SampleTags = inspectDebugResults(result.results, query, minDuration)
	info.FinalResults = info.AfterANDMatch
	return info
}

func inspectDebugResults(results []model.VideoResult, query string, minDuration int) (int, int, int, []string, []string) {
	var afterThumbnail, afterDuration, afterAND int
	var titles, tags []string
	for _, result := range results {
		collectDebugSamples(result, &titles, &tags)
		if !isValidVideoURL(result.URL) || !isValidThumbnail(result.Thumbnail) {
			continue
		}
		afterThumbnail++
		if minDuration > 0 && result.DurationSeconds > 0 && result.DurationSeconds < minDuration {
			continue
		}
		afterDuration++
		if resultMatchesAllTerms(result, query) {
			afterAND++
		}
	}
	return afterThumbnail, afterDuration, afterAND, titles, tags
}

func collectDebugSamples(result model.VideoResult, titles, tags *[]string) {
	if len(*titles) < 3 {
		*titles = append(*titles, result.Title)
	}
	for _, tag := range result.Tags {
		if len(*tags) >= 5 {
			break
		}
		*tags = append(*tags, tag)
	}
}

// engineResult holds the result from a single engine search
type engineResult struct {
	engine         string
	results        []model.VideoResult
	err            error
	responseTimeMS int64
}

// isValidThumbnail checks if a thumbnail URL is valid and usable
// Discards empty, placeholder, or invalid thumbnails per IDEA.md
func isValidThumbnail(thumbnail string) bool {
	if thumbnail == "" {
		return false
	}
	// Check for common placeholder patterns
	lower := strings.ToLower(thumbnail)
	if strings.Contains(lower, "placeholder") ||
		strings.Contains(lower, "no-image") ||
		strings.Contains(lower, "noimage") ||
		strings.Contains(lower, "default_thumb") ||
		strings.Contains(lower, "blank.") ||
		strings.Contains(lower, "missing") {
		return false
	}
	// Must be a valid URL
	if !strings.HasPrefix(thumbnail, "http://") && !strings.HasPrefix(thumbnail, "https://") {
		return false
	}
	return true
}

// normalizeResultSource assigns canonical source identifiers from the
// registered engine so every API result uses the same source metadata.
func normalizeResultSource(result *model.VideoResult, engineName string, engine interface{ DisplayName() string }) {
	result.Source = engineName
	if result.ID == "" {
		result.ID = GenerateResultID(result.URL, engineName)
	}
	if engine != nil {
		result.SourceDisplay = engine.DisplayName()
		return
	}
	result.SourceDisplay = engineName
}

// sanitizePreviewURL validates a preview URL for browser <video> playback
// Returns "" when the URL is not absolute http(s) or points at a resource a
// <video> element cannot play (image rollovers, HLS playlists), so the frontend
// never shows a swipe/hover preview affordance that is guaranteed to fail
func sanitizePreviewURL(preview string) string {
	preview = strings.TrimSpace(preview)
	if preview == "" {
		return ""
	}
	// Protocol-relative URLs default to https
	if strings.HasPrefix(preview, "//") {
		preview = "https:" + preview
	}
	if !strings.HasPrefix(preview, "http://") && !strings.HasPrefix(preview, "https://") {
		return ""
	}
	// Strip query string and fragment to inspect the path extension
	pathOnly := preview
	if idx := strings.IndexAny(pathOnly, "?#"); idx != -1 {
		pathOnly = pathOnly[:idx]
	}
	lower := strings.ToLower(pathOnly)
	// Extensions a <video> element cannot play natively: static/animated images and HLS playlists
	unplayable := []string{".gif", ".jpg", ".jpeg", ".png", ".webp", ".avif", ".m3u8"}
	for _, ext := range unplayable {
		if strings.HasSuffix(lower, ext) {
			return ""
		}
	}
	return preview
}

// normalizeURL normalizes a URL for deduplication purposes
// Handles: http/https, www/non-www, trailing slashes, query params
func normalizeURL(urlStr string) string {
	if urlStr == "" {
		return ""
	}

	// Lowercase the URL
	normalized := strings.ToLower(urlStr)

	// Remove protocol prefix for comparison
	normalized = strings.TrimPrefix(normalized, "https://")
	normalized = strings.TrimPrefix(normalized, "http://")

	// Remove www. prefix
	normalized = strings.TrimPrefix(normalized, "www.")

	// Remove trailing slash
	normalized = strings.TrimSuffix(normalized, "/")

	// Remove common tracking parameters but keep essential ones
	// Split at ? to handle query params
	if idx := strings.Index(normalized, "?"); idx != -1 {
		basePath := normalized[:idx]
		// For video sites, the path usually contains the video ID
		// Remove query params for deduplication
		normalized = basePath
	}

	// Remove fragment
	if idx := strings.Index(normalized, "#"); idx != -1 {
		normalized = normalized[:idx]
	}

	return normalized
}

// normalizeTitle normalizes a title for fuzzy deduplication
// Removes special characters, normalizes whitespace, sorts words alphabetically
// This catches cross-engine duplicates with identical or near-identical titles
func normalizeTitle(title string) string {
	if title == "" {
		return ""
	}

	// Lowercase
	normalized := strings.ToLower(title)

	// Remove special characters (keep only alphanumeric and spaces)
	var result strings.Builder
	for _, r := range normalized {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' {
			result.WriteRune(r)
		}
	}
	normalized = result.String()

	// Split into words and filter out short words (likely noise)
	words := strings.Fields(normalized)
	var significantWords []string
	for _, w := range words {
		// Keep words with > 2 chars
		if len(w) > 2 {
			significantWords = append(significantWords, w)
		}
	}

	// Title too short after filtering - return empty to skip title dedup
	if len(significantWords) < 3 {
		return ""
	}

	// Sort words for position-independent matching
	sort.Strings(significantWords)

	return strings.Join(significantWords, " ")
}

// jaroSimilarity computes the Jaro string similarity between two strings.
// Returns a value in [0, 1], where 1 = identical.
func jaroSimilarity(s1, s2 string) float64 {
	if s1 == s2 {
		return 1.0
	}
	if len(s1) == 0 || len(s2) == 0 {
		return 0.0
	}

	matchDist := max(len(s1), len(s2))/2 - 1
	if matchDist < 0 {
		matchDist = 0
	}

	s1Matches, s2Matches, matches := matchJaroCharacters(s1, s2, matchDist)
	if matches == 0 {
		return 0.0
	}
	transpositions := countJaroTranspositions(s1, s2, s1Matches, s2Matches)
	m := float64(matches)
	return (m/float64(len(s1)) + m/float64(len(s2)) + (m-float64(transpositions)/2)/m) / 3.0
}

func matchJaroCharacters(s1, s2 string, matchDist int) ([]bool, []bool, int) {
	s1Matches := make([]bool, len(s1))
	s2Matches := make([]bool, len(s2))
	matches := 0
	for i, c1 := range s1 {
		lo := max(0, i-matchDist)
		hi := min(len(s2)-1, i+matchDist)
		for j := lo; j <= hi; j++ {
			if s2Matches[j] || rune(s2[j]) != c1 {
				continue
			}
			s1Matches[i] = true
			s2Matches[j] = true
			matches++
			break
		}
	}
	return s1Matches, s2Matches, matches
}

func countJaroTranspositions(s1, s2 string, s1Matches, s2Matches []bool) int {
	k := 0
	transpositions := 0
	for i := 0; i < len(s1); i++ {
		if !s1Matches[i] {
			continue
		}
		for k < len(s2) && !s2Matches[k] {
			k++
		}
		if k < len(s2) && s1[i] != s2[k] {
			transpositions++
		}
		k++
	}

	return transpositions
}

// jaroWinklerSimilarity extends Jaro with a prefix bonus for titles that share a common prefix.
// p is the scaling factor (standard = 0.1, max 0.25). Returns [0, 1].
func jaroWinklerSimilarity(s1, s2 string) float64 {
	jaro := jaroSimilarity(s1, s2)
	if jaro < 0.7 {
		return jaro
	}

	prefixLen := 0
	for i := 0; i < min(4, min(len(s1), len(s2))); i++ {
		if s1[i] != s2[i] {
			break
		}
		prefixLen++
	}

	return jaro + float64(prefixLen)*0.1*(1-jaro)
}

// titlesAreFuzzyDuplicates returns true when two normalized titles are nearly identical
// using Jaro-Winkler similarity with a threshold of 0.92.
func titlesAreFuzzyDuplicates(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return jaroWinklerSimilarity(a, b) >= 0.92
}

// resultMatchesAllTerms checks if a video result matches ALL search terms using synonym expansion
// This implements AND logic: "pregnant teen lesbian" only returns results containing ALL three terms
// Each term can match via any of its synonyms (e.g., "teen" matches "18", "young", "barely legal", etc.)
func resultMatchesAllTerms(r model.VideoResult, query string) bool {
	// Expand query terms using taxonomy
	expandedTerms := ExpandSearchTerms(query)
	if len(expandedTerms) == 0 {
		// No terms to match
		return true
	}

	// Build combined text from title, tags, and performer
	combinedText := strings.ToLower(r.Title)
	if len(r.Tags) > 0 {
		combinedText += " " + strings.ToLower(strings.Join(r.Tags, " "))
	}
	if r.Performer != "" {
		combinedText += " " + strings.ToLower(r.Performer)
	}

	// Use taxonomy's MatchesAllTerms to check AND logic with synonyms
	return MatchesAllTerms(combinedText, expandedTerms)
}

// StreamResult represents a single result sent via SSE
type StreamResult struct {
	Result           model.VideoResult `json:"result,omitempty"`
	Engine           string            `json:"engine"`
	Done             bool              `json:"done"`
	Error            string            `json:"error,omitempty"`
	DisplayCount     int               `json:"display_count,omitempty"`
	DisplayCountText string            `json:"display_count_text,omitempty"`
	// Overloaded is set instead of a normal per-engine Error when the
	// searchSem concurrency guard could not be acquired within
	// searchQueueTimeout (see overloadedSearchResponse / SearchWithOperators).
	// Callers (e.g. handleSearchSSE) must check this first and translate it
	// into a RATE_LIMITED signal rather than treating Error as an
	// engine-specific failure.
	Overloaded bool `json:"-"`
}

// EnginesToUseCount returns how many engines will be queried for the given
// engine name filter, without performing a search. SSE handlers use this to
// report an accurate "engines queried" total, distinct from "engines that
// returned results" (which can legitimately be 0 for a zero-match query).
func (m *EngineManager) EnginesToUseCount(engineNames []string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.getEnginesToUse(engineNames))
}

// SearchStream performs a search across enabled engines and streams results via channel
// Results are deduplicated by URL across all engines
func (m *EngineManager) SearchStream(ctx context.Context, query string, page int, engineNames []string) <-chan StreamResult {
	return m.SearchStreamWithOperators(ctx, query, page, engineNames, nil, nil, nil, nil, false, 0, false, 0, 0, 0, "")
}

// SearchStreamWithOperators performs a streaming search with optional search operators
// exactPhrases requires results to contain all specified phrases
// exclusions removes results containing any excluded word
// requiredTerms requires results to contain every specified term (AND match)
// performers filters by performer name (OR match)
// showAI overrides server AI filter setting (true = show AI content)
// minQuality filters by minimum quality level (0 = no filter, 360 = 360p+, etc.)
// previewFirst sorts each engine's result batch so preview-capable results stream first
// userMinDuration is the user's minimum duration preference in seconds (0 = use server config)
// maxDuration, in seconds, rejects results longer than this (0 = no maximum); it is
// the SSE-path equivalent of ResultFilterOptions.MaxDuration used by the synchronous
// SearchWithOperators, kept as a plain parameter here since streaming callers already
// pass minQuality/userMinDuration positionally rather than via a struct.
// resultsPerPage caps how many results this batch may stream in total across
// all engines, honoring the user's results-per-page preference server-side per
// IDEA.md "Pagination" ("The server still determines each batch's contents and
// size"); <=0 falls back to the config default, mirroring SearchWithOperators.
// sessionID, when non-empty, scopes cross-page result deduplication to a single
// client search session (see AI.md PART 14 "State management -> Server (sessions)")
// so that page=2, page=3, ... of the same infinite-scroll search never resurface
// a result already returned on an earlier page.
func (m *EngineManager) SearchStreamWithOperators(ctx context.Context, query string, page int, engineNames []string, exactPhrases []string, exclusions []string, requiredTerms []string, performers []string, showAI bool, minQuality int, previewFirst bool, userMinDuration int, maxDuration int, resultsPerPage int, sessionID string) <-chan StreamResult {
	output := make(chan StreamResult, 100)
	go func() {
		defer close(output)
		if !m.acquireStreamSearchSlot(ctx, output) {
			return
		}
		defer func() { <-m.searchSem }()
		m.runStreamSearch(ctx, query, page, engineNames, exactPhrases, exclusions, requiredTerms, performers, showAI, minQuality, previewFirst, userMinDuration, maxDuration, resultsPerPage, sessionID, output)
	}()
	return output
}

func (m *EngineManager) acquireStreamSearchSlot(ctx context.Context, output chan<- StreamResult) bool {
	select {
	case m.searchSem <- struct{}{}:
		return true
	case <-time.After(searchQueueTimeout):
		select {
		case output <- StreamResult{Overloaded: true, Error: "RATE_LIMITED", Done: true}:
		case <-ctx.Done():
		}
	case <-ctx.Done():
		select {
		case output <- StreamResult{Overloaded: true, Error: "RATE_LIMITED", Done: true}:
		default:
		}
	}
	return false
}

func (m *EngineManager) runStreamSearch(ctx context.Context, query string, page int, engineNames, exactPhrases, exclusions, requiredTerms, performers []string, showAI bool, minQuality int, previewFirst bool, userMinDuration, maxDuration, resultsPerPage int, sessionID string, output chan<- StreamResult) {
	engines := m.selectedEngines(engineNames)
	state := newStreamSearchState(m, ctx, query, page, exactPhrases, exclusions, requiredTerms, performers, showAI, minQuality, userMinDuration, maxDuration, resolveStreamPageSize(resultsPerPage, m), sessionID, previewFirst)
	var workers sync.WaitGroup
	for _, engine := range engines {
		workers.Add(1)
		go state.searchEngine(engine, output, &workers)
	}
	workers.Wait()
}

type streamSearchState struct {
	manager       *EngineManager
	ctx           context.Context
	query         string
	page          int
	exactPhrases  []string
	exclusions    []string
	requiredTerms []string
	performers    []string
	showAI        bool
	minQuality    int
	minDuration   int
	maxDuration   int
	resultsLimit  int
	sessionID     string
	previewFirst  bool
	seenMu        sync.Mutex
	seenURLs      map[string]bool
	seenTitles    []string
	acceptedTotal int
}

func newStreamSearchState(manager *EngineManager, ctx context.Context, query string, page int, exactPhrases, exclusions, requiredTerms, performers []string, showAI bool, minQuality, userMinDuration, maxDuration, resultsLimit int, sessionID string, previewFirst bool) *streamSearchState {
	minDuration := 0
	if manager.appConfig != nil {
		minDuration = manager.appConfig.Search.MinDurationSeconds
	}
	if userMinDuration > minDuration {
		minDuration = userMinDuration
	}
	return &streamSearchState{
		manager: manager, ctx: ctx, query: query, page: page,
		exactPhrases: exactPhrases, exclusions: exclusions, requiredTerms: requiredTerms,
		performers: performers, showAI: showAI, minQuality: minQuality,
		minDuration: minDuration, maxDuration: maxDuration, resultsLimit: resultsLimit,
		sessionID: sessionID, previewFirst: previewFirst,
		seenURLs: make(map[string]bool), seenTitles: make([]string, 0, 64),
	}
}

func resolveStreamPageSize(requested int, manager *EngineManager) int {
	if requested > 0 {
		return requested
	}
	if manager.appConfig != nil && manager.appConfig.Search.ResultsPerPage > 0 {
		return manager.appConfig.Search.ResultsPerPage
	}
	return 50
}

func (state *streamSearchState) searchEngine(engine SearchEngine, output chan<- StreamResult, workers *sync.WaitGroup) {
	defer workers.Done()
	defer state.recoverEnginePanic(engine, output)
	results, err := engine.Search(state.ctx, state.query, state.page)
	if err != nil {
		state.sendEngineMessage(output, StreamResult{Engine: engine.Name(), Error: err.Error()})
		return
	}
	accepted := state.filterAndAccept(engine, results)
	if state.previewFirst {
		accepted = sortResultsPreviewFirst(accepted)
	}
	state.sendEngineResults(engine, accepted, output)
}

func (state *streamSearchState) recoverEnginePanic(engine SearchEngine, output chan<- StreamResult) {
	if recovered := recover(); recovered != nil {
		log.Printf("[engine] panic in SSE %s.Search: %v", engine.Name(), recovered)
		state.sendEngineMessage(output, StreamResult{Engine: engine.Name(), Error: fmt.Sprintf("engine panic: %v", recovered)})
	}
}

func (state *streamSearchState) sendEngineMessage(output chan<- StreamResult, message StreamResult) {
	select {
	case output <- message:
	case <-state.ctx.Done():
	}
}

func (state *streamSearchState) sendEngineResults(engine SearchEngine, results []model.VideoResult, output chan<- StreamResult) {
	for _, result := range results {
		select {
		case output <- StreamResult{Result: result, Engine: engine.Name()}:
		case <-state.ctx.Done():
			return
		}
	}
	state.sendEngineMessage(output, StreamResult{Engine: engine.Name(), Done: true})
}

func (state *streamSearchState) filterAndAccept(engine SearchEngine, results []model.VideoResult) []model.VideoResult {
	accepted := make([]model.VideoResult, 0, len(results))
	for _, result := range results {
		normalizeResultSource(&result, engine.Name(), engine)
		if !state.resultEligible(&result) {
			continue
		}
		ok, full := state.acceptUniqueResult(result)
		if full {
			break
		}
		if ok {
			accepted = append(accepted, result)
		}
	}
	return accepted
}

func (state *streamSearchState) resultEligible(result *model.VideoResult) bool {
	if !model.IsValidVideoMetadata(result.Title, result.Description) || isContentIDRestricted(state.ctx, result.ID) || !isValidVideoURL(result.URL) || !isValidThumbnail(result.Thumbnail) {
		return false
	}
	if state.minDuration > 0 && result.DurationSeconds > 0 && result.DurationSeconds < state.minDuration {
		return false
	}
	if state.maxDuration > 0 && result.DurationSeconds > 0 && result.DurationSeconds > state.maxDuration {
		return false
	}
	result.PreviewURL = sanitizePreviewURL(result.PreviewURL)
	return state.matchesStreamOperators(*result)
}

func (state *streamSearchState) matchesStreamOperators(result model.VideoResult) bool {
	title := strings.ToLower(result.Title)
	if containsAny(title, state.exclusions) || !containsAllPhrases(title, state.exactPhrases) || !containsAllTerms(title, state.requiredTerms) || !matchesAnyPerformer(result.Performer, state.performers) {
		return false
	}
	if state.manager.appConfig != nil && state.manager.appConfig.Search.AIFilter.Enabled && !state.showAI && isAIGeneratedContent(title, result.Tags, state.manager.appConfig.Search.AIFilter.Keywords) {
		return false
	}
	return meetsMinQuality(result.Quality, state.minQuality) && resultMatchesAllTerms(result, state.query)
}

func (state *streamSearchState) acceptUniqueResult(result model.VideoResult) (bool, bool) {
	url := normalizeURL(result.URL)
	title := normalizeTitle(result.Title)
	state.seenMu.Lock()
	defer state.seenMu.Unlock()
	if state.seenURLs[url] || titleMatchesSeenResult(title, state.seenTitles) {
		return false, false
	}
	if state.acceptedTotal >= state.resultsLimit {
		return false, true
	}
	if state.manager.sessionDedup.CheckAndMark(state.sessionID, url, title) {
		return false, false
	}
	state.seenURLs[url] = true
	if title != "" {
		state.seenTitles = append(state.seenTitles, title)
	}
	state.acceptedTotal++
	return true, false
}

func titleMatchesSeenResult(title string, seenTitles []string) bool {
	if title == "" {
		return false
	}
	for _, seen := range seenTitles {
		if titlesAreFuzzyDuplicates(title, seen) {
			return true
		}
	}
	return false
}

// getFeatures returns the features supported by an engine
func getFeatures(engine SearchEngine) []string {
	var features []string
	if engine.SupportsFeature(FeaturePagination) {
		features = append(features, "pagination")
	}
	if engine.SupportsFeature(FeatureSorting) {
		features = append(features, "sorting")
	}
	if engine.SupportsFeature(FeatureFiltering) {
		features = append(features, "filtering")
	}
	if engine.SupportsFeature(FeatureThumbnailPreview) {
		features = append(features, "thumbnail_preview")
	}
	return features
}

// isAIGeneratedContent checks if a video result appears to be AI-generated content
// by matching against keywords in title and tags
func isAIGeneratedContent(titleLower string, tags []string, keywords []string) bool {
	// Check title for AI keywords
	for _, keyword := range keywords {
		if strings.Contains(titleLower, strings.ToLower(keyword)) {
			return true
		}
	}

	// Check tags for AI keywords
	for _, tag := range tags {
		tagLower := strings.ToLower(tag)
		for _, keyword := range keywords {
			if strings.Contains(tagLower, strings.ToLower(keyword)) {
				return true
			}
		}
	}

	return false
}
