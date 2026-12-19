// SPDX-License-Identifier: MIT
// AI.md PART 8/12/16: trusted proxy origins for CORS and own-origin checks.
package urlvar

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

func TestURLResolverGetLearnedOriginsRetainsSchemeAndPort(t *testing.T) {
	resolver := newOriginTestResolver(2)
	request := originTestRequest("video.example.com:8443", "https")
	resolver.GetURLVars(request)
	if got := resolver.GetLearnedOrigins(); len(got) != 0 {
		t.Fatalf("origins before threshold = %v, want none", got)
	}
	resolver.GetURLVars(request)
	if got, want := resolver.GetLearnedOrigins(), []string{"https://video.example.com:8443"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("learned origins = %v, want %v", got, want)
	}
	if got, want := resolver.GetLearnedDomains(), []string{"video.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("learned domains = %v, want %v", got, want)
	}
}

func TestURLResolverGetLearnedOriginsUsesHTTPSForUnknownScheme(t *testing.T) {
	resolver := newOriginTestResolver(1)
	resolver.GetURLVars(originTestRequest("video.example.com:8081", ""))
	if got, want := resolver.GetLearnedOrigins(), []string{"https://video.example.com:8081"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("learned origins = %v, want %v", got, want)
	}
}

func TestURLResolverGetLearnedOriginsStripsDefaultPort(t *testing.T) {
	resolver := newOriginTestResolver(1)
	resolver.GetURLVars(originTestRequest("video.example.com:443", "https"))
	if got, want := resolver.GetLearnedOrigins(), []string{"https://video.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("learned origins = %v, want %v", got, want)
	}
}

func TestURLResolverGetLearnedOriginsIgnoresUntrustedAndInvalidHosts(t *testing.T) {
	resolver := newOriginTestResolver(1)
	request := originTestRequest("video.example.com", "https")
	request.RemoteAddr = "198.51.100.20:1234"
	resolver.GetURLVars(request)
	invalid := originTestRequest("video.example.com:99999", "https")
	resolver.GetURLVars(invalid)
	if got := resolver.GetLearnedOrigins(); len(got) != 0 {
		t.Fatalf("learned origins = %v, want none", got)
	}
}

func TestURLResolverGetLearnedOriginsExpiresOutsideSampleWindow(t *testing.T) {
	resolver := newOriginTestResolver(1)
	resolver.origins["https://video.example.com"] = &originObservation{count: 1, lastSeen: time.Now().Add(-2 * time.Minute)}
	if got := resolver.GetLearnedOrigins(); len(got) != 0 {
		t.Fatalf("expired origins = %v, want none", got)
	}
}

func newOriginTestResolver(minSamples int) *URLResolver {
	resolver := NewURLResolver(URLVarsConfig{Learning: true, MinSamples: minSamples, SampleWindow: time.Minute})
	resolver.SetAppConfig(&config.AppConfig{Server: config.ServerSettings{Mode: "production"}})
	return resolver
}

func originTestRequest(host, scheme string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "http://internal.example/", nil)
	request.RemoteAddr = "10.0.0.2:1234"
	request.Header.Set("X-Forwarded-Host", host)
	if scheme != "" {
		request.Header.Set("X-Forwarded-Proto", scheme)
	}
	return request
}
