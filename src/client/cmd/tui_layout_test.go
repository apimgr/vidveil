// SPDX-License-Identifier: MIT
package cmd

import (
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/terminal"
	tea "github.com/charmbracelet/bubbletea"
)

func TestRenderTUILayoutItemsUsesConfiguredColumnsAndTiles(t *testing.T) {
	layout := getTUILayoutConfig(terminal.SizeModeMassive)
	items := []string{"search", "engines", "bangs", "health"}
	lines := renderTUILayoutItems(items, 1, layout, 400, terminal.SizeModeMassive)
	if len(lines) != 1 {
		t.Fatalf("rendered %d rows, want one tiled row: %q", len(lines), lines)
	}
	for _, item := range items {
		if !strings.Contains(lines[0], item) {
			t.Errorf("tiled row %q does not contain %q", lines[0], item)
		}
	}
	if !strings.Contains(lines[0], "> engines") {
		t.Errorf("selected tile lacks selection marker: %q", lines[0])
	}
}

func TestTUISearchGridUsesColumnsAndSelectedResultSidebar(t *testing.T) {
	model := TUIModel{
		language:      "en",
		layoutConfig:  getTUILayoutConfig(terminal.SizeModeWide),
		terminalWidth: 130,
		searchResults: []TUISearchResult{
			{Title: "first", URL: "https://example.test/1", Duration: "1:00", Engine: "one"},
			{Title: "second", URL: "https://example.test/2", Duration: "2:00", Engine: "two"},
			{Title: "third", URL: "https://example.test/3", Duration: "3:00", Engine: "three"},
			{Title: "fourth", URL: "https://example.test/4", Duration: "4:00", Engine: "four"},
		},
		selectedIndex: 2,
	}
	columns, _ := tuiSearchGridDimensions(model.layoutConfig, model.terminalWidth)
	if columns < 2 {
		t.Fatalf("wide search layout has %d columns, want at least 2", columns)
	}
	var rendered strings.Builder
	model.appendSearchResultRows(&rendered, 0, len(model.searchResults), model.layoutConfig.TruncateAt)
	view := rendered.String()
	for _, expected := range []string{"first", "second", "third", "fourth", "https://example.test/3"} {
		if !strings.Contains(view, expected) {
			t.Errorf("wide search view does not contain %q: %q", expected, view)
		}
	}
}

func TestTUISearchWithoutVerticalScrollingShowsAllResults(t *testing.T) {
	model := TUIModel{
		layoutConfig:   getTUILayoutConfig(terminal.SizeModeMassive),
		terminalHeight: 10,
		searchResults:  make([]TUISearchResult, TUIDefaultMaxResults+5),
	}
	if got := model.searchResultDisplayLimit(); got != len(model.searchResults) {
		t.Fatalf("searchResultDisplayLimit() = %d, want %d", got, len(model.searchResults))
	}
	if got := visibleTUISearchResultCount(model); got != len(model.searchResults) {
		t.Fatalf("visibleTUISearchResultCount() = %d, want %d", got, len(model.searchResults))
	}
}

func TestTUIMicroCommandViewHidesHeaderAndFooter(t *testing.T) {
	model := TUIModel{
		language:      "en",
		activeView:    TUICommandEngines,
		layoutConfig:  getTUILayoutConfig(terminal.SizeModeMicro),
		terminalWidth: 30,
		viewRows:      []string{"engine-one", "engine-two"},
	}
	view := model.View()
	for _, chrome := range []string{"VidVeil —", "Esc: main menu", "view_footer"} {
		if strings.Contains(view, chrome) {
			t.Errorf("micro command view contains hidden chrome %q: %q", chrome, view)
		}
	}
}

func TestTUIMicroMenuKeepsSelectionVisibleWhileScrolling(t *testing.T) {
	model := TUIModel{
		language:       "en",
		activeView:     "menu",
		terminalWidth:  30,
		terminalHeight: 8,
		sizeMode:       terminal.SizeModeMicro,
		layoutConfig:   getTUILayoutConfig(terminal.SizeModeMicro),
	}
	for _, command := range tuiCommandOrder {
		view := model.View()
		if !strings.Contains(view, "> "+command) {
			t.Fatalf("selected command %q is outside the micro menu viewport: %q", command, view)
		}
		if strings.Contains(view, "VidVeil —") || strings.Contains(view, "menu_help") {
			t.Fatalf("micro menu rendered hidden chrome: %q", view)
		}
		if !strings.Contains(view, "?:help q:quit") {
			t.Fatalf("micro menu omits critical help and quit keys: %q", view)
		}
		updatedModel, _ := model.Update(tea.KeyMsg{Type: tea.KeyDown})
		model = updatedModel.(TUIModel)
	}
}

func TestTUIMouseWheelMovesMenuSelection(t *testing.T) {
	model := TUIModel{
		activeView:     "menu",
		terminalWidth:  30,
		terminalHeight: 8,
		layoutConfig:   getTUILayoutConfig(terminal.SizeModeMicro),
	}
	updated, _ := model.updateTUIMouse(tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	if got := updated.(TUIModel).menuIndex; got != 1 {
		t.Fatalf("mouse wheel selected menu item %d, want 1", got)
	}
}

func TestTUIMouseClickOpensMenuItem(t *testing.T) {
	model := TUIModel{
		activeView:     "menu",
		terminalWidth:  30,
		terminalHeight: 8,
		layoutConfig:   getTUILayoutConfig(terminal.SizeModeMicro),
	}
	updated, _ := model.updateTUIMouse(tea.MouseMsg{X: 1, Y: 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if got := updated.(TUIModel).activeView; got != TUICommandEngines {
		t.Fatalf("mouse click opened view %q, want %q", got, TUICommandEngines)
	}
}

func TestTUIMenuResizeKeepsSelectionVisible(t *testing.T) {
	model := TUIModel{
		activeView:   "menu",
		menuIndex:    8,
		layoutConfig: getTUILayoutConfig(terminal.SizeModeStandard),
	}
	updatedModel, _ := model.Update(tea.WindowSizeMsg{Width: 30, Height: 8})
	model = updatedModel.(TUIModel)
	if !strings.Contains(model.View(), "> update") {
		t.Fatalf("selected command was hidden after resize: %q", model.View())
	}
}

func TestTUIMenuSupportsVimGridNavigation(t *testing.T) {
	model := TUIModel{
		activeView:     "menu",
		terminalWidth:  250,
		terminalHeight: 60,
		layoutConfig:   getTUILayoutConfig(terminal.SizeModeUltrawide),
		sizeMode:       terminal.SizeModeUltrawide,
	}
	if got := tuiMenuColumns(model); got != 8 {
		t.Fatalf("ultrawide menu columns = %d, want 8", got)
	}
	for _, step := range []struct {
		key  string
		want int
	}{{"l", 1}, {"j", 9}, {"h", 8}, {"G", 9}, {"k", 1}, {"g", 0}} {
		updated, _ := model.updateTUIMenuKey(step.key)
		model = updated.(TUIModel)
		if model.menuIndex != step.want {
			t.Fatalf("menu key %q selected %d, want %d", step.key, model.menuIndex, step.want)
		}
	}
}

func TestTUISearchVimKeysTypeBeforeResultsAndNavigateGridAfter(t *testing.T) {
	model := TUIModel{activeView: TUICommandSearch, layoutConfig: getTUILayoutConfig(terminal.SizeModeWide), terminalWidth: 130}
	for _, key := range []string{"j", "h", "k", "l", "g", "G"} {
		updated, _ := model.updateSearchKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		model = updated.(TUIModel)
	}
	if model.searchQuery != "jhklgG" {
		t.Fatalf("search query after vim-key input = %q, want jhklgG", model.searchQuery)
	}
	model.searchResults = make([]TUISearchResult, 8)
	for _, key := range []string{"l", "j", "h", "k"} {
		updated, _ := model.updateSearchKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		model = updated.(TUIModel)
	}
	if model.selectedIndex != 0 {
		t.Fatalf("search grid navigation ended at %d, want 0", model.selectedIndex)
	}
}

func TestTUIMassiveCommandViewDoesNotApplyVerticalScrollLimit(t *testing.T) {
	rows := make([]string, TUIDefaultMaxResults+5)
	for index := range rows {
		rows[index] = "row-" + strconv.Itoa(index)
	}
	model := TUIModel{
		layoutConfig:   getTUILayoutConfig(terminal.SizeModeMassive),
		terminalWidth:  400,
		terminalHeight: 10,
		viewRows:       rows,
	}
	var rendered strings.Builder
	model.appendCommandRows(&rendered)
	for index := range rows {
		if !strings.Contains(rendered.String(), "row-"+strconv.Itoa(index)) {
			t.Errorf("massive command view omitted row %d", index)
		}
	}
}
