// SPDX-License-Identifier: MIT
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/parser"
)

// MaxEngineResponseBytes caps the response body size read from any third-party
// engine to prevent unbounded memory allocation from a malicious or
// misbehaving upstream (32 MiB is well above any legitimate search HTML page).
const MaxEngineResponseBytes int64 = 32 * 1024 * 1024

// readEngineBody reads the response body from an engine endpoint with a hard
// size cap. All engine response bodies MUST be read via this helper - never
// io.ReadAll directly on resp.Body (PART 11 security: bound untrusted input).
func readEngineBody(resp *http.Response) ([]byte, error) {
	return io.ReadAll(io.LimitReader(resp.Body, MaxEngineResponseBytes))
}

func resolveSourceURL(baseURL, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	base, baseErr := url.Parse(baseURL)
	ref, refErr := url.Parse(value)
	if baseErr != nil || refErr != nil {
		return value
	}
	if ref.Scheme == "" && ref.Host != "" {
		ref.Scheme = base.Scheme
	}
	if ref.IsAbs() || ref.Host != "" {
		return ref.String()
	}
	if base.Scheme == "" || base.Host == "" {
		return value
	}
	return base.ResolveReference(ref).String()
}

func isValidVideoURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed == nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return true
	default:
		return false
	}
}

// genericSearch performs a generic search using common patterns
func genericSearch(ctx context.Context, e *BaseEngine, url, selector string) ([]model.VideoResult, error) {
	return genericSearchWithPageValidation(ctx, e, url, selector, false)
}

func genericSearchWithPageValidation(ctx context.Context, e *BaseEngine, url, selector string, rejectUnrenderedEmptyPage bool) ([]model.VideoResult, error) {
	resp, err := e.MakeRequest(ctx, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	// Read body for debug logging (size-capped)
	body, err := readEngineBody(resp)
	if err != nil {
		return nil, err
	}

	// Log response metadata when debug is enabled (never the raw body)
	debugLogEngineResponse(e.Name(), url, len(body))

	// Parse HTML from body
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if strings.Contains(strings.ToLower(string(body)), "cookies required") {
		return nil, fmt.Errorf("upstream requires browser cookies")
	}

	results, fieldStats := parseGenericSearchResults(doc, selector, e)
	if rejectUnrenderedEmptyPage && len(results) == 0 && strings.TrimSpace(doc.Find("title").First().Text()) == "" {
		return nil, fmt.Errorf("upstream returned an unrendered search page")
	}

	// Best-effort per-result detail-page fetch for schema.org VideoObject
	// JSON-LD (Search.DetailEnrichment, off by default - see config.go).
	enrichDetailResults(ctx, e, results)

	// Log parse results when debug is enabled
	debugLogEngineParseResult(e.Name(), results, fieldStats)

	return results, nil
}

func parseGenericSearchResults(doc *goquery.Document, selector string, engine *BaseEngine) ([]model.VideoResult, map[string]int) {
	ldIndex := parseJSONLDVideos(doc, engine.baseURL)
	results := make([]model.VideoResult, 0)
	fieldStats := map[string]int{"preview": 0, "thumb": 0, "quality": 0}
	doc.Find(selector).Each(func(_ int, card *goquery.Selection) {
		result := parseGenericVideoItem(card, engine.baseURL, engine.Name(), engine.DisplayName())
		if result.Title == "" || result.URL == "" {
			return
		}
		if ld, ok := ldIndex[result.URL]; ok {
			mergeLDVideoInfo(&result, ld)
		}
		results = append(results, result)
		countParsedFields(fieldStats, result)
	})
	return results, fieldStats
}

func countParsedFields(stats map[string]int, result model.VideoResult) {
	if result.PreviewURL != "" {
		stats["preview"]++
	}
	if result.Thumbnail != "" {
		stats["thumb"]++
	}
	if result.Quality != "" {
		stats["quality"]++
	}
}

// enrichDetailResults optionally fetches each result's own detail page to
// extract schema.org VideoObject JSON-LD (description/tags/performer/
// rating/published) that listing pages never carry - only individual video
// pages emit it, on every engine checked. Gated by
// Search.DetailEnrichment.Enabled (default off) and capped to the first
// DetailEnrichment.MaxResults items so the extra request volume against the
// upstream site stays bounded. Runs the capped fetches concurrently, so the
// added wall-clock cost is one detail-page round trip, not MaxResults of
// them; each fetch inherits ctx (the caller's per-engine search deadline),
// so a slow/unresponsive site simply times out without enrichment rather
// than delaying the search. Best-effort: any fetch/parse failure is silently
// ignored and the result keeps its selector-derived fields.
func enrichDetailResults(ctx context.Context, e *BaseEngine, results []model.VideoResult) {
	cfg := e.appConfig
	if cfg == nil || !cfg.Search.DetailEnrichment.Enabled || len(results) == 0 {
		return
	}

	max := cfg.Search.DetailEnrichment.MaxResults
	if max <= 0 || max > len(results) {
		max = len(results)
	}

	// Kept short by design (see config.go doc comment) - enrichment must
	// never make search results feel slow to the user.
	timeout := time.Duration(cfg.Search.DetailEnrichment.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 2 * time.Second
	}

	var wg sync.WaitGroup
	for i := 0; i < max; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			enrichOneDetailResult(ctx, e, &results[idx], timeout)
		}(i)
	}
	wg.Wait()
}

// enrichOneDetailResult fetches a single result's detail page and merges any
// VideoObject JSON-LD found into r. See enrichDetailResults for the gating
// and cost rationale.
func enrichOneDetailResult(ctx context.Context, e *BaseEngine, r *model.VideoResult, timeout time.Duration) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := e.MakeRequest(reqCtx, r.URL)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readEngineBody(resp)
	if err != nil {
		return
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return
	}

	ldIndex := parseJSONLDVideos(doc, e.baseURL)
	if ld, ok := ldIndex[r.URL]; ok {
		mergeLDVideoInfo(r, ld)
		return
	}
	// A detail page's own JSON-LD sometimes keys itself off the canonical
	// URL rather than the exact href used on the listing page - if the page
	// carries exactly one VideoObject, it can only describe this page.
	if len(ldIndex) == 1 {
		for _, ld := range ldIndex {
			mergeLDVideoInfo(r, ld)
		}
	}
}

// parseGenericVideoItem extracts video data using common patterns
func parseGenericVideoItem(s *goquery.Selection, baseURL, sourceName, sourceDisplay string) model.VideoResult {
	link := resultLink(s)
	href := parser.ExtractAttr(link, "href")
	if href == "" {
		return model.VideoResult{}
	}
	resultURL := resolveSourceURL(baseURL, href)
	if !isValidVideoURL(resultURL) {
		return model.VideoResult{}
	}
	r := model.VideoResult{URL: resultURL, Title: resultTitle(s, link)}
	img := s.Find("img").First()
	r.Thumbnail = resultThumbnail(s, img, baseURL)

	// Find preview URL - common data attributes for video preview/rollover.
	// "data-preview-custom" is specifically used by PornHat.
	previewAttrs := []string{
		"data-mediabook", "data-preview", "data-video-preview", "data-rollover",
		"data-preview-url", "data-gif", "data-webm", "data-mp4",
		"data-thumb-url", "data-trailer", "data-teaser",
		"data-preview-custom", "data-preview-src", "data-preview-video", "data-trailer-url",
	}
	r.PreviewURL = resultPreview(s, img, link, baseURL, previewAttrs)

	r.Duration, r.DurationSeconds = resultDuration(s)
	r.Views, r.ViewsCount = resultViews(s)
	r.Rating = resultRating(s)
	r.Quality = parser.ExtractQuality(s)
	r.Tags = extractTags(s)
	r.Performer = extractPerformer(s)
	r.Published = extractPublished(s)
	r.Source, r.SourceDisplay = sourceName, sourceDisplay
	r.ID = GenerateResultID(r.URL, sourceName)
	return r
}

func resultLink(card *goquery.Selection) *goquery.Selection {
	if card.Is("a") {
		return card
	}
	return card.Find("a").First()
}

func resultTitle(card, link *goquery.Selection) string {
	if title := parser.ExtractAttr(link, "title"); title != "" {
		return title
	}
	for _, selector := range []string{"img", ".title, .name, .video-title, a.video-title, h4, h3", "span > em", "strong span, strong em"} {
		candidate := card.Find(selector).First()
		if selector == "img" {
			if title := parser.ExtractAttr(candidate, "alt"); title != "" {
				return title
			}
		} else if title := parser.CleanText(candidate.Text()); title != "" {
			return title
		}
	}
	return parser.CleanText(link.Text())
}

func firstSrcset(source string) string {
	if source == "" {
		return ""
	}
	value := strings.TrimSpace(strings.Split(source, ",")[0])
	if fields := strings.Fields(value); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

func resultThumbnail(card, image *goquery.Selection, baseURL string) string {
	thumbnail := parser.ExtractAttr(image, "data-src", "data-original-src", "data-lazy-src", "data-original", "data-bestthumb", "data-thumb", "data-poster", "src")
	if thumbnail == "" {
		thumbnail = firstSrcset(parser.ExtractAttr(image, "data-srcset", "srcset"))
	}
	if thumbnail == "" {
		thumbnail = parser.ExtractAttr(card.Find("video").First(), "poster")
	}
	if thumbnail == "" {
		pictureSource := card.Find("picture source").First()
		thumbnail = parser.ExtractAttr(pictureSource, "data-src", "src")
		if thumbnail == "" {
			thumbnail = firstSrcset(parser.ExtractAttr(pictureSource, "data-srcset", "srcset"))
		}
	}
	return resolveSourceURL(baseURL, thumbnail)
}

func resultPreview(card, image, link *goquery.Selection, baseURL string, attrs []string) string {
	for _, candidate := range []*goquery.Selection{card, image, link} {
		if preview := extractPreviewAttribute(candidate, baseURL, attrs); preview != "" {
			return preview
		}
	}
	video := card.Find("video").First()
	if preview := extractPreviewAttribute(video, baseURL, attrs); preview != "" {
		return preview
	}
	return resolveSourceURL(baseURL, parser.ExtractAttr(video.Find("source").First(), "data-src", "data-preview-src"))
}

func extractPreviewAttribute(selection *goquery.Selection, baseURL string, attrs []string) string {
	for _, attr := range attrs {
		if preview := parser.ExtractAttr(selection, attr); preview != "" {
			return resolveSourceURL(baseURL, preview)
		}
	}
	return ""
}

func resultDuration(card *goquery.Selection) (string, int) {
	selectors := []string{
		// Generic common patterns
		".duration", ".dur", ".time", ".length", ".video-duration",
		"var.duration", "span.duration", ".video_duration", ".video__time",
		".thumb__time", ".thumb-time", ".thumb-duration", ".video-time",
		"time", ".meta-duration", ".card-duration",
		// TNAFlix: "thumb-icon video-duration"
		".thumb-icon.video-duration",
		// PornTrex / PornHat / similar platforms
		".item-time", ".time-badge", ".card-time",
		// Live source markup: DrTuber, FlyFLV, PornTrex, and PornOne.
		".time_thumb", ".movieTime", ".durations", ".durlabel",
		".video__duration", ".vid-duration", ".label-duration",
		// 4tube / Fux / PornerBros (share a codebase)
		"var.time", "var.thumb_time", "strong.time", ".thumb_time",
		// AnyPorn / generic tube sites
		".movie-duration", ".clip-time", ".playtime",
		"span.time", "span.length", "div.time", "div.duration",
		// data attribute as element
		"[data-duration]", "[data-seconds]",
	}
	for _, sel := range selectors {
		if d := card.Find(sel).First(); d.Length() > 0 {
			// Try data attributes first (used by some sites)
			durText := parser.ExtractAttr(d, "data-content", "data-duration", "data-seconds")
			if durText == "" {
				durText = parser.CleanText(d.Text())
			}
			if durText != "" {
				return parser.ParseDuration(durText)
			}
		}
	}
	// PornHat stores duration, upload date, and views in separate metadata
	// items; only the item without an eye icon or date label is a duration.
	if duration, seconds := durationFromMetadata(card); seconds > 0 {
		return duration, seconds
	}
	for _, attr := range []string{"data-duration", "data-seconds", "data-length"} {
		if duration, seconds := parser.ParseDuration(parser.ExtractAttr(card, attr)); seconds > 0 {
			return duration, seconds
		}
	}
	return "", 0
}

func durationFromMetadata(card *goquery.Selection) (string, int) {
	var duration string
	var seconds int
	card.Find(".video-meta li").EachWithBreak(func(_ int, item *goquery.Selection) bool {
		text := parser.CleanText(item.Text())
		if text == "" || item.Find(".fa-eye").Length() > 0 || strings.Contains(strings.ToLower(text), "ago") {
			return true
		}
		if parsedDuration, parsedSeconds := parser.ParseDuration(text); parsedSeconds > 0 {
			duration, seconds = parsedDuration, parsedSeconds
			return false
		}
		return true
	})
	return duration, seconds
}

func resultViews(card *goquery.Selection) (string, int64) {
	selectors := []string{
		".views", ".view", ".cnt", "span.views", ".video-views",
		".video__views", ".thumb__views", ".meta-views", ".stats",
		".view-count", ".viewCount", ".video-count", ".added-views",
		// Live source markup: Tube8/YouPorn and PornTrex.
		".info-views", ".viewsthumb",
	}
	for _, sel := range selectors {
		if v := card.Find(sel).First(); v.Length() > 0 {
			viewsText := parser.CleanText(v.Text())
			if viewsText != "" {
				return parser.ParseViews(viewsText)
			}
		}
	}
	// PornHat puts view totals in the list item marked by an eye icon, beside
	// a separate duration and upload-date item in the same metadata list.
	var views string
	var count int64
	card.Find(".video-meta li").EachWithBreak(func(_ int, item *goquery.Selection) bool {
		if item.Find(".fa-eye").Length() == 0 {
			return true
		}
		views, count = parser.ParseViews(parser.CleanText(item.Text()))
		return false
	})
	return views, count
}

func resultRating(card *goquery.Selection) float64 {
	selectors := []string{".rating", ".rate", ".video-rating", ".thumb__rating", ".score", ".likes", ".percent"}
	for _, sel := range selectors {
		if rt := card.Find(sel).First(); rt.Length() > 0 {
			ratingText := parser.CleanText(rt.Text())
			if ratingText != "" {
				_, rating := parser.ParseRating(ratingText)
				if rating > 0 {
					return rating
				}
			}
		}
	}
	return 0
}

// extractTags extracts tags/categories from video card elements
func extractTags(s *goquery.Selection) []string {
	var tags []string
	seen := make(map[string]bool)

	addTag := func(tag string) {
		tag = strings.TrimSpace(strings.ToLower(tag))
		if tag != "" && len(tag) > 1 && len(tag) < 50 && !seen[tag] {
			seen[tag] = true
			tags = append(tags, tag)
		}
	}

	// Common tag selectors
	tagSelectors := []string{
		".tags a", ".tag a", ".categories a", ".category a",
		"a.tag", "a.category", ".video-tags a", ".video-categories a",
		".thumb-tags a", ".card-tags a", "[data-tags]", ".keywords a",
		".labels a", ".label", ".badge", ".chip",
	}

	for _, sel := range tagSelectors {
		s.Find(sel).Each(func(i int, el *goquery.Selection) {
			text := parser.CleanText(el.Text())
			addTag(text)
		})
	}

	// Check data attributes for tags
	if dataTags, exists := s.Attr("data-tags"); exists {
		for _, tag := range strings.Split(dataTags, ",") {
			addTag(tag)
		}
	}

	// Check for category data attribute
	if dataCat, exists := s.Attr("data-category"); exists {
		addTag(dataCat)
	}
	if dataCats, exists := s.Attr("data-categories"); exists {
		for _, cat := range strings.Split(dataCats, ",") {
			addTag(cat)
		}
	}

	return tags
}

// extractPerformer extracts performer/model name from video card
func extractPerformer(s *goquery.Selection) string {
	// Common performer selectors
	performerSelectors := []string{
		".pornstar", ".model", ".performer", ".actor", ".actress",
		".uploader", ".author", ".channel", ".studio",
		"a.pornstar", "a.model", ".video-pornstar", ".video-model",
		"[data-pornstar]", "[data-model]", "[data-performer]",
	}

	for _, sel := range performerSelectors {
		if el := s.Find(sel).First(); el.Length() > 0 {
			text := parser.CleanText(el.Text())
			if text != "" {
				return text
			}
		}
	}

	// Check data attributes
	if performer, exists := s.Attr("data-pornstar"); exists && performer != "" {
		return performer
	}
	if performer, exists := s.Attr("data-model"); exists && performer != "" {
		return performer
	}

	return ""
}

// extractPublished looks for a publish/upload date on a video card using
// common selectors and data attributes. Best-effort: returns the zero
// time.Time when no recognizable date is found.
func extractPublished(s *goquery.Selection) time.Time {
	dateSelectors := []string{
		"time[datetime]", ".date", ".added", ".added-date", ".upload-date",
		".video-date", ".publish-date", ".added_at", ".video-added",
	}
	for _, sel := range dateSelectors {
		d := s.Find(sel).First()
		if d.Length() == 0 {
			continue
		}
		dateText := parser.ExtractAttr(d, "datetime", "data-date")
		if dateText == "" {
			dateText = parser.CleanText(d.Text())
		}
		if t := parsePublishedDate(dateText); !t.IsZero() {
			return t
		}
	}

	for _, attr := range []string{"data-upload-date", "data-added", "data-date", "data-published"} {
		if v := parser.ExtractAttr(s, attr); v != "" {
			if t := parsePublishedDate(v); !t.IsZero() {
				return t
			}
		}
	}

	return time.Time{}
}

// publishedDateLayouts are the date/time formats attempted by
// parsePublishedDate, in order of preference.
var publishedDateLayouts = []string{
	time.RFC3339,
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02",
	"01/02/2006",
	"January 2, 2006",
	"Jan 2, 2006",
	"2 January 2006",
}

// parsePublishedDate attempts to parse a free-form date string against a
// list of common layouts. Best-effort: returns the zero time.Time on
// failure rather than an error, since callers treat this as optional data.
func parsePublishedDate(text string) time.Time {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}
	}
	for _, layout := range publishedDateLayouts {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// iso8601DurationRe matches schema.org/ISO 8601 durations of the form
// "PT1H2M3S" (hours/minutes/seconds, all optional).
var iso8601DurationRe = regexp.MustCompile(`^PT(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?$`)

// parseISO8601Duration converts an ISO 8601 duration string into seconds.
// Returns 0 for empty or unrecognized input.
func parseISO8601Duration(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	m := iso8601DurationRe.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	hours, _ := strconv.Atoi(m[1])
	minutes, _ := strconv.Atoi(m[2])
	seconds, _ := strconv.Atoi(m[3])
	return hours*3600 + minutes*60 + seconds
}

// ldVideoInfo holds the best-effort fields extracted from a single
// schema.org VideoObject JSON-LD node.
type ldVideoInfo struct {
	description string
	thumbnail   string
	uploadDate  time.Time
	duration    int
	tags        []string
	performer   string
	rating      float64
	viewCount   int64
}

// parseJSONLDVideos scans every `<script type="application/ld+json">` block
// in the document for schema.org VideoObject data (directly, wrapped in an
// ItemList, or under "@graph") and returns a map keyed by the video's
// absolute URL. Best-effort: sites that don't emit JSON-LD simply yield an
// empty map, never an error.
func parseJSONLDVideos(doc *goquery.Document, baseURL string) map[string]ldVideoInfo {
	out := make(map[string]ldVideoInfo)
	doc.Find(`script[type="application/ld+json"]`).Each(func(i int, sel *goquery.Selection) {
		raw := strings.TrimSpace(sel.Text())
		if raw == "" {
			return
		}
		for _, node := range decodeLDNodes([]byte(raw)) {
			collectLDVideoObjects(node, baseURL, out)
		}
	})
	return out
}

// decodeLDNodes normalizes a JSON-LD script's contents into a flat list of
// top-level nodes, handling a bare object, an array of objects, and the
// "@graph" wrapper form. Malformed JSON yields an empty (non-nil-panicking)
// result rather than an error.
func decodeLDNodes(data []byte) []map[string]interface{} {
	var single map[string]interface{}
	if err := json.Unmarshal(data, &single); err == nil {
		if graph, ok := single["@graph"].([]interface{}); ok {
			var nodes []map[string]interface{}
			for _, g := range graph {
				if m, ok := g.(map[string]interface{}); ok {
					nodes = append(nodes, m)
				}
			}
			return nodes
		}
		return []map[string]interface{}{single}
	}

	var list []map[string]interface{}
	if err := json.Unmarshal(data, &list); err == nil {
		return list
	}

	return nil
}

// collectLDVideoObjects walks a decoded JSON-LD node, recursing into
// ItemList/itemListElement wrappers, and records any VideoObject found into
// out, keyed by every URL-like field it exposes (contentUrl, embedUrl, url,
// @id) so callers can match against whatever URL form they built.
func collectLDVideoObjects(node map[string]interface{}, baseURL string, out map[string]ldVideoInfo) {
	if node == nil {
		return
	}
	if nodeType(node) == "ItemList" {
		collectLDItemList(node, baseURL, out)
		return
	}
	if nodeType(node) != "VideoObject" {
		return
	}
	info := decodeLDVideoInfo(node)
	indexLDVideoURLs(node, baseURL, info, out)
}

func nodeType(node map[string]interface{}) string {
	typeName, _ := node["@type"].(string)
	return typeName
}

func collectLDItemList(node map[string]interface{}, baseURL string, out map[string]ldVideoInfo) {
	elements, _ := node["itemListElement"].([]interface{})
	for _, element := range elements {
		entry, ok := element.(map[string]interface{})
		if !ok {
			continue
		}
		if item, ok := entry["item"].(map[string]interface{}); ok {
			collectLDVideoObjects(item, baseURL, out)
			continue
		}
		collectLDVideoObjects(entry, baseURL, out)
	}
}

func decodeLDVideoInfo(node map[string]interface{}) ldVideoInfo {
	info := ldVideoInfo{}
	info.description, _ = node["description"].(string)
	info.thumbnail = ldFirstString(node["thumbnailUrl"])
	if uploadDate, ok := node["uploadDate"].(string); ok {
		info.uploadDate = parsePublishedDate(uploadDate)
	}
	if duration, ok := node["duration"].(string); ok {
		info.duration = parseISO8601Duration(duration)
	}
	info.tags = ldStringList(node["keywords"])
	if len(info.tags) == 0 {
		info.tags = ldStringList(node["genre"])
	}
	info.performer = ldActorName(node["actor"])
	if rating, ok := node["aggregateRating"].(map[string]interface{}); ok {
		info.rating = ldFloat(rating["ratingValue"])
	}
	info.viewCount = ldInteractionCount(node["interactionCount"])
	return info
}

func indexLDVideoURLs(node map[string]interface{}, baseURL string, info ldVideoInfo, out map[string]ldVideoInfo) {
	for _, key := range []string{"contentUrl", "embedUrl", "url", "@id"} {
		v, _ := node[key].(string)
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		out[parser.MakeAbsoluteURL(v, baseURL)] = info
	}
}

// mergeLDVideoInfo fills any still-empty fields on r from ld. Never
// overwrites a value already extracted from the HTML card.
func mergeLDVideoInfo(r *model.VideoResult, ld ldVideoInfo) {
	if r.Description == "" {
		r.Description = ld.description
	}
	if r.Thumbnail == "" && ld.thumbnail != "" {
		r.Thumbnail = ld.thumbnail
	}
	if r.Published.IsZero() && !ld.uploadDate.IsZero() {
		r.Published = ld.uploadDate
	}
	if r.DurationSeconds == 0 && ld.duration > 0 {
		r.DurationSeconds = ld.duration
		r.Duration = formatDuration(ld.duration)
	}
	if len(r.Tags) == 0 && len(ld.tags) > 0 {
		r.Tags = ld.tags
	}
	if r.Performer == "" && ld.performer != "" {
		r.Performer = ld.performer
	}
	if r.Rating == 0 && ld.rating > 0 {
		r.Rating = ld.rating
	}
	if r.ViewsCount == 0 && ld.viewCount > 0 {
		r.ViewsCount = ld.viewCount
		r.Views = formatViewCount(int(ld.viewCount))
	}
}

// ldFirstString returns the first non-empty string from a JSON-LD field
// that may be either a bare string or an array of strings.
func ldFirstString(v interface{}) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case []interface{}:
		for _, item := range val {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// ldStringList normalizes a JSON-LD field that may be a comma-separated
// string or an array of strings into a lowercase string slice.
func ldStringList(v interface{}) []string {
	var out []string
	switch val := v.(type) {
	case string:
		for _, part := range strings.Split(val, ",") {
			part = strings.TrimSpace(strings.ToLower(part))
			if part != "" {
				out = append(out, part)
			}
		}
	case []interface{}:
		for _, item := range val {
			if s, ok := item.(string); ok {
				s = strings.TrimSpace(strings.ToLower(s))
				if s != "" {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// ldFloat coerces a JSON-LD numeric field (which may be encoded as either
// a JSON number or a string) into a float64.
func ldFloat(v interface{}) float64 {
	switch val := v.(type) {
	case float64:
		return val
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return f
		}
	}
	return 0
}

// ldActorName extracts a performer name from a JSON-LD "actor" field, which
// may be a Person object, an array of Person objects, or a bare string.
func ldActorName(v interface{}) string {
	switch val := v.(type) {
	case map[string]interface{}:
		if name, ok := val["name"].(string); ok {
			return strings.TrimSpace(name)
		}
	case []interface{}:
		for _, item := range val {
			if m, ok := item.(map[string]interface{}); ok {
				if name, ok := m["name"].(string); ok && strings.TrimSpace(name) != "" {
					return strings.TrimSpace(name)
				}
			}
		}
	case string:
		return strings.TrimSpace(val)
	}
	return ""
}

// ldInteractionCount extracts a view/interaction count from a JSON-LD
// "interactionCount" field, which may be a bare number, a string (plain or
// in the "https://schema.org/WatchAction/1234" form), or a nested
// InteractionCounter object exposing "userInteractionCount".
func ldInteractionCount(v interface{}) int64 {
	switch val := v.(type) {
	case float64:
		return int64(val)
	case string:
		parts := strings.Split(val, "/")
		last := strings.TrimSpace(parts[len(parts)-1])
		if n, err := strconv.ParseInt(last, 10, 64); err == nil {
			return n
		}
	case map[string]interface{}:
		return ldInteractionCount(val["userInteractionCount"])
	}
	return 0
}
