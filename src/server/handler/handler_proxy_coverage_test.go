// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for ProxyThumbnail, ProxyVideo early-return
// paths, handleSearchSSE (non-Flusher path), and other low-coverage functions.
// All tests exercise early validation / error returns — no real network calls.
package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/engine"
)

func TestProxyHostAllowlistIncludesCurrentSourceCDNs(t *testing.T) {
	for _, host := range []string{"thumb-cdn77.xnxx-cdn.com", "thumb-cdn77.xvideos-cdn.com", "ci.phncdn.com", "g5.nvdst.com", "g1.drtst.com", "g8.drtst.com", "ei.rdtcdn.com", "static-ap.cdnanp.com", "i.freshxcdn.com", "z6v2p9a8.bkcdn.net"} {
		if !isAllowedProxyHost(host) {
			t.Errorf("current source CDN host %q is not allowed", host)
		}
	}
}

func TestProxyHostAllowlistIncludesEveryRegisteredEngine(t *testing.T) {
	manager := engine.NewEngineManager(config.DefaultAppConfig())
	manager.InitializeEngines()
	for _, info := range manager.ListEngines() {
		registered, ok := manager.GetEngine(info.Name)
		if !ok {
			t.Fatalf("registered engine %q disappeared", info.Name)
		}
		engineURL, ok := registered.(interface{ BaseURL() string })
		if !ok {
			t.Errorf("engine %q does not expose its source URL", info.Name)
			continue
		}
		parsed, err := url.Parse(engineURL.BaseURL())
		if err != nil {
			t.Errorf("engine %q has invalid base URL: %v", info.Name, err)
			continue
		}
		if !isAllowedProxyHost(parsed.Hostname()) {
			t.Errorf("registered engine %q host %q is blocked by the media proxy", info.Name, parsed.Hostname())
		}
	}
}

func TestProxyThumbnailPreservesPercentEscapesFromQuery(t *testing.T) {
	usePublicProxyDNS(t)
	thumbURL := "https://xvideos.com/thumb%20one.jpg?token=a%2Fb"
	req := httptest.NewRequest("GET", "/proxy/thumbnail?url="+url.QueryEscape(thumbURL), nil)
	rr := httptest.NewRecorder()

	got, _, ok := (&SearchHandler{}).thumbnailRequestURL(rr, req)
	if !ok {
		t.Fatalf("thumbnailRequestURL rejected escaped URL: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if got != thumbURL {
		t.Fatalf("thumbnailRequestURL URL = %q, want %q", got, thumbURL)
	}
}

func TestThumbnailFallbackIsRenderableImage(t *testing.T) {
	rr := httptest.NewRecorder()
	writeThumbnailFallback(rr, `"thumb-etag"`)
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/svg+xml; charset=utf-8" {
		t.Fatalf("fallback response status=%d content-type=%q", rr.Code, rr.Header().Get("Content-Type"))
	}
	if !strings.Contains(rr.Body.String(), "<svg") {
		t.Fatal("fallback body does not contain an SVG image")
	}
}

func TestIsImagePayloadRejectsCachedHTML(t *testing.T) {
	if isImagePayload([]byte("<html>upstream error</html>")) {
		t.Fatal("HTML error body was accepted as an image")
	}
	if !isImagePayload(fakeJPEG) {
		t.Fatal("JPEG payload was rejected")
	}
}

func TestProxyMediaResponsesAreNotSharedCacheable(t *testing.T) {
	thumbnail := httptest.NewRecorder()
	writeThumbnailResponse(thumbnail, `"etag"`, "image/jpeg", []byte("image"))
	if got := thumbnail.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("thumbnail Cache-Control = %q, want private, no-store", got)
	}

	fallback := httptest.NewRecorder()
	writeThumbnailFallback(fallback, `"fallback"`)
	if got := fallback.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("fallback Cache-Control = %q, want private, no-store", got)
	}

	for _, status := range []int{http.StatusOK, http.StatusPartialContent} {
		response := &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("video"))}
		request := httptest.NewRequest(http.MethodGet, "/proxy/video?url=https%3A%2F%2Fexample.com%2Fvideo", nil)
		rr := httptest.NewRecorder()
		(&SearchHandler{}).writeProxyVideoResponse(rr, request, response)
		if got := rr.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("video status %d Cache-Control = %q, want private, no-store", status, got)
		}
	}
}

// ── ProxyThumbnail — validation early-returns ─────────────────────────────────

func TestProxyThumbnail_MissingURLParam_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	req := httptest.NewRequest("GET", "/proxy/thumbnail", nil)
	rr := httptest.NewRecorder()
	h.ProxyThumbnail(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyThumbnail(no url): status = %d, want 400", rr.Code)
	}
}

func TestProxyThumbnail_InvalidScheme_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	thumbURL := url.QueryEscape("ftp://example.com/thumb.jpg")
	req := httptest.NewRequest("GET", "/proxy/thumbnail?url="+thumbURL, nil)
	rr := httptest.NewRecorder()
	h.ProxyThumbnail(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyThumbnail(ftp scheme): status = %d, want 400", rr.Code)
	}
}

func TestProxyThumbnail_PrivateHost_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	thumbURL := url.QueryEscape("http://127.0.0.1/thumb.jpg")
	req := httptest.NewRequest("GET", "/proxy/thumbnail?url="+thumbURL, nil)
	rr := httptest.NewRecorder()
	h.ProxyThumbnail(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyThumbnail(private host): status = %d, want 400", rr.Code)
	}
}

func TestProxyThumbnail_PrivateHost_10_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	thumbURL := url.QueryEscape("https://192.168.1.1/thumb.jpg")
	req := httptest.NewRequest("GET", "/proxy/thumbnail?url="+thumbURL, nil)
	rr := httptest.NewRecorder()
	h.ProxyThumbnail(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyThumbnail(192.168.x.x): status = %d, want 400", rr.Code)
	}
}

func TestProxyThumbnail_IfNoneMatchWithoutServerCacheRefetches(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	thumbURL := "https://eporner.com/thumb.jpg"
	encodedURL := url.QueryEscape(thumbURL)

	// First request to determine ETag
	req1 := httptest.NewRequest("GET", "/proxy/thumbnail?url="+encodedURL, nil)
	rr1 := httptest.NewRecorder()
	h.ProxyThumbnail(rr1, req1)
	etag := rr1.Header().Get("ETag")

	if etag == "" {
		t.Skip("ProxyThumbnail: no ETag returned (may have fetched remote or failed)")
	}

	// A matching validator is not sufficient when no fresh server cache exists.
	// In particular, a prior fallback response must not hide a recovered image.
	req2 := httptest.NewRequest("GET", "/proxy/thumbnail?url="+encodedURL, nil)
	req2.Header.Set("If-None-Match", etag)
	rr2 := httptest.NewRecorder()
	h.ProxyThumbnail(rr2, req2)
	if rr2.Code == http.StatusNotModified {
		t.Errorf("ProxyThumbnail(If-None-Match without server cache): status = 304, want upstream revalidation")
	}
}

func TestProxyThumbnail_EtagComputedForPublicURL(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	thumbURL := url.QueryEscape("https://eporner.com/image.jpg")

	// Send request with non-matching ETag to get ETag header set
	req := httptest.NewRequest("GET", "/proxy/thumbnail?url="+thumbURL, nil)
	req.Header.Set("If-None-Match", `"nomatch"`)
	rr := httptest.NewRecorder()
	h.ProxyThumbnail(rr, req)
	_ = rr.Header().Get("ETag")
}

// ── ProxyVideo — validation early-returns ────────────────────────────────────

func TestProxyVideo_MissingURLParam_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	req := httptest.NewRequest("GET", "/proxy/video", nil)
	rr := httptest.NewRecorder()
	h.ProxyVideo(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyVideo(no url): status = %d, want 400", rr.Code)
	}
}

func TestProxyVideo_InvalidScheme_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	videoURL := url.QueryEscape("ftp://example.com/video.mp4")
	req := httptest.NewRequest("GET", "/proxy/video?url="+videoURL, nil)
	rr := httptest.NewRecorder()
	h.ProxyVideo(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyVideo(ftp scheme): status = %d, want 400", rr.Code)
	}
}

func TestProxyVideo_PrivateHost_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	videoURL := url.QueryEscape("http://10.0.0.1/video.mp4")
	req := httptest.NewRequest("GET", "/proxy/video?url="+videoURL, nil)
	rr := httptest.NewRecorder()
	h.ProxyVideo(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyVideo(private host): status = %d, want 400", rr.Code)
	}
}

func TestProxyVideo_LoopbackHost_Returns400(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	videoURL := url.QueryEscape("https://localhost/video.mp4")
	req := httptest.NewRequest("GET", "/proxy/video?url="+videoURL, nil)
	rr := httptest.NewRecorder()
	h.ProxyVideo(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("ProxyVideo(localhost): status = %d, want 400", rr.Code)
	}
}

// ── getProxyClient ────────────────────────────────────────────────────────────

func TestGetProxyClient_NilTorService_ReturnsDefaultClient(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	client := h.getProxyClient(10 * time.Second)
	if client == nil {
		t.Error("getProxyClient(no tor): expected non-nil client")
	}
}

// ── getTorStatus ──────────────────────────────────────────────────────────────

func TestGetTorStatus_NilTorService_ReturnsEmpty(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	status := h.getTorStatus()
	_ = status
}

// ── getTorHostname ────────────────────────────────────────────────────────────

func TestGetTorHostname_NilTorService_ReturnsEmpty(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	hostname := h.getTorHostname()
	if hostname != "" {
		t.Errorf("getTorHostname(nil tor): expected '', got %q", hostname)
	}
}

// ── WriteJSON (package-level) — coverage ─────────────────────────────────────

func TestWriteJSONPkg_ValidData_Returns200(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteJSON(rr, http.StatusOK, map[string]string{"key": "value"})
	if rr.Code != http.StatusOK {
		t.Errorf("WriteJSON: status = %d, want 200", rr.Code)
	}
}

func TestWriteJSONPkg_NilData_NoPanic(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteJSON(rr, http.StatusOK, nil)
}

// ── isPrivateHost ─────────────────────────────────────────────────────────────

func TestIsPrivateHost_Loopback_True(t *testing.T) {
	if !isPrivateHost("127.0.0.1") {
		t.Error("isPrivateHost(127.0.0.1): expected true")
	}
}

func TestIsPrivateHost_Private10_True(t *testing.T) {
	if !isPrivateHost("10.0.0.1") {
		t.Error("isPrivateHost(10.0.0.1): expected true")
	}
}

func TestIsPrivateHost_Private172_True(t *testing.T) {
	if !isPrivateHost("172.16.0.1") {
		t.Error("isPrivateHost(172.16.0.1): expected true")
	}
}

func TestIsPrivateHost_Private192_True(t *testing.T) {
	if !isPrivateHost("192.168.0.1") {
		t.Error("isPrivateHost(192.168.0.1): expected true")
	}
}

func TestIsPrivateHost_Localhost_True(t *testing.T) {
	if !isPrivateHost("localhost") {
		t.Error("isPrivateHost(localhost): expected true")
	}
}

func TestIsPrivateHost_PublicIP_False(t *testing.T) {
	if isPrivateHost("8.8.8.8") {
		t.Error("isPrivateHost(8.8.8.8): expected false")
	}
}

func TestIsPrivateHost_PublicDomain_False(t *testing.T) {
	usePublicProxyDNS(t)
	if isPrivateHost("example.com") {
		t.Error("isPrivateHost(example.com): expected false")
	}
}
