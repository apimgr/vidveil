// SPDX-License-Identifier: MIT
package urlvar

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestAcceptedCustomDomainRequiresServerAddressAndHonorsLimit(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Web.CustomDomains.Max = 1
	resolver := NewURLResolver(DefaultURLVarsConfig())
	resolver.SetAppConfig(appConfig)
	serverAddress := firstLocalAddress(t)
	lookupCount := 0
	previousLookup := customDomainLookup
	customDomainLookup = func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookupCount++
		return []netip.Addr{serverAddress}, nil
	}
	t.Cleanup(func() { customDomainLookup = previousLookup })

	if !resolver.IsAcceptedCustomDomain("alias.example.com") {
		t.Fatal("domain resolving to a server address was rejected")
	}
	if !resolver.IsAcceptedCustomDomain("alias.example.com") {
		t.Fatal("cached accepted domain was rejected")
	}
	if resolver.IsAcceptedCustomDomain("second.example.com") {
		t.Fatal("domain beyond the configured limit was accepted")
	}
	if lookupCount != 2 {
		t.Errorf("DNS lookup count = %d, want 2", lookupCount)
	}
	appConfig.Web.CustomDomains.Max = 0
	if !resolver.IsAcceptedCustomDomain("second.example.com") {
		t.Fatal("unlimited custom domain setting did not take effect")
	}
	if lookupCount != 3 {
		t.Errorf("DNS lookup count after max change = %d, want 3", lookupCount)
	}
}

func TestConcurrentAcceptedCustomDomainReusesCacheEntry(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Web.CustomDomains.Max = 1
	resolver := NewURLResolver(DefaultURLVarsConfig())
	resolver.SetAppConfig(appConfig)
	serverAddress := firstLocalAddress(t)
	lookupStarted := make(chan struct{}, 2)
	releaseLookup := make(chan struct{})
	previousLookup := customDomainLookup
	customDomainLookup = func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookupStarted <- struct{}{}
		<-releaseLookup
		return []netip.Addr{serverAddress}, nil
	}
	t.Cleanup(func() { customDomainLookup = previousLookup })

	results := make(chan bool, 2)
	for range 2 {
		go func() {
			results <- resolver.IsAcceptedCustomDomain("concurrent.example.com")
		}()
	}
	for range 2 {
		<-lookupStarted
	}
	close(releaseLookup)

	accepted := 0
	for range 2 {
		if <-results {
			accepted++
		}
	}
	if accepted != 2 {
		t.Fatalf("concurrent accepted lookups = %d, want 2", accepted)
	}
	if entry := resolver.customDomains["concurrent.example.com"]; !entry.accepted {
		t.Fatalf("concurrent cache entry = %#v, want accepted", entry)
	}
}

func TestRejectedCustomDomainLookupUsesFailureCache(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Web.CustomDomains.Max = 0
	resolver := NewURLResolver(DefaultURLVarsConfig())
	resolver.SetAppConfig(appConfig)
	lookupCount := 0
	previousLookup := customDomainLookup
	customDomainLookup = func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookupCount++
		return nil, errors.New("not found")
	}
	t.Cleanup(func() { customDomainLookup = previousLookup })

	for range 2 {
		if resolver.IsAcceptedCustomDomain("missing.example.com") {
			t.Fatal("domain without DNS answers was accepted")
		}
	}
	if lookupCount != 1 {
		t.Errorf("DNS lookup count = %d, want cached failure after one lookup", lookupCount)
	}
	if entry := resolver.customDomains["missing.example.com"]; entry.accepted || entry.max != 0 || entry.expiresAt.IsZero() {
		t.Errorf("failed lookup cache entry = %#v, want a timed rejection", entry)
	}
}

func TestCustomDomainsDisabledAndOverlayNamesAreRejected(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Web.CustomDomains.Enabled = false
	resolver := NewURLResolver(DefaultURLVarsConfig())
	resolver.SetAppConfig(appConfig)
	if resolver.IsAcceptedCustomDomain("disabled.example.com") {
		t.Fatal("custom domain was accepted while the feature is disabled")
	}
	appConfig.Web.CustomDomains.Enabled = true
	resolver.SetAppConfig(appConfig)
	if resolver.IsAcceptedCustomDomain("service.onion") {
		t.Fatal("overlay host was accepted as a public custom domain")
	}
}

func firstLocalAddress(t *testing.T) netip.Addr {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("read local interface addresses: %v", err)
	}
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err == nil {
			return prefix.Addr().Unmap()
		}
	}
	t.Fatal("no local interface address is available")
	return netip.Addr{}
}
