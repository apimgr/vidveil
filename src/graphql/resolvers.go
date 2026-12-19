// SPDX-License-Identifier: MIT
// GraphQL field resolvers are the only bridge to VidVeil read operations.
package graphql

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
)

type queryResolver struct{ handler *GraphQLHandler }

type searchArgs struct {
	Q             string
	Page          *int32
	Engines       *string
	ShowAi        *string
	PreviewFirst  *string
	Sort          *string
	Quality       *string
	MinQuality    *int32
	Duration      *string
	MinDuration   *int32
	Session       *string
	Nocache       *string
	Display       *string
	DisplayOffset *int32
}

type batchQueryInput struct {
	Q       string
	Page    *int32
	Engines *string
}

type batchSearchArgs struct{ Queries []batchQueryInput }

func (r *queryResolver) SearchVideos(ctx context.Context, args searchArgs) (*searchResolver, error) {
	result, err := r.read(ctx, "searchVideos", searchVideoValues(args))
	if err != nil {
		return nil, err
	}
	return decodeSearchResponse(result.value)
}

func searchVideoValues(args searchArgs) map[string]any {
	values := map[string]any{"q": args.Q}
	for name, value := range map[string]any{
		"page": args.Page, "engines": args.Engines, "show_ai": args.ShowAi,
		"preview_first": args.PreviewFirst, "sort": args.Sort, "quality": args.Quality,
		"min_quality": args.MinQuality, "duration": args.Duration, "min_duration": args.MinDuration,
		"session": args.Session, "nocache": args.Nocache, "display": args.Display,
		"display_offset": args.DisplayOffset,
	} {
		switch typed := value.(type) {
		case *int32:
			if typed != nil {
				values[name] = *typed
			}
		case *string:
			if typed != nil {
				values[name] = *typed
			}
		}
	}
	return values
}

func decodeSearchResponse(rawResponse string) (*searchResolver, error) {
	var response model.SearchResponse
	if err := json.Unmarshal([]byte(rawResponse), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Search response could not be decoded"}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(rawResponse), &envelope); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Search response fields could not be decoded"}
	}
	var optional map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Data, &optional); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Search response data could not be decoded"}
	}
	var hasBang, cached *bool
	if raw, exists := optional["has_bang"]; exists && string(raw) != "null" {
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Search bang status could not be decoded"}
		}
		hasBang = &value
	}
	if raw, exists := optional["cached"]; exists && string(raw) != "null" {
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Search cache status could not be decoded"}
		}
		cached = &value
	}
	return newSearchResolver(response.Data, hasBang, cached), nil
}

type searchFeedArgs struct {
	Q       string
	Page    *int32
	Engines *string
}

func (r *queryResolver) SearchRSSFeed(ctx context.Context, args searchFeedArgs) (string, error) {
	return r.readFeed(ctx, "searchRSSFeed", args)
}

func (r *queryResolver) SearchAtomFeed(ctx context.Context, args searchFeedArgs) (string, error) {
	return r.readFeed(ctx, "searchAtomFeed", args)
}

func (r *queryResolver) readFeed(ctx context.Context, name string, args searchFeedArgs) (string, error) {
	values := map[string]any{"q": args.Q}
	if args.Page != nil {
		values["page"] = *args.Page
	}
	if args.Engines != nil {
		values["engines"] = *args.Engines
	}
	result, err := r.read(ctx, name, values)
	if err != nil {
		return "", err
	}
	return result.value, nil
}

func (r *queryResolver) BatchSearch(ctx context.Context, args batchSearchArgs) ([]*batchSearchItemResolver, error) {
	if len(args.Queries) == 0 || len(args.Queries) > 5 {
		return nil, resolverError{code: "BAD_REQUEST", status: http.StatusBadRequest, message: "batch queries must contain between one and five items"}
	}
	queries := make([]map[string]any, 0, len(args.Queries))
	for _, item := range args.Queries {
		page := 1
		if item.Page != nil {
			page = int(*item.Page)
		}
		query := map[string]any{"q": item.Q, "page": page}
		if item.Engines != nil {
			query["engines"] = *item.Engines
		}
		queries = append(queries, query)
	}
	result, err := r.read(ctx, "searchBatch", map[string]any{"queries": queries})
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Batch search response could not be decoded"}
	}
	items := make([]*batchSearchItemResolver, 0, len(response.Data))
	for _, raw := range response.Data {
		var item struct {
			OK         bool            `json:"ok"`
			DataRaw    json.RawMessage `json:"data"`
			Pagination map[string]int  `json:"pagination"`
			Error      string          `json:"error"`
			Message    string          `json:"message"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Batch search item could not be decoded"}
		}
		var data model.SearchData
		if err := json.Unmarshal(item.DataRaw, &data); err != nil {
			return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Batch search item data could not be decoded"}
		}
		hasBang, cached, err := searchOptionalBooleans(item.DataRaw)
		if err != nil {
			return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Batch search item fields could not be decoded"}
		}
		items = append(items, &batchSearchItemResolver{ok: item.OK, data: newSearchResolver(data, hasBang, cached), pagination: integerEntries(item.Pagination), error: nonEmptyString(item.Error), message: nonEmptyString(item.Message)})
	}
	return items, nil
}

func (r *queryResolver) Bangs(ctx context.Context) ([]*bangResolver, error) {
	result, err := r.read(ctx, "bangs", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []engine.BangInfo `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Bangs response could not be decoded"}
	}
	items := make([]*bangResolver, 0, len(response.Data))
	for _, item := range response.Data {
		items = append(items, newBangResolver(item))
	}
	return items, nil
}

type autocompleteArgs struct{ Q string }

func (r *queryResolver) AutocompleteBangs(ctx context.Context, args autocompleteArgs) (*autocompleteResolver, error) {
	result, err := r.read(ctx, "autocompleteBangs", map[string]any{"q": args.Q})
	if err != nil {
		return nil, err
	}
	var response apiroute.AutocompleteResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Autocomplete response could not be decoded"}
	}
	return &autocompleteResolver{data: response.Data}, nil
}

func (r *queryResolver) Engines(ctx context.Context) ([]*engineResolver, error) {
	result, err := r.read(ctx, "engines", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []model.EngineInfo `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Engines response could not be decoded"}
	}
	items := make([]*engineResolver, 0, len(response.Data))
	for _, item := range response.Data {
		items = append(items, &engineResolver{info: item})
	}
	return items, nil
}

func (r *queryResolver) Health(ctx context.Context) (*healthResolver, error) {
	result, err := r.read(ctx, "health", nil)
	if err != nil {
		return nil, err
	}
	var response handler.HealthResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Health response could not be decoded"}
	}
	var maps struct {
		Checks map[string]string          `json:"checks"`
		Stats  map[string]json.RawMessage `json:"stats"`
	}
	if err := json.Unmarshal([]byte(result.value), &maps); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Health maps could not be decoded"}
	}
	var presence map[string]json.RawMessage
	if err := json.Unmarshal([]byte(result.value), &presence); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Health fields could not be decoded"}
	}
	checks := make([]healthCheckEntryResolver, 0, len(maps.Checks))
	checkNames := make([]string, 0, len(maps.Checks))
	for name := range maps.Checks {
		checkNames = append(checkNames, name)
	}
	sort.Strings(checkNames)
	for _, name := range checkNames {
		checks = append(checks, healthCheckEntryResolver{name: name, status: maps.Checks[name]})
	}
	statNames := make([]string, 0, len(maps.Stats))
	for name := range maps.Stats {
		statNames = append(statNames, name)
	}
	sort.Strings(statNames)
	stats := make([]healthStatEntryResolver, 0, len(statNames))
	for _, name := range statNames {
		value := strings.TrimSpace(string(maps.Stats[name]))
		parsed, parseErr := strconv.ParseUint(value, 10, 64)
		if parseErr != nil {
			return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: fmt.Sprintf("Health statistic %q is not a non-negative integer", name)}
		}
		stats = append(stats, healthStatEntryResolver{name: name, value: graphQLUInt64(parsed)})
	}
	var pendingRestart *bool
	if _, exists := presence["pending_restart"]; exists {
		pendingRestart = &response.PendingRestart
	}
	return &healthResolver{response: response, pendingRestart: pendingRestart, restartReason: optionalStringSlice(presence, "restart_reason", response.RestartReason), degradedReasons: optionalStringSlice(presence, "degraded_reasons", response.DegradedReasons), checks: checks, stats: stats}, nil
}

func (r *queryResolver) EngineHealth(ctx context.Context) ([]*engineHealthResolver, error) {
	result, err := r.read(ctx, "engineHealth", nil)
	if err != nil {
		return nil, err
	}
	var response apiroute.EngineHealthResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Engine health response could not be decoded"}
	}
	items := make([]*engineHealthResolver, 0, len(response.Data))
	for _, item := range response.Data {
		info := model.EngineInfo{
			Name: item.Name, DisplayName: item.DisplayName, Enabled: item.Enabled,
			Available: item.Available, Features: item.Features, Tier: item.Tier,
			Privacy: model.EnginePrivacyScore{RequiresJS: item.Privacy.RequiresJS, SetsCookies: item.Privacy.SetsCookies, HasTracking: item.Privacy.HasTracking},
		}
		if item.Capabilities != nil {
			info.Capabilities = &model.EngineCapabilities{HasPreview: item.Capabilities.HasPreview, HasDownload: item.Capabilities.HasDownload, HasDuration: item.Capabilities.HasDuration, HasViews: item.Capabilities.HasViews}
		}
		items = append(items, &engineHealthResolver{engine: &engineResolver{info: info}, health: item.Health})
	}
	return items, nil
}

type engineDetailsArgs struct{ Name string }

func (r *queryResolver) EngineDetails(ctx context.Context, args engineDetailsArgs) (*engineResolver, error) {
	result, err := r.read(ctx, "engineDetails", map[string]any{"name": args.Name})
	if err != nil {
		return nil, err
	}
	var response struct {
		Data model.EngineInfo `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Engine details response could not be decoded"}
	}
	return &engineResolver{info: response.Data}, nil
}

func (r *queryResolver) ServerStats(ctx context.Context) (*serverStatsResolver, error) {
	result, err := r.read(ctx, "stats", nil)
	if err != nil {
		return nil, err
	}
	var response apiroute.StatsResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Stats response could not be decoded"}
	}
	return &serverStatsResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerVersion(ctx context.Context) (*serverVersionResolver, error) {
	result, err := r.read(ctx, "version", nil)
	if err != nil {
		return nil, err
	}
	var response apiroute.VersionResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Version response could not be decoded"}
	}
	return &serverVersionResolver{data: response.Data}, nil
}
func (r *queryResolver) HomepageData(ctx context.Context) (*homepageResolver, error) {
	result, err := r.read(ctx, "homepageData", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.HomepageData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Homepage response could not be decoded"}
	}
	return &homepageResolver{data: response.Data}, nil
}
func (r *queryResolver) APIRoot(ctx context.Context) (*autodiscoverResolver, error) {
	return r.readAutodiscover(ctx, "apiRoot")
}
func (r *queryResolver) Autodiscover(ctx context.Context) (*autodiscoverResolver, error) {
	return r.readAutodiscover(ctx, "autodiscover")
}
func (r *queryResolver) readAutodiscover(ctx context.Context, name string) (*autodiscoverResolver, error) {
	result, err := r.read(ctx, name, nil)
	if err != nil {
		return nil, err
	}
	var response apiroute.AutodiscoverResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Autodiscovery response could not be decoded"}
	}
	return &autodiscoverResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerAbout(ctx context.Context) (*serverAboutResolver, error) {
	result, err := r.read(ctx, "serverAbout", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.AboutData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "About response could not be decoded"}
	}
	return &serverAboutResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerPrivacy(ctx context.Context) (*serverPrivacyResolver, error) {
	result, err := r.read(ctx, "serverPrivacy", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.PrivacyData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Privacy response could not be decoded"}
	}
	return &serverPrivacyResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerDPO(ctx context.Context) (*serverDPOResolver, error) {
	result, err := r.read(ctx, "serverDpo", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data struct {
			Name       string  `json:"name"`
			Email      string  `json:"email"`
			PrivacyURL *string `json:"privacy_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "DPO response could not be decoded"}
	}
	return &serverDPOResolver{data: serverDPOData{Name: response.Data.Name, Email: response.Data.Email, PrivacyURL: response.Data.PrivacyURL}}, nil
}
func (r *queryResolver) ServerHelp(ctx context.Context) (*serverHelpResolver, error) {
	result, err := r.read(ctx, "serverHelp", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.ServerHelpData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Help response could not be decoded"}
	}
	return &serverHelpResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerHelpMCP(ctx context.Context) (*mcpHelpResolver, error) {
	result, err := r.read(ctx, "serverHelpMcp", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.MCPHelpData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "MCP help response could not be decoded"}
	}
	return &mcpHelpResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerTerms(ctx context.Context) (*serverTermsResolver, error) {
	result, err := r.read(ctx, "serverTerms", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.TermsData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Terms response could not be decoded"}
	}
	return &serverTermsResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerSecurity(ctx context.Context) (*serverSecurityResolver, error) {
	result, err := r.read(ctx, "serverSecurity", nil)
	if err != nil {
		return nil, err
	}
	var response apiroute.SecurityOverviewResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Security response could not be decoded"}
	}
	return &serverSecurityResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerSecurityPolicy(ctx context.Context) (*serverSecurityPolicyResolver, error) {
	result, err := r.read(ctx, "serverSecurityPolicy", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data apiroute.SecurityPolicyData `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Security policy response could not be decoded"}
	}
	return &serverSecurityPolicyResolver{data: response.Data}, nil
}
func (r *queryResolver) ServerSecurityThanks(ctx context.Context) (*serverSecurityThanksResolver, error) {
	result, err := r.read(ctx, "serverSecurityThanks", nil)
	if err != nil {
		return nil, err
	}
	var response apiroute.SecurityThanksResponse
	if err := json.Unmarshal([]byte(result.value), &response); err != nil {
		return nil, resolverError{code: "INVALID_RESPONSE", status: http.StatusBadGateway, message: "Security thanks response could not be decoded"}
	}
	return &serverSecurityThanksResolver{data: response.Data}, nil
}
func (r *queryResolver) read(ctx context.Context, name string, args map[string]any) (*jsonResolver, error) {
	request, _ := ctx.Value(requestContextKey{}).(*http.Request)
	operation := r.handler.readers[name]
	if request == nil || operation == nil {
		return nil, resolverError{code: "SERVICE_UNAVAILABLE", status: http.StatusServiceUnavailable, message: "Read operation is unavailable"}
	}
	value, err := operation(request, args)
	if err != nil {
		return nil, err
	}
	return &jsonResolver{value: value}, nil
}

type jsonResolver struct{ value string }

func (r *jsonResolver) JSON() string { return r.value }

type serverStatsResolver struct{ data apiroute.StatsData }

func (r *serverStatsResolver) EnginesEnabled() int32 { return int32(r.data.EnginesEnabled) }
func (r *serverStatsResolver) EnginesTotal() int32   { return int32(r.data.EnginesTotal) }

type serverVersionResolver struct{ data apiroute.VersionData }

func (r *serverVersionResolver) Version() string      { return r.data.Version }
func (r *serverVersionResolver) Commit() string       { return r.data.Commit }
func (r *serverVersionResolver) BuildDate() string    { return r.data.BuildDate }
func (r *serverVersionResolver) OfficialSite() string { return r.data.OfficialSite }

type serverAboutResolver struct{ data apiroute.AboutData }

func (r *serverAboutResolver) Title() string   { return r.data.Title }
func (r *serverAboutResolver) Content() string { return r.data.Content }
func (r *serverAboutResolver) Format() string  { return r.data.Format }

type serverTermsResolver struct{ data apiroute.TermsData }

func (r *serverTermsResolver) Title() string   { return r.data.Title }
func (r *serverTermsResolver) Content() string { return r.data.Content }
func (r *serverTermsResolver) Format() string  { return r.data.Format }

type serverDPOData struct {
	Name, Email string
	PrivacyURL  *string
}

type serverDPOResolver struct{ data serverDPOData }

func (r *serverDPOResolver) Name() string        { return r.data.Name }
func (r *serverDPOResolver) Email() string       { return r.data.Email }
func (r *serverDPOResolver) PrivacyURL() *string { return r.data.PrivacyURL }

type serverSecurityPolicyResolver struct{ data apiroute.SecurityPolicyData }

func (r *serverSecurityPolicyResolver) Policy() string { return r.data.Policy }

type autodiscoverResolver struct{ data apiroute.AutodiscoverData }

func (r *autodiscoverResolver) Name() string    { return r.data.Name }
func (r *autodiscoverResolver) Version() string { return r.data.Version }
func (r *autodiscoverResolver) API() []stringEntryResolver {
	keys := make([]string, 0, len(r.data.API))
	for key := range r.data.API {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]stringEntryResolver, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, stringEntryResolver{key: key, value: r.data.API[key]})
	}
	return entries
}
func (r *autodiscoverResolver) URLs() []string        { return r.data.URLs }
func (r *autodiscoverResolver) Onion() *string        { return nonEmptyString(r.data.Onion) }
func (r *autodiscoverResolver) I2P() *string          { return nonEmptyString(r.data.I2P) }
func (r *autodiscoverResolver) CLIMinVersion() string { return r.data.CLIMinVersion }
func (r *autodiscoverResolver) CLIVersions() []cliVersionEntryResolver {
	keys := make([]string, 0, len(r.data.CLIVersions))
	for key := range r.data.CLIVersions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]cliVersionEntryResolver, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, cliVersionEntryResolver{key: key, value: r.data.CLIVersions[key]})
	}
	return entries
}

type stringEntryResolver struct{ key, value string }

func (r stringEntryResolver) Key() string   { return r.key }
func (r stringEntryResolver) Value() string { return r.value }

type cliVersionEntryResolver struct {
	key   string
	value apiroute.CLIVersionData
}

func (r cliVersionEntryResolver) Key() string { return r.key }
func (r cliVersionEntryResolver) Value() *cliVersionResolver {
	return &cliVersionResolver{data: r.value}
}

type cliVersionResolver struct{ data apiroute.CLIVersionData }

func (r *cliVersionResolver) Version() string { return r.data.Version }
func (r *cliVersionResolver) Sha256() string  { return r.data.SHA256 }

type mcpHelpResolver struct{ data apiroute.MCPHelpData }

func (r *mcpHelpResolver) Enabled() bool          { return r.data.Enabled }
func (r *mcpHelpResolver) URL() string            { return r.data.URL }
func (r *mcpHelpResolver) Aliases() []string      { return r.data.Aliases }
func (r *mcpHelpResolver) Auth() *mcpAuthResolver { return &mcpAuthResolver{data: r.data.Auth} }
func (r *mcpHelpResolver) Tools() []*mcpToolResolver {
	items := make([]*mcpToolResolver, 0, len(r.data.Tools))
	for _, item := range r.data.Tools {
		items = append(items, &mcpToolResolver{data: item})
	}
	return items
}
func (r *mcpHelpResolver) Project() string { return r.data.Project }

type mcpAuthResolver struct{ data apiroute.MCPAuthData }

func (r *mcpAuthResolver) Scheme() string { return r.data.Scheme }

type mcpToolResolver struct{ data apiroute.MCPToolData }

func (r *mcpToolResolver) Name() string        { return r.data.Name }
func (r *mcpToolResolver) Description() string { return r.data.Description }

type serverPrivacyResolver struct{ data apiroute.PrivacyData }

func (r *serverPrivacyResolver) PolicyVersion() string { return r.data.PolicyVersion }
func (r *serverPrivacyResolver) LastUpdated() string   { return r.data.LastUpdated }
func (r *serverPrivacyResolver) Summary() *privacySummaryResolver {
	return &privacySummaryResolver{data: r.data.Summary}
}
func (r *serverPrivacyResolver) DataCollection() *privacyCollectionResolver {
	return &privacyCollectionResolver{data: r.data.DataCollection}
}
func (r *serverPrivacyResolver) ClientSideStorage() []string { return r.data.ClientSideStorage }
func (r *serverPrivacyResolver) ServerSideStorage() []string { return r.data.ServerSideStorage }
func (r *serverPrivacyResolver) CookiesUsed() []string       { return r.data.CookiesUsed }
func (r *serverPrivacyResolver) ThumbnailProxy() bool        { return r.data.ThumbnailProxy }
func (r *serverPrivacyResolver) TorSupported() bool          { return r.data.TorSupported }
func (r *serverPrivacyResolver) ThirdPartySent() string      { return r.data.ThirdPartySent }

type privacySummaryResolver struct{ data apiroute.PrivacySummary }

func (r *privacySummaryResolver) DataStoredOnServer() bool { return r.data.DataStoredOnServer }
func (r *privacySummaryResolver) DataSold() bool           { return r.data.DataSold }
func (r *privacySummaryResolver) UserControl() bool        { return r.data.UserControl }

type privacyCollectionResolver struct{ data apiroute.PrivacyCollection }

func (r *privacyCollectionResolver) UserAccounts() bool       { return r.data.UserAccounts }
func (r *privacyCollectionResolver) BrowserFingerprint() bool { return r.data.BrowserFingerprint }
func (r *privacyCollectionResolver) UserProfiles() bool       { return r.data.UserProfiles }
func (r *privacyCollectionResolver) ThirdPartySharing() bool  { return r.data.ThirdPartySharing }
func (r *privacyCollectionResolver) DataSold() bool           { return r.data.DataSold }

type serverHelpResolver struct{ data apiroute.ServerHelpData }

func (r *serverHelpResolver) Title() string   { return r.data.Title }
func (r *serverHelpResolver) Content() string { return r.data.Content }
func (r *serverHelpResolver) Format() string  { return r.data.Format }
func (r *serverHelpResolver) Pages() []*helpPageResolver {
	pages := make([]*helpPageResolver, 0, len(r.data.Pages))
	for _, item := range r.data.Pages {
		pages = append(pages, &helpPageResolver{data: item})
	}
	return pages
}

type helpPageResolver struct{ data apiroute.HelpPageLink }

func (r *helpPageResolver) Title() string { return r.data.Title }
func (r *helpPageResolver) Path() string  { return r.data.Path }

type serverSecurityResolver struct{ data apiroute.SecurityOverviewData }

func (r *serverSecurityResolver) Contacts() []*securityContactResolver {
	contacts := make([]*securityContactResolver, 0, len(r.data.Contacts))
	for _, item := range r.data.Contacts {
		contacts = append(contacts, &securityContactResolver{data: item})
	}
	return contacts
}
func (r *serverSecurityResolver) Expires() string { return r.data.Expires }
func (r *serverSecurityResolver) Pgp() *securityPGPResolver {
	return &securityPGPResolver{data: r.data.PGP}
}
func (r *serverSecurityResolver) PolicyURL() string  { return r.data.PolicyURL }
func (r *serverSecurityResolver) ThanksURL() string  { return r.data.ThanksURL }
func (r *serverSecurityResolver) ReportURL() *string { return r.data.ReportURL }

type securityContactResolver struct{ data apiroute.SecurityContact }

func (r *securityContactResolver) Type() string  { return r.data.Type }
func (r *securityContactResolver) Value() string { return r.data.Value }

type securityPGPResolver struct{ data apiroute.SecurityPGP }

func (r *securityPGPResolver) Available() bool      { return r.data.Available }
func (r *securityPGPResolver) URL() *string         { return r.data.URL }
func (r *securityPGPResolver) Fingerprint() *string { return r.data.Fingerprint }

type serverSecurityThanksResolver struct{ data apiroute.SecurityThanksData }

func (r *serverSecurityThanksResolver) Entries() []*securityThanksEntryResolver {
	entries := make([]*securityThanksEntryResolver, 0, len(r.data.Entries))
	for _, item := range r.data.Entries {
		entries = append(entries, &securityThanksEntryResolver{data: item})
	}
	return entries
}

type securityThanksEntryResolver struct{ data apiroute.SecurityThanksEntry }

func (r *securityThanksEntryResolver) Credit() string   { return r.data.Credit }
func (r *securityThanksEntryResolver) Date() string     { return r.data.Date }
func (r *securityThanksEntryResolver) Severity() string { return r.data.Severity }

type homepageResolver struct{ data apiroute.HomepageData }

func (r *homepageResolver) Title() string         { return r.data.Title }
func (r *homepageResolver) Description() string   { return r.data.Description }
func (r *homepageResolver) LeadComponent() string { return r.data.LeadComponent }
func (r *homepageResolver) Badge() *homepageBadgeResolver {
	if r.data.Badge == nil {
		return nil
	}
	return &homepageBadgeResolver{data: *r.data.Badge}
}
func (r *homepageResolver) Actions() []*homepageActionResolver {
	items := make([]*homepageActionResolver, 0, len(r.data.Actions))
	for _, item := range r.data.Actions {
		items = append(items, &homepageActionResolver{data: item})
	}
	return items
}
func (r *homepageResolver) Stats() []*homepageStatResolver {
	items := make([]*homepageStatResolver, 0, len(r.data.Stats))
	for _, item := range r.data.Stats {
		items = append(items, &homepageStatResolver{data: item})
	}
	return items
}
func (r *homepageResolver) Sections() []*homepageSectionResolver {
	items := make([]*homepageSectionResolver, 0, len(r.data.Sections))
	for _, item := range r.data.Sections {
		items = append(items, &homepageSectionResolver{data: item})
	}
	return items
}

type homepageBadgeResolver struct{ data apiroute.HomepageBadge }

func (r *homepageBadgeResolver) Label() string  { return r.data.Label }
func (r *homepageBadgeResolver) Status() string { return r.data.Status }

type homepageActionResolver struct{ data apiroute.HomepageAction }

func (r *homepageActionResolver) ID() string    { return r.data.ID }
func (r *homepageActionResolver) Label() string { return r.data.Label }
func (r *homepageActionResolver) URL() string   { return r.data.URL }
func (r *homepageActionResolver) Primary() bool { return r.data.Primary }

type homepageStatResolver struct{ data apiroute.HomepageStat }

func (r *homepageStatResolver) ID() string    { return r.data.ID }
func (r *homepageStatResolver) Label() string { return r.data.Label }
func (r *homepageStatResolver) Value() string { return r.data.Value }

type homepageSectionResolver struct{ data apiroute.HomepageSection }

func (r *homepageSectionResolver) ID() string          { return r.data.ID }
func (r *homepageSectionResolver) Title() string       { return r.data.Title }
func (r *homepageSectionResolver) Description() string { return r.data.Description }
func (r *homepageSectionResolver) Component() *string {
	if r.data.Component == "" {
		return nil
	}
	return &r.data.Component
}
func (r *homepageSectionResolver) Items() []*homepageItemResolver {
	items := make([]*homepageItemResolver, 0, len(r.data.Items))
	for _, item := range r.data.Items {
		items = append(items, &homepageItemResolver{data: item})
	}
	return items
}

type homepageItemResolver struct{ data apiroute.HomepageItem }

func (r *homepageItemResolver) ID() string          { return r.data.ID }
func (r *homepageItemResolver) Label() string       { return r.data.Label }
func (r *homepageItemResolver) URL() *string        { return r.data.URL }
func (r *homepageItemResolver) Description() string { return r.data.Description }

type searchResolver struct {
	data    model.SearchData
	hasBang *bool
	cached  *bool
}

func newSearchResolver(data model.SearchData, hasBang, cached *bool) *searchResolver {
	return &searchResolver{data: data, hasBang: hasBang, cached: cached}
}
func (r *searchResolver) Query() string        { return r.data.Query }
func (r *searchResolver) SearchQuery() *string { return nonEmptyString(r.data.SearchQuery) }
func (r *searchResolver) Results() []*videoResolver {
	results := make([]*videoResolver, 0, len(r.data.Results))
	for _, item := range r.data.Results {
		results = append(results, &videoResolver{result: item})
	}
	return results
}
func (r *searchResolver) EnginesUsed() []string      { return r.data.EnginesUsed }
func (r *searchResolver) EnginesFailed() []string    { return r.data.EnginesFailed }
func (r *searchResolver) SearchTimeMs() graphQLInt64 { return graphQLInt64(r.data.SearchTimeMS) }
func (r *searchResolver) HasBang() *bool             { return r.hasBang }
func (r *searchResolver) BangEngines() *[]string     { return optionalStringSliceValue(r.data.BangEngines) }
func (r *searchResolver) Cached() *bool              { return r.cached }
func (r *searchResolver) EngineStats() []*searchEngineStatEntryResolver {
	names := make([]string, 0, len(r.data.EngineStats))
	for name := range r.data.EngineStats {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]*searchEngineStatEntryResolver, 0, len(names))
	for _, name := range names {
		entries = append(entries, &searchEngineStatEntryResolver{name: name, value: r.data.EngineStats[name]})
	}
	return entries
}
func (r *searchResolver) RelatedSearches() *[]string {
	return optionalStringSliceValue(r.data.RelatedSearches)
}
func (r *searchResolver) SpellSuggestion() *string { return nonEmptyString(r.data.SpellSuggestion) }
func (r *searchResolver) InvalidBang() *string     { return nonEmptyString(r.data.InvalidBang) }
func (r *searchResolver) Display() *searchDisplayResolver {
	if r.data.Display == nil {
		return nil
	}
	return &searchDisplayResolver{data: *r.data.Display}
}

func nonEmptyString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func searchOptionalBooleans(raw json.RawMessage) (*bool, *bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, nil, err
	}
	var hasBang, cached *bool
	for name, target := range map[string]**bool{"has_bang": &hasBang, "cached": &cached} {
		value, exists := fields[name]
		if !exists || string(value) == "null" {
			continue
		}
		var parsed bool
		if err := json.Unmarshal(value, &parsed); err != nil {
			return nil, nil, err
		}
		*target = &parsed
	}
	return hasBang, cached, nil
}

func integerEntries(values map[string]int) []integerEntryResolver {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]integerEntryResolver, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, integerEntryResolver{key: key, value: values[key]})
	}
	return entries
}

type integerEntryResolver struct {
	key   string
	value int
}

func (r integerEntryResolver) Key() string  { return r.key }
func (r integerEntryResolver) Value() int32 { return int32(r.value) }

type batchSearchItemResolver struct {
	ok         bool
	data       *searchResolver
	pagination []integerEntryResolver
	error      *string
	message    *string
}

func (r *batchSearchItemResolver) Ok() bool                           { return r.ok }
func (r *batchSearchItemResolver) Data() *searchResolver              { return r.data }
func (r *batchSearchItemResolver) Pagination() []integerEntryResolver { return r.pagination }
func (r *batchSearchItemResolver) Error() *string                     { return r.error }
func (r *batchSearchItemResolver) Message() *string                   { return r.message }

func optionalStringSliceValue(value []string) *[]string {
	if value == nil {
		return nil
	}
	return &value
}

type searchEngineStatEntryResolver struct {
	name  string
	value model.EngineStatInfo
}

func (r *searchEngineStatEntryResolver) Key() string { return r.name }
func (r *searchEngineStatEntryResolver) Value() *searchEngineStatResolver {
	return &searchEngineStatResolver{data: r.value}
}

type searchEngineStatResolver struct{ data model.EngineStatInfo }

func (r *searchEngineStatResolver) ResponseTimeMs() graphQLInt64 {
	return graphQLInt64(r.data.ResponseTimeMS)
}
func (r *searchEngineStatResolver) ResultCount() int32 { return int32(r.data.ResultCount) }
func (r *searchEngineStatResolver) Error() *string     { return nonEmptyString(r.data.Error) }

type searchDisplayResolver struct{ data model.SearchDisplay }

func (r *searchDisplayResolver) SearchTime() string           { return r.data.SearchTime }
func (r *searchDisplayResolver) ResultCount() int32           { return int32(r.data.ResultCount) }
func (r *searchDisplayResolver) ResultCountText() string      { return r.data.ResultCountText }
func (r *searchDisplayResolver) ResultCountFormats() []string { return r.data.ResultCountFormats }

type videoResolver struct{ result model.VideoResult }

func (r *videoResolver) ID() string               { return r.result.ID }
func (r *videoResolver) Title() string            { return r.result.Title }
func (r *videoResolver) URL() string              { return r.result.URL }
func (r *videoResolver) Thumbnail() string        { return r.result.Thumbnail }
func (r *videoResolver) PreviewURL() *string      { return nonEmptyString(r.result.PreviewURL) }
func (r *videoResolver) DownloadURL() *string     { return nonEmptyString(r.result.DownloadURL) }
func (r *videoResolver) Duration() string         { return r.result.Duration }
func (r *videoResolver) DurationSeconds() int32   { return int32(r.result.DurationSeconds) }
func (r *videoResolver) Views() string            { return r.result.Views }
func (r *videoResolver) ViewsCount() graphQLInt64 { return graphQLInt64(r.result.ViewsCount) }
func (r *videoResolver) Rating() *float64 {
	if r.result.Rating == 0 {
		return nil
	}
	return &r.result.Rating
}
func (r *videoResolver) Quality() *string      { return nonEmptyString(r.result.Quality) }
func (r *videoResolver) Source() string        { return r.result.Source }
func (r *videoResolver) SourceDisplay() string { return r.result.SourceDisplay }
func (r *videoResolver) Published() *string {
	if r.result.Published.IsZero() {
		return nil
	}
	value := r.result.Published.Format(time.RFC3339)
	return &value
}
func (r *videoResolver) Description() *string { return nonEmptyString(r.result.Description) }
func (r *videoResolver) Tags() *[]string      { return optionalStringSliceValue(r.result.Tags) }
func (r *videoResolver) Performer() *string   { return nonEmptyString(r.result.Performer) }

type bangResolver struct {
	BangValue, EngineNameValue, DisplayNameValue, ShortCodeValue string
}

func newBangResolver(item engine.BangInfo) *bangResolver {
	return &bangResolver{item.Bang, item.EngineName, item.DisplayName, item.ShortCode}
}
func (r *bangResolver) Bang() string        { return r.BangValue }
func (r *bangResolver) EngineName() string  { return r.EngineNameValue }
func (r *bangResolver) DisplayName() string { return r.DisplayNameValue }
func (r *bangResolver) ShortCode() string   { return r.ShortCodeValue }

type autocompleteResolver struct{ data apiroute.AutocompleteData }

func (r *autocompleteResolver) Suggestions() []*autocompleteSuggestionResolver {
	items := make([]*autocompleteSuggestionResolver, 0, len(r.data.Suggestions))
	for _, item := range r.data.Suggestions {
		items = append(items, &autocompleteSuggestionResolver{data: item})
	}
	return items
}
func (r *autocompleteResolver) Type() string     { return r.data.Type }
func (r *autocompleteResolver) Replace() *string { return nonEmptyString(r.data.Replace) }

type autocompleteSuggestionResolver struct {
	data apiroute.AutocompleteSuggestion
}

func (r *autocompleteSuggestionResolver) Term() string  { return r.data.Term }
func (r *autocompleteSuggestionResolver) Type() string  { return r.data.Type }
func (r *autocompleteSuggestionResolver) Bang() *string { return nonEmptyString(r.data.Bang) }
func (r *autocompleteSuggestionResolver) EngineName() *string {
	return nonEmptyString(r.data.EngineName)
}
func (r *autocompleteSuggestionResolver) DisplayName() *string {
	return nonEmptyString(r.data.DisplayName)
}
func (r *autocompleteSuggestionResolver) ShortCode() *string { return nonEmptyString(r.data.ShortCode) }

type engineResolver struct{ info model.EngineInfo }

func (r *engineResolver) Name() string        { return r.info.Name }
func (r *engineResolver) DisplayName() string { return r.info.DisplayName }
func (r *engineResolver) Enabled() bool       { return r.info.Enabled }
func (r *engineResolver) Available() bool     { return r.info.Available }
func (r *engineResolver) Tier() int32         { return int32(r.info.Tier) }
func (r *engineResolver) Features() []string  { return r.info.Features }
func (r *engineResolver) Capabilities() *engineCapabilitiesResolver {
	if r.info.Capabilities == nil {
		return nil
	}
	return &engineCapabilitiesResolver{data: *r.info.Capabilities}
}
func (r *engineResolver) Privacy() *enginePrivacyResolver {
	return &enginePrivacyResolver{data: r.info.Privacy}
}

type engineHealthResolver struct {
	engine *engineResolver
	health apiroute.EngineHealthData
}

func (r *engineHealthResolver) Name() string        { return r.engine.Name() }
func (r *engineHealthResolver) DisplayName() string { return r.engine.DisplayName() }
func (r *engineHealthResolver) Enabled() bool       { return r.engine.Enabled() }
func (r *engineHealthResolver) Available() bool     { return r.engine.Available() }
func (r *engineHealthResolver) Tier() int32         { return r.engine.Tier() }
func (r *engineHealthResolver) Features() []string  { return r.engine.Features() }
func (r *engineHealthResolver) Capabilities() *engineCapabilitiesResolver {
	return r.engine.Capabilities()
}
func (r *engineHealthResolver) Privacy() *enginePrivacyResolver { return r.engine.Privacy() }
func (r *engineHealthResolver) Health() *engineHealthDataResolver {
	return &engineHealthDataResolver{data: r.health}
}

type engineHealthDataResolver struct{ data apiroute.EngineHealthData }

func (r *engineHealthDataResolver) CircuitState() string   { return r.data.CircuitState }
func (r *engineHealthDataResolver) CircuitFailures() int32 { return int32(r.data.CircuitFailures) }
func (r *engineHealthDataResolver) LastFailureAt() string  { return r.data.LastFailureAt }
func (r *engineHealthDataResolver) TotalSuccesses() graphQLUInt64 {
	return graphQLUInt64(r.data.TotalSuccesses)
}
func (r *engineHealthDataResolver) TotalFailures() graphQLUInt64 {
	return graphQLUInt64(r.data.TotalFailures)
}
func (r *engineHealthDataResolver) LastSuccessAt() string    { return r.data.LastSuccessAt }
func (r *engineHealthDataResolver) AvgLatencyMs() int32      { return int32(r.data.AvgLatencyMS) }
func (r *engineHealthDataResolver) UptimePct() float64       { return r.data.UptimePct }
func (r *engineHealthDataResolver) RateLimitedUntil() string { return r.data.RateLimitedUntil }
func (r *engineHealthDataResolver) IsRateLimited() bool      { return r.data.IsRateLimited }

type engineCapabilitiesResolver struct{ data model.EngineCapabilities }

func (r *engineCapabilitiesResolver) HasPreview() bool  { return r.data.HasPreview }
func (r *engineCapabilitiesResolver) HasDownload() bool { return r.data.HasDownload }
func (r *engineCapabilitiesResolver) HasDuration() bool { return r.data.HasDuration }
func (r *engineCapabilitiesResolver) HasViews() bool    { return r.data.HasViews }

type enginePrivacyResolver struct{ data model.EnginePrivacyScore }

func (r *enginePrivacyResolver) RequiresJS() bool  { return r.data.RequiresJS }
func (r *enginePrivacyResolver) SetsCookies() bool { return r.data.SetsCookies }
func (r *enginePrivacyResolver) HasTracking() bool { return r.data.HasTracking }

type healthResolver struct {
	response        handler.HealthResponse
	pendingRestart  *bool
	restartReason   *[]string
	degradedReasons *[]string
	checks          []healthCheckEntryResolver
	stats           []healthStatEntryResolver
}

func (r *healthResolver) Project() *healthProjectResolver {
	return &healthProjectResolver{data: r.response.Project}
}
func (r *healthResolver) Status() string             { return r.response.Status }
func (r *healthResolver) PendingRestart() *bool      { return r.pendingRestart }
func (r *healthResolver) RestartReason() *[]string   { return r.restartReason }
func (r *healthResolver) DegradedReasons() *[]string { return r.degradedReasons }
func (r *healthResolver) Maintenance() *healthMaintenanceResolver {
	if r.response.Maintenance == nil {
		return nil
	}
	return &healthMaintenanceResolver{data: *r.response.Maintenance}
}
func (r *healthResolver) Version() string   { return r.response.Version }
func (r *healthResolver) GoVersion() string { return r.response.GoVersion }
func (r *healthResolver) Build() *healthBuildResolver {
	return &healthBuildResolver{data: r.response.Build}
}
func (r *healthResolver) Uptime() string     { return r.response.Uptime }
func (r *healthResolver) Mode() string       { return r.response.Mode }
func (r *healthResolver) DBType() string     { return r.response.DBType }
func (r *healthResolver) DBLocality() string { return r.response.DBLocality }
func (r *healthResolver) Timestamp() string  { return r.response.Timestamp }
func (r *healthResolver) Features() *healthFeaturesResolver {
	return &healthFeaturesResolver{data: r.response.Features}
}
func (r *healthResolver) Checks() []healthCheckEntryResolver { return r.checks }
func (r *healthResolver) Stats() []healthStatEntryResolver   { return r.stats }

func optionalStringSlice(presence map[string]json.RawMessage, name string, values []string) *[]string {
	if _, exists := presence[name]; !exists {
		return nil
	}
	if values == nil {
		values = []string{}
	}
	return &values
}

type healthProjectResolver struct{ data handler.ProjectInfo }

func (r *healthProjectResolver) Name() string        { return r.data.Name }
func (r *healthProjectResolver) Tagline() string     { return r.data.Tagline }
func (r *healthProjectResolver) Description() string { return r.data.Description }

type healthBuildResolver struct{ data handler.BuildInfo }

func (r *healthBuildResolver) Commit() string { return r.data.Commit }
func (r *healthBuildResolver) Date() string   { return r.data.Date }

type healthFeaturesResolver struct{ data handler.FeaturesInfo }

func (r *healthFeaturesResolver) Tor() *healthOverlayResolver {
	return &healthOverlayResolver{enabled: r.data.Tor.Enabled, running: r.data.Tor.Running, state: r.data.Tor.State, status: r.data.Tor.Status, hostname: r.data.Tor.Hostname}
}
func (r *healthFeaturesResolver) I2P() *healthI2PResolver {
	return &healthI2PResolver{enabled: r.data.I2P.Enabled, running: r.data.I2P.Running, state: r.data.I2P.State, status: r.data.I2P.Status, hostname: r.data.I2P.Hostname, provider: r.data.I2P.Provider}
}
func (r *healthFeaturesResolver) GeoIP() string { return r.data.GeoIP }
func (r *healthFeaturesResolver) Cache() *healthFallbackResolver {
	return &healthFallbackResolver{fallback: r.data.Cache.Fallback}
}
func (r *healthFeaturesResolver) Database() *healthFallbackResolver {
	if r.data.Database == nil {
		return nil
	}
	return &healthFallbackResolver{fallback: r.data.Database.Fallback}
}

type healthOverlayResolver struct {
	enabled, running        bool
	state, status, hostname string
}

func (r *healthOverlayResolver) Enabled() bool    { return r.enabled }
func (r *healthOverlayResolver) Running() bool    { return r.running }
func (r *healthOverlayResolver) State() string    { return r.state }
func (r *healthOverlayResolver) Status() string   { return r.status }
func (r *healthOverlayResolver) Hostname() string { return r.hostname }

type healthI2PResolver struct {
	enabled, running                  bool
	state, status, hostname, provider string
}

func (r *healthI2PResolver) Enabled() bool    { return r.enabled }
func (r *healthI2PResolver) Running() bool    { return r.running }
func (r *healthI2PResolver) State() string    { return r.state }
func (r *healthI2PResolver) Status() string   { return r.status }
func (r *healthI2PResolver) Hostname() string { return r.hostname }
func (r *healthI2PResolver) Provider() string { return r.provider }

type healthFallbackResolver struct{ fallback bool }

func (r *healthFallbackResolver) Fallback() bool { return r.fallback }

type healthCheckEntryResolver struct{ name, status string }

func (r healthCheckEntryResolver) Name() string    { return r.name }
func (r healthCheckEntryResolver) Status() string  { return r.status }
func (r healthCheckEntryResolver) Message() string { return "" }

type healthStatEntryResolver struct {
	name  string
	value graphQLUInt64
}

func (r healthStatEntryResolver) Name() string         { return r.name }
func (r healthStatEntryResolver) Value() graphQLUInt64 { return r.value }

type graphQLUInt64 uint64

func (graphQLUInt64) ImplementsGraphQLType(name string) bool { return name == "UInt64" }
func (*graphQLUInt64) UnmarshalGraphQL(any) error {
	return fmt.Errorf("UInt64 is an output-only scalar")
}

type graphQLInt64 int64

func (graphQLInt64) ImplementsGraphQLType(name string) bool { return name == "Int64" }
func (*graphQLInt64) UnmarshalGraphQL(any) error {
	return fmt.Errorf("Int64 is an output-only scalar")
}
func (value graphQLInt64) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatInt(int64(value), 10)), nil
}

type healthMaintenanceResolver struct{ data handler.HealthMaintenanceInfo }

func (r *healthMaintenanceResolver) Reason() string  { return r.data.Reason }
func (r *healthMaintenanceResolver) Message() string { return r.data.Message }
func (r *healthMaintenanceResolver) Since() string   { return r.data.Since.UTC().Format(time.RFC3339) }
func (r *healthMaintenanceResolver) SelfHealing() *healthSelfHealingResolver {
	return &healthSelfHealingResolver{data: r.data.SelfHealing}
}

type healthSelfHealingResolver struct{ data maintenance.SelfHealingStatus }

func (r *healthSelfHealingResolver) Enabled() bool   { return r.data.Enabled }
func (r *healthSelfHealingResolver) Exhausted() bool { return r.data.Exhausted }
func (r *healthSelfHealingResolver) Attempts() graphQLUInt64 {
	return graphQLUInt64(r.data.Attempts)
}
func (r *healthSelfHealingResolver) LastAttempt() *string {
	return healthTimeString(r.data.LastAttempt)
}
func (r *healthSelfHealingResolver) NextAttempt() *string {
	return healthTimeString(r.data.NextAttempt)
}

func healthTimeString(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339)
	return &formatted
}

type resolverError struct {
	code, message string
	status        int
}

func (e resolverError) Error() string { return e.message }
func (e resolverError) Extensions() map[string]any {
	status := e.status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	return map[string]any{"code": e.code, "status": status}
}
