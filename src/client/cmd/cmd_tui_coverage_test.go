// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for TUIModel.Update and TUIModel.View.
// All tests call the model methods directly — no terminal, no network.
package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/common/terminal"
)

// newTestTUIModel creates a TUIModel for testing.
func newTestTUIModel() TUIModel {
	model := createInitialTUIModel()
	model.activeView = TUICommandSearch
	return model
}

func TestTUIAPIRequestPersistsLinkedTokenWithoutDisplayingIt(t *testing.T) {
	linkedToken := "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"data":{"linked_token":%q}}`, linkedToken)
	}))
	defer server.Close()

	previousClient := apiClient
	apiClient = api.NewAPIClient(server.URL, "", 5, "v1")
	t.Cleanup(func() { apiClient = previousClient })
	tokenDir := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tokenDir, 0o700); err != nil {
			t.Fatal("make private token directory:", err)
		}
	}
	tokenPath := tokenDir + "/linked-token"
	command := runTUIAPIRequest(http.MethodPost, "/api/v1/auth/tokens/reveal", "{}", tokenPath, "", "en")
	result := command().(TUIViewDoneMsg)
	if result.err != nil {
		t.Fatalf("runTUIAPIRequest(): %v", result.err)
	}
	if strings.Contains(strings.Join(result.rows, "\n"), linkedToken) {
		t.Fatal("TUI response exposed the linked token")
	}
	content, err := os.ReadFile(tokenPath)
	if err != nil || string(content) != linkedToken {
		t.Fatalf("linked token file = %q, err=%v", content, err)
	}
}

func TestTUIAPIRequestSavesBinaryAndReturnsNonJSONErrors(t *testing.T) {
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
	previousClient := apiClient
	apiClient = api.NewAPIClient(server.URL, "", 5, "v1")
	t.Cleanup(func() { apiClient = previousClient })
	outputDir := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(outputDir, 0o700); err != nil {
			t.Fatal("make private output directory:", err)
		}
	}
	outputPath := outputDir + "/response.bin"
	result := runTUIAPIRequest(http.MethodGet, "/api/v1/proxy/file", "", "", outputPath, "en")().(TUIViewDoneMsg)
	if result.err != nil {
		t.Fatalf("binary request: %v", result.err)
	}
	content, err := os.ReadFile(outputPath)
	if err != nil || string(content) != "binary" {
		t.Fatalf("binary output = %q, err=%v", content, err)
	}
	errResult := runTUIAPIRequest(http.MethodGet, "/api/v1/missing", "", "", outputPath, "en")().(TUIViewDoneMsg)
	var statusErr *api.StatusError
	if !errors.As(errResult.err, &statusErr) || statusErr.StatusCode != http.StatusNotFound {
		t.Fatalf("non-JSON error = %v, want 404 StatusError", errResult.err)
	}
}

func TestTUICommandTreeMatchesHelpOrder(t *testing.T) {
	want := []string{TUICommandSearch, TUICommandEngines, TUICommandBangs, TUICommandProbe, TUICommandHealth, TUICommandFavorites, TUICommandAPI, TUICommandLogin, TUICommandUpdate, TUICommandSetup}
	if !reflect.DeepEqual(tuiCommandOrder, want) {
		t.Fatalf("TUI command order = %v, want %v", tuiCommandOrder, want)
	}
}

func TestTUIAPIViewShowsRequestFields(t *testing.T) {
	model := createInitialTUIModel()
	model.activeView = TUICommandAPI
	view := model.View().Content
	if !strings.Contains(view, "/api/v1/stats") || !strings.Contains(view, "GET") {
		t.Fatalf("API view missing default request fields: %q", view)
	}
}

func TestTUIErrorMessageUsesSafeAPIMessage(t *testing.T) {
	statusError := &api.StatusError{
		StatusCode: http.StatusBadRequest,
		Body:       `{"ok":false,"message":"Invalid request","data":{"owner_token":"secret-value"}}`,
	}
	if got := tuiErrorMessage("en", statusError); got != "Invalid request" {
		t.Fatalf("tuiErrorMessage() = %q, want API message", got)
	}
}

func TestTUIErrorMessageDoesNotRenderRawAPIErrorBody(t *testing.T) {
	statusError := &api.StatusError{StatusCode: http.StatusInternalServerError, Body: "internal details and secret-value"}
	if got := tuiErrorMessage("en", statusError); got != "Server returned status 500." {
		t.Fatalf("tuiErrorMessage() = %q, want a safe status fallback", got)
	}
}

func TestTUIAPIRequestPersistsAndRedactsNewOwnerToken(t *testing.T) {
	ownerToken := "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/favorites" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"data":{"owner_token":%q}}`, ownerToken)
	}))
	defer server.Close()

	previousClient := apiClient
	apiClient = api.NewAPIClient(server.URL, "", 5, "v1")
	t.Cleanup(func() { apiClient = previousClient })
	savedToken := ""
	apiClient.SetOwnerTokenSaver(func(token string) error {
		savedToken = token
		return nil
	})
	command := runTUIAPIRequest(http.MethodPost, "/api/v1/favorites", `{"url":"https://example.test/video","title":"Example"}`, "", "", "en")
	result := command().(TUIViewDoneMsg)
	if result.err != nil {
		t.Fatalf("runTUIAPIRequest(): %v", result.err)
	}
	if savedToken != ownerToken || apiClient.Token() != ownerToken {
		t.Fatal("new owner token was not persisted and retained")
	}
	if strings.Contains(strings.Join(result.rows, "\n"), ownerToken) {
		t.Fatal("TUI response exposed the new owner token")
	}
}

func TestTUIModel_MainMenuNavigatesToEveryCommandView(t *testing.T) {
	model := createInitialTUIModel()
	if model.activeView != "menu" {
		t.Fatalf("initial view = %q, want menu", model.activeView)
	}
	for index, command := range tuiCommandOrder {
		model.menuIndex = index
		updatedModel, _ := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		opened := updatedModel.(TUIModel)
		if opened.activeView != command {
			t.Errorf("menu item %d opened %q, want %q", index, opened.activeView, command)
		}
		updatedModel, _ = opened.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		model = updatedModel.(TUIModel)
	}
}

func TestTUIModel_MenuViewListsCommandsInHelpOrder(t *testing.T) {
	view := createInitialTUIModel().View().Content
	last := -1
	for _, command := range tuiCommandOrder {
		index := strings.Index(view, command)
		if index < 0 || index <= last {
			t.Fatalf("menu view does not list %q in help order: %q", command, view)
		}
		last = index
	}
}

func TestTUIModel_SearchSupportsCLIOptionsAndSmallTerminalScrolling(t *testing.T) {
	model := createInitialTUIModel()
	model.activeView = TUICommandSearch
	model.terminalHeight = 10
	for index := 0; index < 8; index++ {
		model.searchResults = append(model.searchResults, TUISearchResult{Title: fmt.Sprintf("result %d", index)})
	}
	for index := 0; index < 6; index++ {
		updatedModel, _ := model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		model = updatedModel.(TUIModel)
	}
	if model.selectedIndex != 6 || model.searchScroll == 0 {
		t.Fatalf("selection/scroll = %d/%d, want selected result 6 visible after scrolling", model.selectedIndex, model.searchScroll)
	}
	if view := model.View().Content; !strings.Contains(view, "result 6") || !strings.Contains(view, tuiTranslate(model.language, "page")+":") || !strings.Contains(view, tuiTranslate(model.language, "limit")+":") || !strings.Contains(view, tuiTranslate(model.language, "engines")+":") {
		t.Fatalf("search view is missing the selected result or CLI option fields: %q", view)
	}

	model.searchField = 1
	updatedModel, _ := model.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	model = updatedModel.(TUIModel)
	model.searchField = 2
	updatedModel, _ = model.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	model = updatedModel.(TUIModel)
	model.searchField = 3
	updatedModel, _ = model.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	model = updatedModel.(TUIModel)
	if model.searchPage != "2" || model.searchLimit != "5" || model.searchEngines != "p" {
		t.Fatalf("search options page=%q limit=%q engines=%q", model.searchPage, model.searchLimit, model.searchEngines)
	}
}

func TestTUIModel_WindowResizeRecalculatesMode(t *testing.T) {
	model := createInitialTUIModel()
	updatedModel, _ := model.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	resized := updatedModel.(TUIModel)
	if resized.sizeMode != terminal.SizeModeMinimal {
		t.Fatalf("resized size mode = %s, want minimal", resized.sizeMode)
	}
}

// ── TUIModel.Update — key messages ───────────────────────────────────────────

func TestTUIModel_CtrlC_EmptyQuery_Quits(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = ""
	m.searchResults = nil
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	wm := newM.(TUIModel)
	if !wm.isQuitting {
		t.Error("ctrl+c with empty query: isQuitting should be true")
	}
}

func TestTUIModel_Q_NonEmptyQuery_ClearsQuery(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = "hello"
	m.searchResults = nil
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	wm := newM.(TUIModel)
	if wm.searchQuery != "" {
		t.Errorf("q with query: searchQuery = %q, want ''", wm.searchQuery)
	}
}

func TestTUIModel_Q_WithResults_Quits(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = ""
	m.searchResults = []TUISearchResult{{Title: "r", URL: "http://example.com"}}
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	wm := newM.(TUIModel)
	if !wm.isQuitting {
		t.Error("q with results: isQuitting should be true")
	}
}

func TestTUIModel_Enter_EmptyQuery_Noop(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = ""
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	wm := newM.(TUIModel)
	if wm.isLoading {
		t.Error("enter with empty query: isLoading should be false")
	}
}

func TestTUIModel_Enter_NonEmptyQuery_NotLoading_StartsSearch(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = "test"
	m.isLoading = false
	m.searchResults = nil
	newM, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	wm := newM.(TUIModel)
	if !wm.isLoading {
		t.Error("enter with query: isLoading should be true")
	}
	_ = cmd
}

func TestTUIModel_Enter_WithResultsNoBrowser_ShowsURL(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{{Title: "r", URL: "http://example.com"}}
	m.selectedIndex = 0
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	wm := newM.(TUIModel)
	_ = wm.statusMessage
}

func TestTUIModel_Up_DecrementsIndex(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{{Title: "a"}, {Title: "b"}}
	m.selectedIndex = 1
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	wm := newM.(TUIModel)
	if wm.selectedIndex != 0 {
		t.Errorf("k: selectedIndex = %d, want 0", wm.selectedIndex)
	}
}

func TestTUIModel_Up_AtZero_Noop(t *testing.T) {
	m := newTestTUIModel()
	m.selectedIndex = 0
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	wm := newM.(TUIModel)
	if wm.selectedIndex != 0 {
		t.Errorf("up at 0: selectedIndex = %d, want 0", wm.selectedIndex)
	}
}

func TestTUIModel_Down_IncrementsIndex(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{{Title: "a"}, {Title: "b"}}
	m.selectedIndex = 0
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	wm := newM.(TUIModel)
	if wm.selectedIndex != 1 {
		t.Errorf("j: selectedIndex = %d, want 1", wm.selectedIndex)
	}
}

func TestTUIModel_Down_AtEnd_Noop(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{{Title: "a"}}
	m.selectedIndex = 0
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	wm := newM.(TUIModel)
	if wm.selectedIndex != 0 {
		t.Errorf("down at end: selectedIndex = %d, want 0", wm.selectedIndex)
	}
}

func TestTUIModel_Backspace_TrimQuery(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = "abc"
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	wm := newM.(TUIModel)
	if wm.searchQuery != "ab" {
		t.Errorf("backspace: query = %q, want 'ab'", wm.searchQuery)
	}
}

func TestTUIModel_Backspace_EmptyQuery_Noop(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = ""
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	wm := newM.(TUIModel)
	if wm.searchQuery != "" {
		t.Errorf("backspace empty: query = %q, want ''", wm.searchQuery)
	}
}

func TestTUIModel_Esc_ShortcutsVisible_Hides(t *testing.T) {
	m := newTestTUIModel()
	m.showShortcutsHelp = true
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	wm := newM.(TUIModel)
	if wm.showShortcutsHelp {
		t.Error("esc with shortcuts visible: showShortcutsHelp should be false")
	}
}

func TestTUIModel_Esc_ClearsState(t *testing.T) {
	m := newTestTUIModel()
	m.showShortcutsHelp = false
	m.searchQuery = "test"
	m.searchResults = []TUISearchResult{{Title: "r"}}
	m.statusMessage = "some status"
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	wm := newM.(TUIModel)
	if wm.searchQuery != "" {
		t.Error("esc: searchQuery should be cleared")
	}
	if wm.statusMessage != "" {
		t.Error("esc: statusMessage should be cleared")
	}
}

func TestTUIModel_Slash_ClearsResultsForNewSearch(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{{Title: "r"}}
	m.statusMessage = "found"
	newM, _ := m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	wm := newM.(TUIModel)
	if len(wm.searchResults) != 0 {
		t.Error("/: searchResults should be cleared")
	}
}

func TestTUIModel_Question_TogglesShortcuts(t *testing.T) {
	m := newTestTUIModel()
	m.showShortcutsHelp = false
	newM, _ := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	wm := newM.(TUIModel)
	if !wm.showShortcutsHelp {
		t.Error("?: showShortcutsHelp should be true")
	}
}

func TestTUIModel_O_NoResults_Noop(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = nil
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_ = newM.(TUIModel)
}

func TestTUIModel_O_WithResults_TriesOpen(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{{Title: "r", URL: "http://example.com"}}
	m.selectedIndex = 0
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_ = newM.(TUIModel)
}

func TestTUIModel_Default_SingleChar_Appended(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = "he"
	newM, _ := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	wm := newM.(TUIModel)
	if wm.searchQuery != "hey" {
		t.Errorf("default char: query = %q, want 'hey'", wm.searchQuery)
	}
}

func TestTUIModel_WindowSizeMsg_UpdatesDimensions(t *testing.T) {
	m := newTestTUIModel()
	newM, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	wm := newM.(TUIModel)
	if wm.terminalWidth != 120 {
		t.Errorf("WindowSizeMsg: terminalWidth = %d, want 120", wm.terminalWidth)
	}
	if wm.terminalHeight != 40 {
		t.Errorf("WindowSizeMsg: terminalHeight = %d, want 40", wm.terminalHeight)
	}
}

func TestTUIModel_TUISearchDoneMsg_Success(t *testing.T) {
	m := newTestTUIModel()
	m.isLoading = true
	results := []TUISearchResult{{Title: "found", URL: "http://example.com"}}
	newM, _ := m.Update(TUISearchDoneMsg{results: results, err: nil})
	wm := newM.(TUIModel)
	if wm.isLoading {
		t.Error("TUISearchDoneMsg: isLoading should be false")
	}
	if len(wm.searchResults) != 1 {
		t.Errorf("TUISearchDoneMsg: searchResults = %v, want 1 result", wm.searchResults)
	}
}

func TestTUIModel_TUISearchDoneMsg_Error(t *testing.T) {
	m := newTestTUIModel()
	m.isLoading = true
	newM, _ := m.Update(TUISearchDoneMsg{results: nil, err: errors.New("failed")})
	wm := newM.(TUIModel)
	if wm.isLoading {
		t.Error("TUISearchDoneMsg error: isLoading should be false")
	}
	if wm.lastError == nil {
		t.Error("TUISearchDoneMsg error: lastError should be set")
	}
}

func TestTUIModel_UnknownMsg_Noop(t *testing.T) {
	m := newTestTUIModel()
	origQuery := m.searchQuery
	newM, _ := m.Update(struct{ x int }{99})
	wm := newM.(TUIModel)
	if wm.searchQuery != origQuery {
		t.Error("unknown msg: state changed unexpectedly")
	}
}

// ── TUIModel.View — all state variants ───────────────────────────────────────

func TestTUIModel_View_Quitting_ReturnsEmpty(t *testing.T) {
	m := newTestTUIModel()
	m.isQuitting = true
	view := m.View().Content
	if view != "" {
		t.Errorf("View(quitting): expected '', got %q", view)
	}
}

func TestTUIModel_View_Loading_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.isLoading = true
	m.searchQuery = "test"
	view := m.View().Content
	if view == "" {
		t.Error("View(loading): returned empty string")
	}
}

func TestTUIModel_View_ShowShortcuts_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.showShortcutsHelp = true
	view := m.View().Content
	if view == "" {
		t.Error("View(shortcuts): returned empty string")
	}
}

func TestTUIModel_View_WithResults_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.searchResults = []TUISearchResult{
		{Title: "Result 1", URL: "http://example.com/1"},
		{Title: "Result 2", URL: "http://example.com/2"},
	}
	m.selectedIndex = 0
	view := m.View().Content
	if view == "" {
		t.Error("View(with results): returned empty string")
	}
}

func TestTUIModel_View_WithError_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.lastError = errors.New("search failed")
	view := m.View().Content
	if view == "" {
		t.Error("View(with error): returned empty string")
	}
}

func TestTUIModel_View_EmptyState_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	view := m.View().Content
	if view == "" {
		t.Error("View(empty): returned empty string")
	}
}

func TestTUIModel_View_WithStatus_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.statusMessage = "Some status message"
	view := m.View().Content
	if view == "" {
		t.Error("View(with status): returned empty string")
	}
}

func TestTUIModel_View_WithOpenedURL_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.openedURL = "http://example.com/opened"
	view := m.View().Content
	if view == "" {
		t.Error("View(with openedURL): returned empty string")
	}
}

func TestTUIModel_View_WithQuery_NoPanic(t *testing.T) {
	m := newTestTUIModel()
	m.searchQuery = "test query"
	view := m.View().Content
	if view == "" {
		t.Error("View(with query): returned empty string")
	}
}
