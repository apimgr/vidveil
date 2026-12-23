// SPDX-License-Identifier: MIT
package engine

import (
	"errors"
	"testing"

	"github.com/apimgr/vidveil/src/server/service/health"
)

type healthMockEngine struct {
	*mockSearchEngine
	enabled bool
}

func (m *healthMockEngine) IsEnabled() bool { return m.enabled }

func TestEngineManagerRegistersSharedHealthChecksAndStats(t *testing.T) {
	manager := newMgrWithMock("working-engine", nil, nil, true)
	manager.engines["failed-engine"] = &healthMockEngine{
		mockSearchEngine: &mockSearchEngine{name: "failed-engine", avail: false}, enabled: true,
	}
	registry := health.NewRegistry()
	manager.RegisterHealthChecks(registry)
	registry.Refresh()

	for key, want := range map[string]string{
		"engine_working_engine": health.StatusOK,
		"engine_failed_engine":  health.StatusError,
		"engines":               health.StatusDegraded,
	} {
		if got, ok := registry.Status(key); !ok || got != want {
			t.Errorf("registry.Status(%q) = %q, %t; want %q, true", key, got, ok, want)
		}
	}
	if status, ok := registry.Status("engine_working_engine"); !ok || status != health.StatusOK {
		t.Fatalf("detail lookup status = %q, %t; want ok, true", status, ok)
	}
	stats := registry.Stats()
	if len(stats) != 2 || stats[0].Key != "engines_total" || stats[0].Value != 2 || stats[1].Key != "engines_healthy" || stats[1].Value != 1 {
		t.Fatalf("engine stats = %#v", stats)
	}
}

func TestEngineManagerAggregateHealthWithNoEnabledEngines(t *testing.T) {
	manager := newMgrWithMock("disabled-engine", nil, errors.New("unused"), false)
	registry := health.NewRegistry()
	manager.RegisterHealthChecks(registry)
	registry.Refresh()
	if status, ok := registry.Status("engines"); !ok || status != health.StatusError {
		t.Fatalf("aggregate status = %q, %t; want error, true", status, ok)
	}
	if _, ok := registry.Status("engine_disabled_engine"); ok {
		t.Fatal("disabled engine has a registered dependency check")
	}
}
