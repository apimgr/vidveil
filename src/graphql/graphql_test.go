// SPDX-License-Identifier: MIT
package graphql

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
	sharedtheme "github.com/apimgr/vidveil/src/common/theme"
)

func TestHandleGETSupportsQueryVariablesAndOperationName(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	setHealthyGraphQLRead(h)
	values := url.Values{
		"query":         {"query First { health { status } } query Second { engines { name } }"},
		"variables":     {"{}"},
		"operationName": {"First"},
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?"+values.Encode(), nil)
	w := httptest.NewRecorder()
	h.HandleGraphQLRequest(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data, ok := response["data"].(map[string]any)
	if !ok || data["health"].(map[string]any)["status"] != "healthy" {
		t.Fatalf("response data = %#v, want only selected health operation", response["data"])
	}
}

func TestSanitizeGraphQLResponseRedactsPublicStrings(t *testing.T) {
	response := sanitizeGraphQLResponse(map[string]any{
		"data": map[string]any{
			"message": "upstream at 10.0.0.5 failed: /etc/vidveil/server.yml",
			"url":     "https://example.test/watch?token=secret&video=1",
		},
	}).(map[string]any)
	data := response["data"].(map[string]any)
	message := data["message"].(string)
	url := data["url"].(string)
	if strings.Contains(message, "10.0.0.5") || strings.Contains(message, "/etc/vidveil/server.yml") {
		t.Fatalf("GraphQL response leaked internal data: %q", message)
	}
	if strings.Contains(url, "token=secret") || !strings.Contains(url, "video=1") {
		t.Fatalf("GraphQL response URL was not sanitized: %q", url)
	}
}

func TestPublicCacheableGraphQLQuery(t *testing.T) {
	for _, tc := range []struct {
		name          string
		query         string
		operationName string
		want          bool
	}{
		{name: "version field", query: `{ serverVersion { version } }`, want: true},
		{name: "bang field", query: `{ bangs { bang } }`, want: true},
		{name: "bang autocomplete", query: `{ autocompleteBangs(q: "!ex") { type } }`, want: true},
		{name: "engines", query: `{ engines { name } }`, want: true},
		{name: "engine details", query: `{ engineDetails(name: "example") { name } }`, want: true},
		{name: "server stats", query: `{ serverStats { enginesEnabled } }`, want: true},
		{name: "alias", query: `{ build: serverVersion { version } }`, want: true},
		{name: "fragment", query: `query V { ...Version } fragment Version on Query { serverVersion { version } }`, want: true},
		{name: "inline fragment", query: `query V { ... on Query { serverVersion { version } } }`, want: true},
		{name: "mixed public and health", query: `{ serverVersion { version } health { status } }`},
		{name: "request-specific search", query: `{ searchVideos(q: "fox") { query } }`},
		{name: "mutation", query: `mutation { serverVersion { version } }`},
		{name: "invalid query", query: `{ serverVersion { version }`},
		{name: "operation selection", query: `query Public { serverVersion { version } } query Private { health { status } }`, operationName: "Public", want: true},
		{name: "missing operation name", query: `query Public { serverVersion { version } } query Private { health { status } }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := publicCacheableGraphQLQuery(tc.query, tc.operationName); got != tc.want {
				t.Fatalf("publicCacheableGraphQLQuery() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestGraphQLCacheHeadersRequireVisitorIdenticalGET(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("version", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"version":"1.0.0","commit":"abc1234","build_date":"2026-12-22","official_site":"https://example.test"}}`, nil
	})
	h.SetReadOperation("autocompleteBangs", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"type":"none","suggestions":[]}}`, nil
	})
	h.SetReadOperation("engines", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":[]}`, nil
	})
	h.SetReadOperation("engineDetails", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"name":"example"}}`, nil
	})
	h.SetReadOperation("stats", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"engines_enabled":1,"engines_total":1}}`, nil
	})
	setHealthyGraphQLRead(h)
	query := `{ serverVersion { version } }`
	for _, tc := range []struct {
		name      string
		method    string
		query     string
		authority string
		cookie    string
		want      string
	}{
		{name: "public GET", method: http.MethodGet, query: query, want: "public, max-age=30"},
		{name: "autocomplete GET", method: http.MethodGet, query: `{ autocompleteBangs(q: "!ex") { type } }`, want: "public, max-age=30"},
		{name: "engines GET", method: http.MethodGet, query: `{ engines { name } }`, want: "public, max-age=30"},
		{name: "engine details GET", method: http.MethodGet, query: `{ engineDetails(name: "example") { name } }`, want: "public, max-age=30"},
		{name: "stats GET", method: http.MethodGet, query: `{ serverStats { enginesEnabled } }`, want: "public, max-age=30"},
		{name: "POST", method: http.MethodPost, query: query, want: "no-store"},
		{name: "health GET", method: http.MethodGet, query: `{ health { status } }`, want: "no-store"},
		{name: "mixed GET", method: http.MethodGet, query: `{ serverVersion { version } health { status } }`, want: "no-store"},
		{name: "authorization", method: http.MethodGet, query: query, authority: "Bearer token", want: "no-store"},
		{name: "cookie", method: http.MethodGet, query: query, cookie: "lang=es", want: "no-store"},
		{name: "GraphQL errors", method: http.MethodGet, query: `{ serverVersion { missing } }`, want: "no-store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, "/api/v1/server/graphql", nil)
			if tc.method == http.MethodGet {
				request.URL.RawQuery = url.Values{"query": {tc.query}}.Encode()
			} else {
				body, err := json.Marshal(GraphQLRequest{Query: tc.query})
				if err != nil {
					t.Fatal(err)
				}
				request.Body = io.NopCloser(strings.NewReader(string(body)))
				request.Header.Set("Content-Type", "application/json")
			}
			if tc.authority != "" {
				request.Header.Set("Authorization", tc.authority)
			}
			if tc.cookie != "" {
				request.Header.Set("Cookie", tc.cookie)
			}
			response := httptest.NewRecorder()
			h.HandleGraphQLRequest(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GraphQL status = %d, want 200", response.Code)
			}
			if got := response.Header().Get("Cache-Control"); !strings.Contains(got, tc.want) {
				t.Fatalf("Cache-Control = %q, want to contain %q", got, tc.want)
			}
			if tc.want == "public, max-age=30" && !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "Accept-Language") {
				t.Fatalf("public response Vary = %#v, want Accept-Language", response.Header().Values("Vary"))
			}
		})
	}
}

func TestSearchBatchQueryDelegatesValidatedInputs(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("searchBatch", func(request *http.Request, args map[string]any) (string, error) {
		if request.Method != http.MethodPost {
			t.Errorf("captured method = %q, want POST from batch adapter", request.Method)
		}
		queries, ok := args["queries"].([]map[string]any)
		if !ok || len(queries) != 1 || queries[0]["q"] != "fox" || queries[0]["page"] != 1 {
			t.Errorf("batch args = %#v", args)
		}
		return `{"ok":true,"data":[{"ok":true,"data":{"query":"fox","results":[],"engines_used":[],"engines_failed":[],"search_time_ms":2},"pagination":{"page":1,"limit":20,"total":0,"pages":0}}]}`, nil
	})
	body, _ := json.Marshal(GraphQLRequest{
		Query:     `query Batch($queries: [BatchQueryInput!]!) { batchSearch(queries: $queries) { ok data { query searchTimeMs } pagination { key value } } }`,
		Variables: map[string]any{"queries": []map[string]any{{"q": "fox", "page": 1}}},
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(string(body)))
	w := httptest.NewRecorder()
	h.HandleGraphQLRequest(w, request)
	var response struct {
		Data struct {
			SearchBatch []struct {
				OK   bool `json:"ok"`
				Data struct {
					Query      string `json:"query"`
					SearchTime int64  `json:"searchTimeMs"`
				} `json:"data"`
				Pagination []struct {
					Key   string `json:"key"`
					Value int    `json:"value"`
				} `json:"pagination"`
			} `json:"batchSearch"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode batch result: %v", err)
	}
	if w.Code != http.StatusOK || len(response.Data.SearchBatch) != 1 || !response.Data.SearchBatch[0].OK || response.Data.SearchBatch[0].Data.Query != "fox" || response.Data.SearchBatch[0].Data.SearchTime != 2 || len(response.Data.SearchBatch[0].Pagination) != 4 {
		t.Fatalf("batch result = %d %s", w.Code, w.Body.String())
	}
}

func TestSearchVideosReturnsTypedRESTFields(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("searchVideos", func(_ *http.Request, args map[string]any) (string, error) {
		if args["q"] != "fox" {
			t.Errorf("search query = %#v, want fox", args["q"])
		}
		return `{"ok":true,"data":{"query":"fox","search_query":"fox video","results":[{"id":"v1","title":"Fox","url":"https://example.test/v1","thumbnail":"https://example.test/v1.jpg","preview_url":"https://example.test/v1-preview.jpg","download_url":"https://example.test/v1.mp4","duration":"3:00","duration_seconds":180,"views":"1K","views_count":4294967296,"rating":4.5,"quality":"1080p","source":"engine","source_display":"Engine","published":"2026-12-15T00:00:00Z","description":"A fox","tags":["fox"],"performer":"Performer"}],"engines_used":["engine"],"engines_failed":[],"search_time_ms":5000000000,"has_bang":false,"bang_engines":[],"cached":true,"engine_stats":{"engine":{"response_time_ms":5000000001,"result_count":1}} ,"related_searches":["foxes"],"spell_suggestion":"foxy","invalid_bang":"","display":{"search_time":"0.1s","result_count":1,"result_count_text":"1 result","result_count_formats":["one","other"]}} ,"pagination":{"page":1,"limit":20,"total":1,"pages":1}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"query Search($q: String!) { searchVideos(q: $q) { query searchQuery results { id title duration durationSeconds views viewsCount rating quality previewUrl downloadUrl published description tags performer } enginesUsed enginesFailed searchTimeMs hasBang cached engineStats { key value { responseTimeMs resultCount error } } relatedSearches spellSuggestion invalidBang display { searchTime resultCount resultCountText resultCountFormats } } }","variables":{"q":"fox"}}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Search struct {
				Query        string `json:"query"`
				SearchQuery  string `json:"searchQuery"`
				SearchTimeMS int64  `json:"searchTimeMs"`
				HasBang      bool   `json:"hasBang"`
				Cached       bool   `json:"cached"`
				Results      []struct {
					ID              string `json:"id"`
					Duration        string `json:"duration"`
					DurationSeconds int    `json:"durationSeconds"`
					Views           string `json:"views"`
					ViewsCount      int64  `json:"viewsCount"`
				} `json:"results"`
				Stats []struct {
					Key   string `json:"key"`
					Value struct {
						ResponseTimeMS int64 `json:"responseTimeMs"`
					} `json:"value"`
				} `json:"engineStats"`
			} `json:"searchVideos"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed search response: %v", err)
	}
	search := result.Data.Search
	if response.Code != http.StatusOK || search.Query != "fox" || search.SearchQuery != "fox video" || search.SearchTimeMS != 5000000000 || !search.Cached || search.HasBang || len(search.Results) != 1 || search.Results[0].ID != "v1" || search.Results[0].Duration != "3:00" || search.Results[0].DurationSeconds != 180 || search.Results[0].Views != "1K" || search.Results[0].ViewsCount != 4294967296 || len(search.Stats) != 1 || search.Stats[0].Key != "engine" || search.Stats[0].Value.ResponseTimeMS != 5000000001 {
		t.Fatalf("typed search response = %d %s", response.Code, response.Body.String())
	}
}

func TestServerStatsAndVersionReturnTypedData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("stats", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"engines_enabled":3,"engines_total":5}}`, nil
	})
	h.SetReadOperation("version", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"version":"1.2.3","commit":"abc1234","build_date":"2026-12-16","official_site":"https://x.scour.li"}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverStats { enginesEnabled enginesTotal } serverVersion { version commit buildDate officialSite } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Stats struct {
				Enabled int `json:"enginesEnabled"`
				Total   int `json:"enginesTotal"`
			} `json:"serverStats"`
			Version struct {
				Version      string `json:"version"`
				Commit       string `json:"commit"`
				BuildDate    string `json:"buildDate"`
				OfficialSite string `json:"officialSite"`
			} `json:"serverVersion"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed server data: %v", err)
	}
	if response.Code != http.StatusOK || result.Data.Stats.Enabled != 3 || result.Data.Stats.Total != 5 || result.Data.Version.Version != "1.2.3" || result.Data.Version.Commit != "abc1234" || result.Data.Version.BuildDate != "2026-12-16" || result.Data.Version.OfficialSite != "https://x.scour.li" {
		t.Fatalf("typed server data = %d %s", response.Code, response.Body.String())
	}
}

func TestHomepageReturnsTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("homepageData", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"title":"Find videos","description":"Search safely","badge":{"label":"Ready","status":"ok"},"lead_component":"search","actions":[{"id":"help","label":"Help","url":"/server/help","primary":true}],"stats":[{"id":"engines","label":"Engines","value":"12"}],"sections":[{"id":"discover","title":"Discover","description":"Browse","items":[{"id":"popular","label":"Popular","url":"/search?q=popular","description":"Popular searches"}]}]}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ homepageData { title description leadComponent badge { label status } actions { id label url primary } stats { id value } sections { id title items { id label url description } } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Homepage struct {
				Title         string `json:"title"`
				LeadComponent string `json:"leadComponent"`
				Badge         struct {
					Label  string `json:"label"`
					Status string `json:"status"`
				} `json:"badge"`
				Actions []struct {
					ID      string `json:"id"`
					Primary bool   `json:"primary"`
				} `json:"actions"`
				Sections []struct {
					ID    string `json:"id"`
					Items []struct {
						URL string `json:"url"`
					} `json:"items"`
				} `json:"sections"`
			} `json:"homepageData"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed homepage response: %v", err)
	}
	homepage := result.Data.Homepage
	if response.Code != http.StatusOK || homepage.Title != "Find videos" || homepage.LeadComponent != "search" || homepage.Badge.Label != "Ready" || homepage.Badge.Status != "ok" || len(homepage.Actions) != 1 || !homepage.Actions[0].Primary || len(homepage.Sections) != 1 || homepage.Sections[0].ID != "discover" || len(homepage.Sections[0].Items) != 1 || homepage.Sections[0].Items[0].URL != "/search?q=popular" {
		t.Fatalf("typed homepage response = %d %s", response.Code, response.Body.String())
	}
}

func TestServerDocumentsAndDPOUseTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("serverAbout", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"title":"About","content":"About content","format":"markdown"}}`, nil
	})
	h.SetReadOperation("serverTerms", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"title":"Terms","content":"Terms content","format":"markdown"}}`, nil
	})
	h.SetReadOperation("serverDpo", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"name":"Privacy Officer","email":"dpo@example.test","privacy_url":"https://example.test/server/privacy"}}`, nil
	})
	h.SetReadOperation("serverSecurityPolicy", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"policy":"Disclosure policy"}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverAbout { title content format } serverTerms { title content format } serverDPO { name email privacyUrl } serverSecurityPolicy { policy } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			About struct {
				Title string `json:"title"`
			} `json:"serverAbout"`
			Terms struct {
				Title string `json:"title"`
			} `json:"serverTerms"`
			DPO struct {
				Name       string `json:"name"`
				PrivacyURL string `json:"privacyUrl"`
			} `json:"serverDPO"`
			Policy struct {
				Policy string `json:"policy"`
			} `json:"serverSecurityPolicy"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed information response: %v", err)
	}
	if response.Code != http.StatusOK || result.Data.About.Title != "About" || result.Data.Terms.Title != "Terms" || result.Data.DPO.Name != "Privacy Officer" || result.Data.DPO.PrivacyURL != "https://example.test/server/privacy" || result.Data.Policy.Policy != "Disclosure policy" {
		t.Fatalf("typed information response = %d %s", response.Code, response.Body.String())
	}
}

func TestPrivacyHelpAndSecurityUseTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("serverPrivacy", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"policy_version":"1.0","last_updated":"2026-12-16","summary":{"data_stored_on_server":false,"data_sold":false,"user_control":true},"data_collection":{"user_accounts":false,"browser_fingerprint":false,"user_profiles":false,"third_party_sharing":false,"data_sold":false},"client_side_storage":["theme"],"server_side_storage":[],"cookies_used":["theme"],"thumbnail_proxy":true,"tor_supported":true,"third_party_sent":"search query"}}`, nil
	})
	h.SetReadOperation("serverHelp", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"title":"Help","content":"Help content","format":"markdown","pages":[{"title":"About","path":"/server/about"}]}}`, nil
	})
	h.SetReadOperation("serverSecurity", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"contacts":[{"type":"email","value":"security@example.test"}],"expires":"2027-12-16T00:00:00Z","pgp":{"available":false,"url":null,"fingerprint":null},"policy_url":"/server/security/policy","thanks_url":"/server/security/thanks","report_url":null}}`, nil
	})
	h.SetReadOperation("serverSecurityThanks", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"entries":[{"credit":"Researcher","date":"2026-12-15","severity":"low"}]}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverPrivacy { policyVersion summary { dataSold userControl } dataCollection { userAccounts } cookiesUsed } serverHelp { title pages { title path } } serverSecurity { contacts { type value } pgp { available url } policyUrl reportUrl } serverSecurityThanks { entries { credit date severity } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed information response: %v", err)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("typed information status = %d: %s", response.Code, response.Body.String())
	}
	data, ok := result["data"].(map[string]any)
	if !ok {
		t.Fatalf("typed information data = %#v", result)
	}
	privacy := data["serverPrivacy"].(map[string]any)
	if privacy["policyVersion"] != "1.0" || privacy["summary"].(map[string]any)["userControl"] != true {
		t.Fatalf("typed privacy result = %#v", privacy)
	}
	help := data["serverHelp"].(map[string]any)
	if help["title"] != "Help" || help["pages"].([]any)[0].(map[string]any)["path"] != "/server/about" {
		t.Fatalf("typed help result = %#v", help)
	}
	security := data["serverSecurity"].(map[string]any)
	if security["contacts"].([]any)[0].(map[string]any)["value"] != "security@example.test" || security["reportUrl"] != nil {
		t.Fatalf("typed security result = %#v", security)
	}
	thanks := data["serverSecurityThanks"].(map[string]any)
	if thanks["entries"].([]any)[0].(map[string]any)["credit"] != "Researcher" {
		t.Fatalf("typed security thanks result = %#v", thanks)
	}
}

func TestDiscoveryAndMCPHelpReturnTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	discovery := `{"ok":true,"data":{"name":"vidveil","version":"1.2.3","api":{"current_version":"v1"},"urls":["https://example.test"],"onion":"abc.onion","cli_min_version":"1.0.0","cli_versions":{"linux-amd64":{"version":"1.2.3","sha256":"abcd"}}}}`
	h.SetReadOperation("apiRoot", func(*http.Request, map[string]any) (string, error) { return discovery, nil })
	h.SetReadOperation("autodiscover", func(*http.Request, map[string]any) (string, error) { return discovery, nil })
	h.SetReadOperation("serverHelpMcp", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":{"enabled":true,"url":"https://example.test/api/v1/server/mcp","aliases":["https://example.test/api/mcp"],"auth":{"scheme":"Bearer"},"tools":[{"name":"searchVideos","description":"Search videos"}],"project":"Connect with an MCP client."}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ apiRoot { name api { key value } cliVersions { key value { version sha256 } } } autodiscover { version urls onion } serverHelpMCP { enabled url aliases auth { scheme } tools { name description } project } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed discovery response: %v", err)
	}
	data, ok := result["data"].(map[string]any)
	if response.Code != http.StatusOK || !ok {
		t.Fatalf("typed discovery response = %d %s", response.Code, response.Body.String())
	}
	apiRoot := data["apiRoot"].(map[string]any)
	api := apiRoot["api"].([]any)
	versions := apiRoot["cliVersions"].([]any)
	if apiRoot["name"] != "vidveil" || api[0].(map[string]any)["value"] != "v1" || versions[0].(map[string]any)["key"] != "linux-amd64" || versions[0].(map[string]any)["value"].(map[string]any)["sha256"] != "abcd" {
		t.Fatalf("typed API root = %#v", apiRoot)
	}
	mcp := data["serverHelpMCP"].(map[string]any)
	if mcp["enabled"] != true || mcp["auth"].(map[string]any)["scheme"] != "Bearer" || mcp["tools"].([]any)[0].(map[string]any)["name"] != "searchVideos" {
		t.Fatalf("typed MCP help = %#v", mcp)
	}
}

func TestHealthReturnsTypedBareRESTDataWithOrderedMapEntries(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("health", func(*http.Request, map[string]any) (string, error) {
		return `{"project":{"name":"VidVeil","tagline":"Search","description":"Private search"},"status":"degraded","pending_restart":true,"restart_reason":["server.port"],"degraded_reasons":["server_token_invalid"],"version":"devel","go_version":"go1.26","build":{"commit":"abc1234","date":"2026-12-16T00:00:00Z"},"uptime":"2m","mode":"production","db_type":"sqlite","db_locality":"local","timestamp":"2026-12-16T00:00:00Z","features":{"tor":{"enabled":false,"running":false,"state":"disabled","status":"disabled","hostname":""},"i2p":{"enabled":false,"running":false,"state":"disabled","status":"disabled","hostname":"","provider":"none"},"geoip":"active","cache":{"fallback":false}},"checks":{"z_dataset":"degraded","database":"ok"},"stats":{"requests_total":4294967296,"requests_24h":10,"active_connections":2,"results_total":99}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ health { project { name } status pendingRestart restartReason degradedReasons features { geoip tor { status } } checks { name status message } stats { name value } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Health struct {
				Project struct {
					Name string `json:"name"`
				} `json:"project"`
				Status          string   `json:"status"`
				PendingRestart  bool     `json:"pendingRestart"`
				RestartReason   []string `json:"restartReason"`
				DegradedReasons []string `json:"degradedReasons"`
				Features        struct {
					GeoIP string `json:"geoip"`
					Tor   struct {
						Status string `json:"status"`
					} `json:"tor"`
				} `json:"features"`
				Checks []struct {
					Name    string `json:"name"`
					Status  string `json:"status"`
					Message string `json:"message"`
				} `json:"checks"`
				Stats []struct {
					Name  string `json:"name"`
					Value uint64 `json:"value"`
				} `json:"stats"`
			} `json:"health"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed health response: %v", err)
	}
	health := result.Data.Health
	if response.Code != http.StatusOK || health.Project.Name != "VidVeil" || health.Status != "degraded" || !health.PendingRestart || len(health.RestartReason) != 1 || health.RestartReason[0] != "server.port" || len(health.DegradedReasons) != 1 || health.Features.GeoIP != "active" || health.Features.Tor.Status != "disabled" || len(health.Checks) != 2 || health.Checks[0].Name != "database" || health.Checks[0].Status != "ok" || health.Checks[1].Name != "z_dataset" || len(health.Stats) != 4 || health.Stats[2].Name != "requests_total" || health.Stats[2].Value != 4294967296 {
		t.Fatalf("typed health response = %d %s", response.Code, response.Body.String())
	}
}

func TestCaptureHealthResponsePreservesUnhealthyStatusPayload(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	body, err := CaptureHealthResponse(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"unhealthy"}`))
	}, request)
	if err != nil || body != `{"status":"unhealthy"}` {
		t.Fatalf("captured health response = %q, %v", body, err)
	}
}

func TestAutocompleteReturnsTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("autocompleteBangs", func(_ *http.Request, args map[string]any) (string, error) {
		if args["q"] != "!ph" {
			t.Errorf("autocomplete query = %#v, want !ph", args["q"])
		}
		return `{"ok":true,"data":{"suggestions":[{"term":"!ph","type":"bang","bang":"!ph","engine_name":"pornhub","display_name":"Pornhub","short_code":"ph"}],"type":"bang","replace":"!p"}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ autocompleteBangs(q: \"!ph\") { type replace suggestions { term type bang engineName displayName shortCode } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Autocomplete struct {
				Type        string `json:"type"`
				Replace     string `json:"replace"`
				Suggestions []struct {
					Term       string `json:"term"`
					Type       string `json:"type"`
					EngineName string `json:"engineName"`
					ShortCode  string `json:"shortCode"`
				} `json:"suggestions"`
			} `json:"autocompleteBangs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed autocomplete response: %v", err)
	}
	item := result.Data.Autocomplete.Suggestions
	if response.Code != http.StatusOK || result.Data.Autocomplete.Type != "bang" || result.Data.Autocomplete.Replace != "!p" || len(item) != 1 || item[0].Term != "!ph" || item[0].Type != "bang" || item[0].EngineName != "pornhub" || item[0].ShortCode != "ph" {
		t.Fatalf("typed autocomplete response = %d %s", response.Code, response.Body.String())
	}
}

func TestEngineHealthReturnsTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("engineHealth", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":[{"name":"alpha","display_name":"Alpha","enabled":true,"available":true,"features":["search"],"tier":1,"capabilities":{"has_preview":true,"has_download":false,"has_duration":true,"has_views":true},"privacy":{"requires_js":false,"sets_cookies":false,"has_tracking":false},"health":{"circuit_state":"closed","circuit_failures":0,"last_failure_at":"","total_successes":4294967296,"total_failures":2,"last_success_at":"2026-12-16T00:00:00Z","avg_latency_ms":18,"uptime_pct":99.5,"rate_limited_until":"","is_rate_limited":false}}]}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ engineHealth { name displayName health { circuitState totalSuccesses totalFailures uptimePct } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Engines []struct {
				Name   string `json:"name"`
				Health struct {
					State     string  `json:"circuitState"`
					Successes uint64  `json:"totalSuccesses"`
					Failures  uint64  `json:"totalFailures"`
					Uptime    float64 `json:"uptimePct"`
				} `json:"health"`
			} `json:"engineHealth"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed engine health: %v", err)
	}
	if response.Code != http.StatusOK || len(result.Data.Engines) != 1 || result.Data.Engines[0].Name != "alpha" || result.Data.Engines[0].Health.State != "closed" || result.Data.Engines[0].Health.Successes != 4294967296 || result.Data.Engines[0].Health.Failures != 2 || result.Data.Engines[0].Health.Uptime != 99.5 {
		t.Fatalf("typed engine health = %d %s", response.Code, response.Body.String())
	}
}

func TestEngineDetailsReturnsTypedRESTData(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("engineDetails", func(_ *http.Request, args map[string]any) (string, error) {
		if args["name"] != "example" {
			t.Errorf("engine name = %#v, want example", args["name"])
		}
		return `{"ok":true,"data":{"name":"example","display_name":"Example","enabled":true,"available":true,"features":["search"],"tier":1,"capabilities":{"has_preview":true,"has_download":false,"has_duration":true,"has_views":true},"privacy":{"requires_js":false,"sets_cookies":false,"has_tracking":false}}}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"query Engine($name: String!) { engineDetails(name: $name) { name displayName enabled available tier features capabilities { hasPreview hasDownload hasDuration hasViews } privacy { requiresJS setsCookies hasTracking } } }","variables":{"name":"example"}}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Engine struct {
				Name         string   `json:"name"`
				DisplayName  string   `json:"displayName"`
				Enabled      bool     `json:"enabled"`
				Tier         int      `json:"tier"`
				Features     []string `json:"features"`
				Capabilities struct {
					HasPreview  bool `json:"hasPreview"`
					HasDownload bool `json:"hasDownload"`
				} `json:"capabilities"`
				Privacy struct {
					RequiresJS bool `json:"requiresJS"`
				} `json:"privacy"`
			} `json:"engineDetails"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed engine response: %v", err)
	}
	engine := result.Data.Engine
	if response.Code != http.StatusOK || engine.Name != "example" || engine.DisplayName != "Example" || !engine.Enabled || engine.Tier != 1 || len(engine.Features) != 1 || !engine.Capabilities.HasPreview || engine.Capabilities.HasDownload || engine.Privacy.RequiresJS {
		t.Fatalf("typed engine response = %d %s", response.Code, response.Body.String())
	}
}

func TestBangsAndEnginesUseTypedRESTReads(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("bangs", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":[{"bang":"!ex","engine_name":"Example","display_name":"Example Search","short_code":"ex"}],"count":1}`, nil
	})
	h.SetReadOperation("engines", func(*http.Request, map[string]any) (string, error) {
		return `{"ok":true,"data":[{"name":"example","display_name":"Example","enabled":true,"available":true,"features":["search"],"tier":1,"capabilities":{"has_preview":true,"has_download":false,"has_duration":true,"has_views":false},"privacy":{"requires_js":false,"sets_cookies":false,"has_tracking":false}}]}`, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ bangs { bang engineName } engines { name capabilities { hasPreview } privacy { hasTracking } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Bangs []struct {
				Bang       string `json:"bang"`
				EngineName string `json:"engineName"`
			} `json:"bangs"`
			Engines []struct {
				Name         string `json:"name"`
				Capabilities struct {
					HasPreview bool `json:"hasPreview"`
				} `json:"capabilities"`
				Privacy struct {
					HasTracking bool `json:"hasTracking"`
				} `json:"privacy"`
			} `json:"engines"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode typed discovery response: %v", err)
	}
	if response.Code != http.StatusOK || len(result.Data.Bangs) != 1 || result.Data.Bangs[0].Bang != "!ex" || result.Data.Bangs[0].EngineName != "Example" || len(result.Data.Engines) != 1 || result.Data.Engines[0].Name != "example" || !result.Data.Engines[0].Capabilities.HasPreview || result.Data.Engines[0].Privacy.HasTracking {
		t.Fatalf("typed discovery response = %d %s", response.Code, response.Body.String())
	}
}

func TestResolverErrorsExposeRESTCodeAndHTTPStatus(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	h.SetReadOperation("stats", func(*http.Request, map[string]any) (string, error) {
		return "", resolverError{code: "RATE_LIMITED", status: http.StatusTooManyRequests, message: "try again later"}
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverStats { enginesEnabled } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Errors []struct {
			Extensions struct {
				Code   string `json:"code"`
				Status int    `json:"status"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode GraphQL error: %v", err)
	}
	if len(result.Errors) != 1 || result.Errors[0].Extensions.Code != "RATE_LIMITED" || result.Errors[0].Extensions.Status != http.StatusTooManyRequests {
		t.Fatalf("GraphQL errors = %#v, want REST code and HTTP status", result.Errors)
	}
}

func TestHandlePOSTAcceptsNullVariablesAsOmitted(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	setHealthyGraphQLRead(h)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ health { status } }","variables":null}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status": "healthy"`) {
		t.Fatalf("null variables response = %d %s", response.Code, response.Body.String())
	}
}

func setHealthyGraphQLRead(h *GraphQLHandler) {
	h.SetReadOperation("health", func(*http.Request, map[string]any) (string, error) {
		return `{"project":{},"status":"healthy","features":{"tor":{},"i2p":{},"geoip":"active","cache":{}},"checks":{},"stats":{}}`, nil
	})
}

func TestHandleExecutesAndValidatesGraphQL(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	cases := []struct {
		name, query string
		wantError   bool
	}{
		{name: "valid introspection", query: `{ __schema { queryType { name } } }`},
		{name: "unknown field", query: `{ notAField }`, wantError: true},
		{name: "invalid syntax", query: `{ health { status `, wantError: true},
		{name: "mutation is rejected by query-only schema", query: `mutation { health { status } }`, wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(GraphQLRequest{Query: tc.query})
			r := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(string(body)))
			w := httptest.NewRecorder()
			h.HandleGraphQLRequest(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want GraphQL HTTP 200: %s", w.Code, w.Body.String())
			}
			var response struct {
				Errors []struct {
					Extensions map[string]any `json:"extensions"`
				} `json:"errors"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if gotError := len(response.Errors) > 0; gotError != tc.wantError {
				t.Fatalf("has errors = %v, want %v: %s", gotError, tc.wantError, w.Body.String())
			}
			for _, graphErr := range response.Errors {
				if graphErr.Extensions["code"] == nil {
					t.Fatalf("GraphQL error missing extensions.code: %s", w.Body.String())
				}
			}
		})
	}
}

func TestQueryFieldsFollowOperationIDNames(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ __schema { queryType { fields { name } } } }"}`))
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	var result struct {
		Data struct {
			Schema struct {
				QueryType struct {
					Fields []struct {
						Name string `json:"name"`
					} `json:"fields"`
				} `json:"queryType"`
			} `json:"__schema"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode schema introspection: %v", err)
	}
	fields := make(map[string]bool, len(result.Data.Schema.QueryType.Fields))
	for _, field := range result.Data.Schema.QueryType.Fields {
		fields[field.Name] = true
	}
	for _, name := range []string{"serverStats", "serverVersion", "serverHelpMCP", "serverDPO", "homepageData", "searchRSSFeed", "searchAtomFeed", "apiRoot", "autodiscover"} {
		if !fields[name] {
			t.Errorf("query field %q is missing from schema fields: %+v; response: %s", name, result.Data.Schema.QueryType.Fields, response.Body.String())
		}
	}
	for _, name := range []string{"stats", "version", "serverHelpMcp", "serverDpo", "homepage"} {
		if fields[name] {
			t.Errorf("query field %q does not follow the operationId mapping", name)
		}
	}
}

func TestHandleMalformedGraphQLRequestUsesGraphQLResponseMap(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader("{"))
	w := httptest.NewRecorder()
	h.HandleGraphQLRequest(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	if w.Header().Get("Content-Type") != "application/graphql-response+json" {
		t.Fatalf("Content-Type = %q, want application/graphql-response+json", w.Header().Get("Content-Type"))
	}
	var response graphQLRequestError
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode GraphQL request error: %v", err)
	}
	if len(response.Errors) != 1 || response.Errors[0].Message == "" {
		t.Fatalf("GraphQL request error = %#v", response)
	}
	if response.Errors[0].Extensions["code"] != "VALIDATION_FAILED" || response.Errors[0].Extensions["status"] != float64(http.StatusBadRequest) {
		t.Fatalf("GraphQL request extensions = %#v, want validation code and HTTP status", response.Errors[0].Extensions)
	}
}

func TestHandleGETWithoutQueryUsesGraphQLRequestError(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql", nil)
	w := httptest.NewRecorder()
	h.HandleGraphQLRequest(w, r)
	if w.Code != http.StatusUnprocessableEntity || w.Header().Get("Content-Type") != "application/graphql-response+json" {
		t.Fatalf("GET missing-query response = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	var response graphQLRequestError
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode GET missing-query response: %v", err)
	}
	if len(response.Errors) != 1 || response.Errors[0].Message != i18n.Translate("en", "error.graphql.missing_query") {
		t.Fatalf("GET missing-query errors = %#v", response.Errors)
	}
	if response.Errors[0].Extensions["code"] != "VALIDATION_FAILED" || response.Errors[0].Extensions["status"] != float64(http.StatusUnprocessableEntity) {
		t.Fatalf("GET missing-query extensions = %#v", response.Errors[0].Extensions)
	}
}

func TestGraphQLRequestErrorsUseTranslatedMessagesAndExtensions(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?query=%7BunknownField%7D", nil)
	request.Header.Set("Accept-Language", "ar")
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("invalid query status = %d, want 200 GraphQL response", response.Code)
	}
	var result struct {
		Errors []graphQLRequestErrorItem `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode translated GraphQL validation response: %v", err)
	}
	if len(result.Errors) == 0 || result.Errors[0].Message != i18n.Translate("ar", "error.invalid_input") {
		t.Fatalf("GraphQL validation message = %#v, want Arabic translation", result.Errors)
	}
	if result.Errors[0].Extensions["code"] != "VALIDATION_FAILED" {
		t.Fatalf("GraphQL validation extensions = %#v, want validation code", result.Errors[0].Extensions)
	}
	if result.Errors[0].Extensions["status"] != float64(http.StatusOK) {
		t.Fatalf("GraphQL validation status = %#v, want HTTP 200", result.Errors[0].Extensions["status"])
	}
}

func TestGraphQLMethodErrorUsesGraphQLResponseAndTranslation(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	request := httptest.NewRequest(http.MethodPut, "/api/v1/server/graphql", nil)
	request.Header.Set("Accept-Language", "ar")
	response := httptest.NewRecorder()
	h.HandleGraphQLRequest(response, request)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Content-Type") != "application/graphql-response+json" {
		t.Fatalf("method error response = %d %q", response.Code, response.Header().Get("Content-Type"))
	}
	var result graphQLRequestError
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode method error response: %v", err)
	}
	if len(result.Errors) != 1 || result.Errors[0].Message != i18n.Translate("ar", "error.method_not_allowed") {
		t.Fatalf("method error = %#v, want translated GraphQL error", result.Errors)
	}
	if result.Errors[0].Extensions["code"] != "METHOD_NOT_ALLOWED" || result.Errors[0].Extensions["status"] != float64(http.StatusMethodNotAllowed) {
		t.Fatalf("method error extensions = %#v", result.Errors[0].Extensions)
	}
}

func TestHandleRejectsMalformedGETVariables(t *testing.T) {
	h := NewGraphQLHandler(nil, nil)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?query=%7Bhealth%7Bstatus%7D%7D&variables=%5B%5D", nil)
	w := httptest.NewRecorder()
	h.HandleGraphQLRequest(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestThemeUsesSharedPaletteAndClasses(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := ThemeClass(request); got != "theme-auto" {
		t.Fatalf("ThemeClass() = %q, want theme-auto", got)
	}
	if got := Palette(DetectTheme(request)); got != sharedtheme.ThemePaletteDark {
		t.Errorf("auto palette = %+v, want shared dark palette", got)
	}
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	if got := ThemeClass(request); got != "theme-light" {
		t.Errorf("ThemeClass(light) = %q", got)
	}
	if got := Palette(DetectTheme(request)); got != sharedtheme.ThemePaletteLight {
		t.Errorf("light palette = %+v, want shared light palette", got)
	}
}

func TestStylesheetUsesBothSharedPalettes(t *testing.T) {
	css := Stylesheet()
	for _, want := range []string{
		".graphiql-container.theme-dark", ".graphiql-container.theme-light",
		".CodeMirror .cm-property", ".CodeMirror .cm-def",
		".CodeMirror .cm-string", ".CodeMirror .cm-number",
		sharedtheme.ThemePaletteDark.Background,
		sharedtheme.ThemePaletteDark.SurfaceAlt,
		sharedtheme.ThemePaletteDark.Border,
		sharedtheme.ThemePaletteDark.Success,
		sharedtheme.ThemePaletteLight.Background,
		sharedtheme.ThemePaletteLight.SurfaceAlt,
		sharedtheme.ThemePaletteLight.Border,
		sharedtheme.ThemePaletteLight.Success,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("Stylesheet() missing %q", want)
		}
	}
}
