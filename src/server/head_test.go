// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/config"
	"github.com/go-chi/chi/v5"
)

func TestHeadRoutingUsesGetHandlerWithoutBodyOrCookies(t *testing.T) {
	router := chi.NewRouter()
	s := &Server{router: router}
	router.Use(headResponseMiddleware)
	router.Use(s.headRoutingMiddleware)
	router.Get("/resource", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !httputil.IsHeadRequest(r) {
			t.Errorf("routed HEAD request = method %q, head marker %t", r.Method, httputil.IsHeadRequest(r))
		}
		w.Header().Set("Content-Type", "text/plain")
		http.SetCookie(w, &http.Cookie{Name: "refresh", Value: "token"})
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("representation"))
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodHead, "/resource", nil))
	if response.Code != http.StatusAccepted || response.Body.Len() != 0 {
		t.Fatalf("HEAD response = status %d, body %q", response.Code, response.Body.String())
	}
	if response.Header().Get("Content-Type") != "text/plain" || response.Header().Get("Content-Length") != "14" {
		t.Errorf("HEAD representation headers = %#v", response.Header())
	}
	if response.Header().Get("Set-Cookie") != "" {
		t.Errorf("HEAD response set a cookie: %q", response.Header().Get("Set-Cookie"))
	}
}

func TestHeadStreamingResponseDoesNotDeclarePartialLength(t *testing.T) {
	router := chi.NewRouter()
	s := &Server{router: router}
	router.Use(headResponseMiddleware)
	router.Use(s.headRoutingMiddleware)
	router.Get("/events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: first\n\n"))
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("event: second\n\n"))
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodHead, "/events", nil))
	if response.Code != http.StatusOK || response.Body.Len() != 0 {
		t.Fatalf("HEAD streaming response = status %d, body %q", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Length"); got != "" {
		t.Errorf("streaming HEAD Content-Length = %q, want absent", got)
	}
}

func TestHeadRoutesMatchGetMetadataWithoutBodyOrCookies(t *testing.T) {
	server := newTestServerWithOptions(t, func(cfg *config.AppConfig) {
		cfg.Server.RateLimit.Read.Requests = 1000
		cfg.Server.RateLimit.GlobalBurst = 2000
	})
	routes := make(map[string]struct{})
	if err := chi.Walk(server.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet {
			routes[route] = struct{}{}
		}
		return nil
	}); err != nil {
		t.Fatalf("walk registered routes: %v", err)
	}
	if len(routes) == 0 {
		t.Fatal("router has no GET routes")
	}

	for route := range routes {
		t.Run(route, func(t *testing.T) {
			path := headProbePath(route)
			get := httptest.NewRecorder()
			server.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, path, nil))
			head := httptest.NewRecorder()
			before := headPersistentStateSnapshot(t, server)
			server.router.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))
			after := headPersistentStateSnapshot(t, server)
			if changedTables := changedPersistentStateTables(before, after); len(changedTables) != 0 {
				t.Errorf("HEAD changed persistent application tables: %s", strings.Join(changedTables, ", "))
			}

			if head.Code != get.Code {
				t.Errorf("HEAD status = %d, GET status = %d", head.Code, get.Code)
			}
			if head.Body.Len() != 0 {
				t.Errorf("HEAD body is not empty: %q", head.Body.String())
			}
			if head.Header().Get("Set-Cookie") != "" {
				t.Errorf("HEAD set a cookie: %q", head.Header().Get("Set-Cookie"))
			}
			for _, name := range []string{
				"Content-Type", "Content-Language", "Content-Disposition", "Cache-Control",
				"ETag", "Last-Modified", "Location", "Vary", "Allow", "WWW-Authenticate",
				"X-Robots-Tag",
			} {
				if name == "Last-Modified" {
					headValue, getValue := head.Header().Get(name), get.Header().Get(name)
					if headValue == "" && getValue == "" {
						continue
					}
					headTime, headErr := http.ParseTime(headValue)
					getTime, getErr := http.ParseTime(getValue)
					if headErr != nil || getErr != nil || absDuration(headTime.Sub(getTime)) > 5*time.Second {
						t.Errorf("HEAD %s = %q, GET %s = %q", name, headValue, name, getValue)
					}
					continue
				}
				if got, want := head.Header().Values(name), expectedGetHeaderValues(get, name); strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Errorf("HEAD %s = %q, GET %s = %q", name, got, name, want)
				}
			}
			getRetry, headRetry := get.Header().Get("Retry-After"), head.Header().Get("Retry-After")
			if (getRetry == "") != (headRetry == "") {
				t.Errorf("HEAD Retry-After = %q, GET Retry-After = %q", headRetry, getRetry)
			} else if getRetry != "" {
				getSeconds, getErr := strconv.Atoi(getRetry)
				headSeconds, headErr := strconv.Atoi(headRetry)
				if getErr != nil || headErr != nil || absInt(getSeconds-headSeconds) > 1 {
					t.Errorf("HEAD Retry-After = %q, GET Retry-After = %q", headRetry, getRetry)
				}
			}
			wantLength := get.Header().Get("Content-Length")
			if wantLength == "" && get.Header().Get("Transfer-Encoding") == "" && get.Body.Len() > 0 {
				wantLength = strconv.Itoa(get.Body.Len())
			}
			if got := head.Header().Get("Content-Length"); got != wantLength {
				t.Errorf("HEAD Content-Length = %q, GET representation length = %q", got, wantLength)
			}
		})
	}
}

func absDuration(duration time.Duration) time.Duration {
	if duration < 0 {
		return -duration
	}
	return duration
}

func TestHeadSearchHandlersDoNotMutateRecentSearchFeed(t *testing.T) {
	server := newTestServer(t)
	server.searchHandler.RecordRecentSearch("head state baseline")

	apiGetRequest := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=head+state+probe&engines=__none__", nil)
	apiGetRequest.Header.Set("Accept", "application/json")
	apiGetResponse := httptest.NewRecorder()
	server.searchHandler.APISearch(apiGetResponse, apiGetRequest)
	if apiGetResponse.Code != http.StatusOK {
		t.Fatalf("GET API search status = %d, want 200", apiGetResponse.Code)
	}
	apiGetFeed := headPublicFeedSnapshot(t, server)
	if !strings.Contains(apiGetFeed, "head state probe") {
		t.Fatal("GET API search query was not recorded in recent-search feed")
	}
	time.Sleep(1100 * time.Millisecond)
	apiHeadRequest := httptest.NewRequest(http.MethodHead, "/api/v1/search?q=head+state+probe&engines=__none__", nil)
	apiHeadRequest.Header.Set("Accept", "application/json")
	apiHeadResponse := httptest.NewRecorder()
	server.searchHandler.APISearch(apiHeadResponse, apiHeadRequest)
	if apiHeadResponse.Code != http.StatusOK {
		t.Fatalf("HEAD API search status = %d, want 200", apiHeadResponse.Code)
	}
	if after := headPublicFeedSnapshot(t, server); after != apiGetFeed {
		t.Error("HEAD API search changed in-memory recent-search state")
	}

	pageGetRequest := httptest.NewRequest(http.MethodGet, "/search?q=head+state+probe&engines=__none__", nil)
	pageGetRequest.Header.Set("Accept", "text/html")
	pageGetRequest.Header.Set("User-Agent", "Mozilla/5.0")
	pageGetResponse := httptest.NewRecorder()
	server.searchHandler.SearchPage(pageGetResponse, pageGetRequest)
	if pageGetResponse.Code != http.StatusOK {
		t.Fatalf("GET search page status = %d, want 200", pageGetResponse.Code)
	}
	pageGetFeed := headPublicFeedSnapshot(t, server)
	if !strings.Contains(pageGetFeed, "head state probe") {
		t.Fatal("GET search page query was not recorded in recent-search feed")
	}
	time.Sleep(1100 * time.Millisecond)
	pageHeadRequest := httptest.NewRequest(http.MethodHead, "/search?q=head+state+probe&engines=__none__", nil)
	pageHeadRequest.Header.Set("Accept", "text/html")
	pageHeadRequest.Header.Set("User-Agent", "Mozilla/5.0")
	pageHeadResponse := httptest.NewRecorder()
	server.searchHandler.SearchPage(pageHeadResponse, pageHeadRequest)
	if pageHeadResponse.Code != http.StatusOK {
		t.Fatalf("HEAD search page status = %d, want 200", pageHeadResponse.Code)
	}
	if after := headPublicFeedSnapshot(t, server); after != pageGetFeed {
		t.Error("HEAD search page changed in-memory recent-search state")
	}
}

func headPublicFeedSnapshot(t *testing.T, server *Server) string {
	t.Helper()
	response := httptest.NewRecorder()
	server.searchHandler.PublicFeed(response, httptest.NewRequest(http.MethodGet, "/feed.xml", nil), false)
	if response.Code != http.StatusOK {
		t.Fatalf("read public feed for HEAD state snapshot: status %d", response.Code)
	}
	return response.Body.String()
}

func headPersistentStateSnapshot(t *testing.T, server *Server) map[string][]string {
	t.Helper()
	if server.migrationMgr == nil || server.migrationMgr.GetAppDatabase() == nil {
		t.Fatal("HEAD route matrix requires an application database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tables := make(map[string][]string)
	err := server.migrationMgr.GetAppDatabase().Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		rows, err := reader.QueryContext(readCtx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return err
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, name := range names {
			quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
			rows, err := reader.QueryContext(readCtx, "SELECT * FROM "+quoted)
			if err != nil {
				return err
			}
			columns, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return err
			}
			for rows.Next() {
				values := make([]any, len(columns))
				destinations := make([]any, len(columns))
				for index := range values {
					destinations[index] = &values[index]
				}
				if err := rows.Scan(destinations...); err != nil {
					_ = rows.Close()
					return err
				}
				encoded, err := json.Marshal(values)
				if err != nil {
					_ = rows.Close()
					return err
				}
				tables[name] = append(tables[name], string(encoded))
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			if err := rows.Close(); err != nil {
				return err
			}
			sort.Strings(tables[name])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot persistent state for HEAD route matrix: %v", err)
	}
	return tables
}

func changedPersistentStateTables(before, after map[string][]string) []string {
	all := make(map[string]struct{}, len(before)+len(after))
	for table := range before {
		all[table] = struct{}{}
	}
	for table := range after {
		all[table] = struct{}{}
	}
	var changed []string
	for table := range all {
		// Cache bookkeeping and rate-limit counters are request infrastructure, not application resource state.
		if strings.Contains(strings.ToLower(table), "cache") || strings.EqualFold(table, "rate_limits") {
			continue
		}
		if strings.Join(before[table], "\n") != strings.Join(after[table], "\n") {
			changed = append(changed, table)
		}
	}
	sort.Strings(changed)
	return changed
}

func expectedGetHeaderValues(response *httptest.ResponseRecorder, name string) []string {
	values := response.Header().Values(name)
	if len(values) != 0 || !strings.EqualFold(name, "Content-Type") || response.Body.Len() == 0 {
		return values
	}
	body := response.Body.Bytes()
	if len(body) > 512 {
		body = body[:512]
	}
	return []string{http.DetectContentType(body)}
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func headProbePath(route string) string {
	for {
		start := strings.IndexByte(route, '{')
		if start < 0 {
			break
		}
		end := strings.IndexByte(route[start:], '}')
		if end < 0 {
			break
		}
		end += start
		route = route[:start] + "head-probe" + route[end+1:]
	}
	return strings.ReplaceAll(route, "*", "head-probe")
}
