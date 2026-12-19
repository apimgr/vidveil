// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI command-to-screen coverage.
//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"
)

func TestBuildMaterial3ThemeUsesToolkitColorsAndSystemMode(t *testing.T) {
	const defaultSeed uint32 = 0x6750A4
	want := material3.New(widget.Hex(defaultSeed))
	if theme.DetectSystemDark() {
		want = material3.NewDark(widget.Hex(defaultSeed))
	}
	got := buildMaterial3Theme()
	if got.IsDark() != want.IsDark() || got.Colors != want.Colors {
		t.Fatalf("buildMaterial3Theme() = %#v, want toolkit default in system mode %#v", got, want)
	}
}

func TestGUIHasOneScreenForEveryServerFacingCLICommandInHelpOrder(t *testing.T) {
	want := []string{"search", "engines", "bangs", "probe", "health", "favorites", "api", "login", "update", "setup"}
	if !reflect.DeepEqual(guiCommandScreens, want) {
		t.Fatalf("GUI command screens = %v, want CLI help order %v", guiCommandScreens, want)
	}
}

func TestGUIErrorMessageUsesCanonicalAPIMessageAndRedactsTokens(t *testing.T) {
	message := guiErrorMessage("en", &api.StatusError{
		StatusCode: http.StatusBadRequest,
		Body:       `{"ok":false,"error":"VALIDATION_FAILED","message":"Check input: query","details":{"owner_token":"secret-value"}}`,
	})
	if message != "Check input: query" {
		t.Fatalf("GUI error message = %q, want canonical message", message)
	}
	if strings.Contains(message, "secret-value") || strings.Contains(message, "VALIDATION_FAILED") {
		t.Fatalf("GUI error message exposed API details: %q", message)
	}
}

func TestGUIAPIRequestPersistsAndRedactsNewOwnerToken(t *testing.T) {
	ownerToken := "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/favorites" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"data":{"owner_token":%q}}`, ownerToken)
	}))
	defer server.Close()

	savedToken := ""
	session := &guiSession{cfg: &GUIConfig{Language: "en"}, api: api.NewAPIClient(server.URL, "", 5, "v1")}
	session.api.SetOwnerTokenSaver(func(token string) error {
		savedToken = token
		return nil
	})
	rows, err := session.requestAPIRoute(http.MethodPost, "/api/v1/favorites", `{"url":"https://example.test/video","title":"Example"}`, "", "")
	if err != nil {
		t.Fatalf("requestAPIRoute(): %v", err)
	}
	if savedToken != ownerToken || session.api.Token() != ownerToken {
		t.Fatal("new owner token was not persisted and retained")
	}
	if strings.Contains(strings.Join(rows, "\n"), ownerToken) {
		t.Fatal("GUI response exposed the new owner token")
	}
}

func TestGUIAPIRequestPersistsLinkedTokenWithoutDisplayingIt(t *testing.T) {
	linkedToken := "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"data":{"linked_token":%q}}`, linkedToken)
	}))
	defer server.Close()

	tokenPath := privateGUIOutputPath(t, "linked-token")
	session := &guiSession{cfg: &GUIConfig{Language: "en"}, api: api.NewAPIClient(server.URL, "", 5, "v1")}
	rows, err := session.requestAPIRoute(http.MethodPost, "/api/v1/auth/tokens/reveal", "{}", tokenPath, "")
	if err != nil {
		t.Fatalf("requestAPIRoute(): %v", err)
	}
	if strings.Contains(strings.Join(rows, "\n"), linkedToken) {
		t.Fatal("GUI response exposed the linked token")
	}
	content, err := os.ReadFile(tokenPath)
	if err != nil || string(content) != linkedToken {
		t.Fatalf("linked token file = %q, err=%v", content, err)
	}
}

func TestGUIAPIRequestSavesBinaryAndReturnsNonJSONErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/missing" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, "missing")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = fmt.Fprint(w, "binary")
	}))
	defer server.Close()
	session := &guiSession{cfg: &GUIConfig{Language: "en"}, api: api.NewAPIClient(server.URL, "", 5, "v1")}
	outputPath := privateGUIOutputPath(t, "response.bin")
	rows, err := session.requestAPIRoute(http.MethodGet, "/api/v1/proxy/file", "", "", outputPath)
	if err != nil {
		t.Fatalf("binary request: %v", err)
	}
	content, err := os.ReadFile(outputPath)
	if err != nil || string(content) != "binary" {
		t.Fatalf("binary output = %q, err=%v", content, err)
	}
	if strings.Contains(strings.Join(rows, "\n"), "binary response") {
		t.Fatal("GUI only reported binary content instead of saving it")
	}
	_, err = session.requestAPIRoute(http.MethodGet, "/api/v1/missing", "", "", outputPath)
	var statusErr *api.StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusNotFound {
		t.Fatalf("non-JSON error = %v, want 404 StatusError", err)
	}
}

func privateGUIOutputPath(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatalf("secure GUI test output directory: %v", err)
	}
	return filepath.Join(dir, name)
}

func TestGUIUsesConfiguredLocaleForLabels(t *testing.T) {
	session := &guiSession{cfg: &GUIConfig{Language: "es"}}
	if got := session.translate("screen.search"); got != "Buscar" {
		t.Fatalf("Spanish search label = %q, want Buscar", got)
	}
}

func TestGUISetupChecksServerAndOnlyChecksConfiguredToken(t *testing.T) {
	tokenChecks := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/server/healthz":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/version":
			_, _ = fmt.Fprint(w, `{"ok":true,"version":"1.2.3"}`)
		case "/api/v1/server/auth/check":
			tokenChecks++
			if r.Header.Get("Authorization") != "Bearer valid-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"ok":true,"data":{"kind":"server"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	session := &guiSession{cfg: &GUIConfig{Language: "en", APIVersion: "v1"}}
	_, version, err := session.validateServerConnection(server.URL, "")
	if err != nil || version == nil || version.Version != "1.2.3" {
		t.Fatalf("connection without token: version=%#v err=%v", version, err)
	}
	if tokenChecks != 0 {
		t.Fatalf("auth check count without token = %d, want 0", tokenChecks)
	}
	if _, _, err := session.validateServerConnection(server.URL, "valid-token"); err != nil {
		t.Fatalf("connection with valid token: %v", err)
	}
	if tokenChecks != 1 {
		t.Fatalf("auth check count with token = %d, want 1", tokenChecks)
	}
}
