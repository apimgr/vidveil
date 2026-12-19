// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - TUI Command
package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/client/browser"
	clienttui "github.com/apimgr/vidveil/src/client/tui"
	"github.com/apimgr/vidveil/src/common/display"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/common/theme"
)

// TUI display constants
// Per AI.md PART 1: No magic numbers - use named constants
const (
	TUIDefaultMaxResults   = 10
	TUIReservedSpaceForUI  = 10
	TUIDefaultTheme        = "dark"
	TUICommandSearch       = "search"
	TUICommandHealth       = "health"
	TUICommandEngines      = "engines"
	TUICommandBangs        = "bangs"
	TUICommandFavorites    = "favorites"
	TUICommandAPI          = "api"
	TUICommandProbe        = "probe"
	TUICommandLogin        = "login"
	TUICommandUpdate       = "update"
	TUICommandSetup        = "setup"
	TUIAPIResponseMaxBytes = 32768
)

var tuiCommandOrder = []string{TUICommandSearch, TUICommandEngines, TUICommandBangs, TUICommandProbe, TUICommandHealth, TUICommandFavorites, TUICommandAPI, TUICommandLogin, TUICommandUpdate, TUICommandSetup}

var (
	tuiCtrlCKeyBinding = key.NewBinding(key.WithKeys("ctrl+c"))
	tuiQuitKeyBinding  = key.NewBinding(key.WithKeys("q"))
)

func tuiTranslate(locale, key string) string {
	return i18n.Translate(locale, "tui."+key)
}

func tuiErrorMessage(language string, err error) string {
	if err == nil {
		return ""
	}
	var statusError *api.StatusError
	if errors.As(err, &statusError) {
		body, redactErr := api.RedactTokenFields([]byte(statusError.Body))
		if redactErr == nil {
			var response struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(body, &response) == nil && response.Message != "" {
				return response.Message
			}
		}
		return i18n.TranslateFormat(language, "cli.error.server_status", "status", statusError.StatusCode)
	}
	return err.Error()
}

// TUIStyles holds lipgloss styles derived from theme.ColorPalette
// Per AI.md PART 32: TUI Styles from Palette
// Per AI.md PART 1: Type names MUST be specific
type TUIStyles struct {
	Base     lipgloss.Style
	Title    lipgloss.Style
	Input    lipgloss.Style
	Result   lipgloss.Style
	Selected lipgloss.Style
	Help     lipgloss.Style
	Status   lipgloss.Style
	Error    lipgloss.Style
	Warning  lipgloss.Style
	Muted    lipgloss.Style
	Border   lipgloss.Style
}

type TUILayoutConfig = clienttui.LayoutConfig

// createTUIStylesFromTerminalPalette creates TUIStyles from the ANSI-mapped
// theme.TerminalPalette — see AI.md PART 16 "CLI/TUI Color Mapping".
func createTUIStylesFromTerminalPalette(palette theme.TerminalPalette) TUIStyles {
	return TUIStyles{
		Base: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Foreground)),
		Title: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Primary)).
			Bold(true).
			Padding(0, 1),
		Input: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Foreground)).
			Padding(0, 1),
		Result: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Foreground)),
		Selected: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Info)).
			Bold(true),
		Help: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Muted)),
		Status: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Success)),
		Error: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Error)),
		Warning: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Warning)),
		Muted: lipgloss.NewStyle().
			Foreground(lipgloss.Color(palette.Muted)),
		Border: lipgloss.NewStyle().
			BorderForeground(lipgloss.Color(palette.Border)),
	}
}

// getTUILayoutConfig returns layout config for a terminal.SizeMode
// Per AI.md PART 32: Responsive Layout
// Per AI.md PART 1: Function names MUST reveal intent
func getTUILayoutConfig(sizeMode terminal.SizeMode) TUILayoutConfig {
	return clienttui.GetLayoutConfig(sizeMode)
}

// Global TUI styles - initialized on startup
// Per AI.md PART 1: Variable names must be specific
var tuiStyles TUIStyles

// TUIModel represents the TUI application state
// Per AI.md PART 1: Type names MUST be specific - "model" is ambiguous
type TUIModel struct {
	language          string
	activeView        string
	menuIndex         int
	menuScroll        int
	viewRows          []string
	viewScroll        int
	loginServerURL    string
	loginToken        string
	loginField        int
	probeEngines      string
	probeQuery        string
	probeVerbose      bool
	engineFilter      string
	bangFilter        string
	viewLoading       bool
	showHelp          bool
	searchQuery       string
	searchField       int
	searchScroll      int
	searchPage        string
	searchLimit       string
	searchEngines     string
	searchResults     []TUISearchResult
	selectedIndex     int
	lastError         error
	isLoading         bool
	terminalWidth     int
	terminalHeight    int
	isQuitting        bool
	sizeMode          terminal.SizeMode
	layoutConfig      TUILayoutConfig
	statusMessage     string
	openedURL         string
	showShortcutsHelp bool
	setupRequested    bool
	utilityMode       string
	utilityField      int
	utilityValues     [4]string
	apiMethod         string
	apiPath           string
	apiBody           string
	apiTokenFile      string
	apiOutputFile     string
	apiField          int
}

// TUISearchResult represents a single search result in TUI
// Per AI.md PART 1: Type names MUST be specific - "searchResult" is ambiguous
type TUISearchResult struct {
	Title    string
	URL      string
	Duration string
	Engine   string
}

// TUISearchDoneMsg is sent when search completes
// Per AI.md PART 1: Type names MUST be specific - "searchDoneMsg" is ambiguous
type TUISearchDoneMsg struct {
	results []TUISearchResult
	err     error
}

type TUIViewDoneMsg struct {
	view string
	rows []string
	err  error
}

// createInitialTUIModel creates the initial TUI model
// Per AI.md PART 1: Function names MUST reveal intent - "initialModel" is ambiguous
func createInitialTUIModel() TUIModel {
	// Initialize styles from the ANSI palette required by AI.md PART 32.
	themeMode := TUIDefaultTheme
	if cliConfig != nil && cliConfig.TUI.Theme != "" {
		themeMode = cliConfig.TUI.Theme
	}
	themeMode = theme.ResolveTerminalTheme(themeMode)
	tuiStyles = createTUIStylesFromTerminalPalette(theme.GetTerminalPalette(themeMode))

	// Get initial terminal size and layout config
	termSize := terminal.GetTerminalSize()
	layoutConfig := getTUILayoutConfig(termSize.Mode)

	return TUIModel{
		language:     resolveCLILanguage(),
		activeView:   "menu",
		engineFilter: "all",
		loginServerURL: func() string {
			if cliConfig != nil {
				return cliConfig.Server.Address
			}
			return ""
		}(),
		probeQuery:     ProbeDefaultTestQuery,
		probeEngines:   "*",
		apiMethod:      http.MethodGet,
		apiPath:        "/api/v1/stats",
		searchQuery:    "",
		searchResults:  nil,
		terminalWidth:  termSize.Cols,
		terminalHeight: termSize.Rows,
		sizeMode:       termSize.Mode,
		layoutConfig:   layoutConfig,
	}
}

// Init implements tea.Model
func (m TUIModel) Init() tea.Cmd {
	return nil
}

// Update implements tea.Model
func (m TUIModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m.updateTUIKey(msg)
	case tea.PasteMsg:
		return m.updateTUIText(msg.Content)
	case tea.WindowSizeMsg:
		return m.updateTUIWindowSize(msg)
	case tea.MouseWheelMsg:
		return m.updateTUIMouseWheel(msg.Mouse())
	case tea.MouseClickMsg:
		return m.updateTUIMouseClick(msg.Mouse())
	case TUISearchDoneMsg:
		m.isLoading, m.searchResults, m.lastError, m.selectedIndex = false, msg.results, msg.err, 0
	case TUIViewDoneMsg:
		if msg.view != m.activeView {
			return m, nil
		}
		m.viewLoading, m.viewRows, m.lastError = false, msg.rows, msg.err
		if msg.err == nil {
			m.statusMessage = tuiTranslate(m.language, "completed")
		}
	}
	return m, nil
}

func (m TUIModel) updateTUIText(content string) (tea.Model, tea.Cmd) {
	switch m.activeView {
	case TUICommandSearch:
		m = m.updateSearchCharacter(filterTUIInput(content, false))
	case TUICommandProbe:
		m.appendProbeCharacter(filterTUIInput(content, false))
	case TUICommandLogin:
		m.appendLoginCharacter(filterTUIInput(content, false))
	case TUICommandAPI:
		m.appendAPICharacter(filterTUIInput(content, m.apiField == 2))
	case TUICommandFavorites:
		if m.utilityMode == "add" || m.utilityMode == "remove" {
			m.utilityValues[m.utilityField] += filterTUIInput(content, false)
		}
	}
	return m, nil
}

func filterTUIInput(value string, allowLineBreaks bool) string {
	return strings.Map(func(character rune) rune {
		if allowLineBreaks && (character == '\n' || character == '\r' || character == '\t') {
			return character
		}
		if unicode.IsControl(character) {
			return -1
		}
		return character
	}, value)
}

func (m TUIModel) updateTUIWindowSize(msg tea.WindowSizeMsg) (tea.Model, tea.Cmd) {
	m.terminalWidth, m.terminalHeight = msg.Width, msg.Height
	m.sizeMode = terminal.GetSizeMode(msg.Width, msg.Height)
	m.layoutConfig = getTUILayoutConfig(m.sizeMode)
	ensureTUISearchSelectionVisible(&m)
	ensureTUIMenuSelectionVisible(&m)
	return m, nil
}

func (m TUIModel) updateTUIKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if model, cmd, handled := m.updateTUIHelpKey(msg.String()); handled {
		return model, cmd
	}
	if model, cmd, handled := m.updateTUIQuitKey(msg); handled {
		return model, cmd
	}
	if m.activeView == "menu" {
		return m.updateTUIMenuKey(msg.String())
	}
	if model, cmd, handled := m.updateTUIEscapeKey(msg.String()); handled {
		return model, cmd
	}
	if m.activeView != TUICommandSearch {
		return m.updateCommandViewKey(msg)
	}
	return m.updateSearchKey(msg)
}

func (m TUIModel) updateTUIHelpKey(key string) (tea.Model, tea.Cmd, bool) {
	if key == "?" {
		if m.activeView == TUICommandSearch {
			m.showShortcutsHelp = !m.showShortcutsHelp
		} else {
			m.showHelp = !m.showHelp
		}
		return m, nil, true
	}
	if key == "esc" && m.showHelp {
		m.showHelp = false
		return m, nil, true
	}
	if key == "esc" && m.showShortcutsHelp {
		m.showShortcutsHelp = false
		return m, nil, true
	}
	return m, nil, false
}

func (m TUIModel) updateTUIQuitKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if m.activeView == "menu" {
		return m, nil, false
	}
	if m.activeView == TUICommandProbe || m.activeView == TUICommandLogin || m.activeView == TUICommandAPI {
		return m, nil, false
	}
	quit := key.Matches(msg, tuiCtrlCKeyBinding) || (key.Matches(msg, tuiQuitKeyBinding) && m.activeView != TUICommandSearch)
	if !quit {
		return m, nil, false
	}
	m.isQuitting = true
	return m, tea.Quit, true
}

func (m TUIModel) updateTUIMenuKey(key string) (tea.Model, tea.Cmd) {
	columns := tuiMenuColumns(m)
	switch key {
	case "ctrl+c", "q":
		m.isQuitting = true
		return m, tea.Quit
	case "up", "k":
		m.menuIndex = moveTUISelection(m.menuIndex, -columns, len(tuiCommandOrder))
	case "down", "j":
		m.menuIndex = moveTUISelection(m.menuIndex, columns, len(tuiCommandOrder))
	case "left", "h":
		if m.menuIndex%columns > 0 {
			m.menuIndex = moveTUISelection(m.menuIndex, -1, len(tuiCommandOrder))
		}
	case "right", "l":
		if m.menuIndex%columns < columns-1 {
			m.menuIndex = moveTUISelection(m.menuIndex, 1, len(tuiCommandOrder))
		}
	case "g":
		m.menuIndex = 0
	case "G":
		m.menuIndex = len(tuiCommandOrder) - 1
	case "enter":
		return m.enterTUICommandView()
	}
	ensureTUIMenuSelectionVisible(&m)
	return m, nil
}

func (m TUIModel) enterTUICommandView() (tea.Model, tea.Cmd) {
	m.activeView = tuiCommandOrder[m.menuIndex]
	m.viewRows, m.lastError, m.statusMessage = nil, nil, ""
	if m.activeView == TUICommandSetup {
		m.setupRequested = true
		return m, tea.Quit
	}
	if tuiViewLoadsOnEnter(m.activeView) {
		m.viewLoading = true
		return m, loadTUIView(m.activeView, m.language)
	}
	return m, nil
}

func tuiViewLoadsOnEnter(view string) bool {
	switch view {
	case TUICommandEngines, TUICommandBangs, TUICommandHealth, TUICommandFavorites, TUICommandUpdate:
		return true
	default:
		return false
	}
}

func (m TUIModel) updateTUIEscapeKey(key string) (tea.Model, tea.Cmd, bool) {
	if key != "esc" {
		return m, nil, false
	}
	if m.activeView == TUICommandSearch && (m.searchQuery != "" || len(m.searchResults) > 0) {
		m.searchQuery, m.searchResults = "", nil
		m.lastError, m.statusMessage, m.openedURL = nil, "", ""
		return m, nil, true
	}
	m.activeView = "menu"
	m.viewLoading, m.lastError, m.statusMessage = false, nil, ""
	return m, nil, true
}

func (m TUIModel) updateSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "ctrl+c", "q":
		return m.updateSearchQuitKey()
	case "enter":
		return m.updateSearchEnterKey()
	case "up", "down", "home", "end", "pageup", "pagedown":
		return m.updateSearchNavigationKey(key), nil
	case "k", "j", "h", "l", "g", "G":
		if len(m.searchResults) > 0 {
			return m.updateSearchNavigationKey(key), nil
		}
		return m.updateSearchCharacter(key), nil
	case "backspace", "tab":
		return m.updateSearchInputKey(key), nil
	case "/":
		m.searchResults, m.selectedIndex, m.searchField = nil, 0, 0
		m.statusMessage, m.openedURL = "", ""
		return m, nil
	case "o":
		return m.openSelectedSearchResult(false), nil
	default:
		return m.updateSearchCharacter(msg.Text), nil
	}
}

func (m TUIModel) updateSearchQuitKey() (tea.Model, tea.Cmd) {
	if m.searchQuery == "" || len(m.searchResults) > 0 {
		m.isQuitting = true
		return m, tea.Quit
	}
	m.searchQuery, m.searchResults = "", nil
	return m, nil
}

func (m TUIModel) updateSearchEnterKey() (tea.Model, tea.Cmd) {
	if m.searchQuery != "" && !m.isLoading && len(m.searchResults) == 0 {
		page, _ := strconv.Atoi(m.searchPage)
		limit, _ := strconv.Atoi(m.searchLimit)
		var engines []string
		if strings.TrimSpace(m.searchEngines) != "" {
			engines = strings.Split(m.searchEngines, ",")
		}
		m.isLoading, m.statusMessage = true, ""
		return m, executeTUISearchWithOptions(m.searchQuery, page, limit, engines)
	}
	if len(m.searchResults) > 0 && m.selectedIndex < len(m.searchResults) {
		return m.openSelectedSearchResult(true), nil
	}
	return m, nil
}

func (m TUIModel) openSelectedSearchResult(showURLWhenUnavailable bool) TUIModel {
	if len(m.searchResults) == 0 || m.selectedIndex >= len(m.searchResults) {
		return m
	}
	selectedURL := m.searchResults[m.selectedIndex].URL
	if !browser.CanOpenBrowser() {
		if showURLWhenUnavailable {
			m.statusMessage = i18n.TranslateFormat(m.language, "tui.url", "url", selectedURL)
		}
		return m
	}
	if err := browser.OpenURL(selectedURL); err != nil {
		m.lastError = err
		return m
	}
	if showURLWhenUnavailable {
		m.openedURL = selectedURL
	}
	m.statusMessage = tuiTranslate(m.language, "opened_browser")
	return m
}

func (m TUIModel) updateSearchNavigationKey(key string) TUIModel {
	columns, _ := tuiSearchGridDimensions(m.layoutConfig, m.terminalWidth)
	switch key {
	case "up", "k":
		m.selectedIndex = moveTUISelection(m.selectedIndex, -columns, len(m.searchResults))
	case "down", "j":
		m.selectedIndex = moveTUISelection(m.selectedIndex, columns, len(m.searchResults))
	case "left", "h":
		if m.selectedIndex%columns > 0 {
			m.selectedIndex = moveTUISelection(m.selectedIndex, -1, len(m.searchResults))
		}
	case "right", "l":
		if m.selectedIndex%columns < columns-1 {
			m.selectedIndex = moveTUISelection(m.selectedIndex, 1, len(m.searchResults))
		}
	case "g":
		if len(m.searchResults) > 0 {
			m.selectedIndex, m.searchScroll = 0, 0
		}
	case "G":
		if len(m.searchResults) > 0 {
			m.selectedIndex = len(m.searchResults) - 1
		}
	case "home":
		m.selectedIndex, m.searchScroll = 0, 0
	case "end":
		m.selectedIndex = len(m.searchResults) - 1
	case "pageup":
		m.selectedIndex -= 10
		if m.selectedIndex < 0 {
			m.selectedIndex = 0
		}
	case "pagedown":
		m.selectedIndex += 10
		if m.selectedIndex >= len(m.searchResults) {
			m.selectedIndex = len(m.searchResults) - 1
		}
	}
	if key != "g" && key != "home" && (key != "G" || len(m.searchResults) > 0) {
		ensureTUISearchSelectionVisible(&m)
	}
	return m
}

func (m TUIModel) updateSearchInputKey(key string) TUIModel {
	if key == "tab" {
		m.searchField = (m.searchField + 1) % 4
		return m
	}
	switch m.searchField {
	case 0:
		m.searchQuery = removeLastSearchCharacter(m.searchQuery)
	case 1:
		m.searchPage = removeLastSearchCharacter(m.searchPage)
	case 2:
		m.searchLimit = removeLastSearchCharacter(m.searchLimit)
	case 3:
		m.searchEngines = removeLastSearchCharacter(m.searchEngines)
	}
	return m
}

func removeLastSearchCharacter(value string) string {
	if len(value) == 0 {
		return value
	}
	_, size := utf8.DecodeLastRuneInString(value)
	return value[:len(value)-size]
}

func (m TUIModel) updateSearchCharacter(character string) TUIModel {
	if character == "" {
		return m
	}
	switch m.searchField {
	case 0:
		m.searchQuery += character
	case 1:
		if isSearchDigits(character) {
			m.searchPage += character
		}
	case 2:
		if isSearchDigits(character) {
			m.searchLimit += character
		}
	case 3:
		m.searchEngines += character
	}
	return m
}

func isSearchDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

// View implements tea.Model
// Per AI.md PART 32: Responsive Layout based on SizeMode
func (m TUIModel) View() tea.View {
	var content string
	if m.isQuitting {
		content = ""
	} else if m.activeView == "menu" {
		content = m.viewMenu()
	} else if m.activeView == TUICommandSearch {
		content = m.viewSearch()
	} else {
		content = m.viewCommand()
	}
	view := tea.NewView(content)
	view.AltScreen = true
	if tuiMouseSupported() {
		view.MouseMode = tea.MouseModeCellMotion
	}
	return view
}

func (m TUIModel) viewMenu() string {
	var builder strings.Builder
	if m.layoutConfig.ShowHeader {
		builder.WriteString(tuiStyles.Title.Render("VidVeil "+tuiSymbol("-", "—")+" "+tuiTranslate(m.language, "main_menu")) + "\n\n")
	}
	commands := make([]string, len(tuiCommandOrder))
	copy(commands, tuiCommandOrder)
	layout := m.layoutConfig
	layout.ShowSidebar = false
	columns := tuiMenuColumns(m)
	start := m.menuScroll * columns
	if start > len(commands) {
		start = len(commands)
	}
	end := start + tuiMenuVisibleRows(m)*columns
	if end > len(commands) {
		end = len(commands)
	}
	selected := m.menuIndex - start
	for _, line := range renderTUILayoutItems(commands[start:end], selected, layout, m.terminalWidth, m.sizeMode) {
		builder.WriteString(line + "\n")
	}
	if m.layoutConfig.ShowFooter {
		builder.WriteString("\n" + tuiTranslate(m.language, "menu_help"))
		if m.showHelp {
			builder.WriteString("\n" + tuiTranslate(m.language, "menu_help_detail"))
		}
	} else if m.sizeMode == terminal.SizeModeMicro {
		builder.WriteString("\n" + tuiTranslate(m.language, "micro_help"))
		if m.showHelp {
			builder.WriteString("\n" + tuiTranslate(m.language, "micro_help_detail"))
		}
	}
	return builder.String()
}

func tuiMenuVisibleRows(model TUIModel) int {
	if model.terminalHeight < 1 {
		return len(tuiCommandOrder)
	}
	rows := model.terminalHeight
	if model.layoutConfig.ShowHeader {
		rows -= 2
	}
	if model.layoutConfig.ShowFooter {
		rows -= 2
	} else if model.sizeMode == terminal.SizeModeMicro {
		rows--
	}
	rows--
	if rows < 1 {
		return 1
	}
	return rows
}

func ensureTUIMenuSelectionVisible(model *TUIModel) {
	if model == nil || model.activeView != "menu" {
		return
	}
	columns := tuiMenuColumns(*model)
	visibleRows := tuiMenuVisibleRows(*model)
	selectedRow := model.menuIndex / columns
	if selectedRow < model.menuScroll {
		model.menuScroll = selectedRow
	}
	if selectedRow >= model.menuScroll+visibleRows {
		model.menuScroll = selectedRow - visibleRows + 1
	}
	maxScroll := (len(tuiCommandOrder)-1)/columns - visibleRows + 1
	if maxScroll < 0 {
		maxScroll = 0
	}
	if model.menuScroll > maxScroll {
		model.menuScroll = maxScroll
	}
}

func tuiMenuColumns(model TUIModel) int {
	layout := model.layoutConfig
	layout.ShowSidebar = false
	columns, _ := tuiSearchGridDimensions(layout, model.terminalWidth)
	return max(columns, 1)
}

func moveTUISelection(index, offset, count int) int {
	candidate := index + offset
	if candidate < 0 || candidate >= count {
		return index
	}
	return candidate
}

func (m TUIModel) viewCommand() string {
	var builder strings.Builder
	title := tuiTranslate(m.language, "screen."+m.activeView)
	if m.layoutConfig.ShowHeader {
		builder.WriteString(tuiStyles.Title.Render("VidVeil "+tuiSymbol("-", "—")+" "+title) + "\n\n")
	}
	m.appendCommandStatus(&builder)
	m.appendCommandRows(&builder)
	m.appendCommandDetails(&builder)
	if m.layoutConfig.ShowFooter {
		builder.WriteString("\n" + tuiTranslate(m.language, "view_footer"))
		if m.showHelp {
			builder.WriteString("\n" + tuiTranslate(m.language, "view_help_detail"))
		}
	}
	return builder.String()
}

func (m TUIModel) appendCommandStatus(builder *strings.Builder) {
	if m.viewLoading {
		builder.WriteString(tuiStyles.Status.Render(tuiTranslate(m.language, "loading")) + "\n")
	}
	if m.lastError != nil {
		builder.WriteString(tuiStyles.Error.Render(tuiErrorMessage(m.language, m.lastError)) + "\n")
	}
}

func (m TUIModel) appendCommandRows(builder *strings.Builder) {
	rows := make([]string, 0, len(m.viewRows))
	for index, row := range m.viewRows {
		if index < m.viewScroll {
			continue
		}
		if m.layoutConfig.VerticalScroll && m.terminalHeight > 0 && index >= m.viewScroll+m.terminalHeight-TUIReservedSpaceForUI {
			break
		}
		if m.skipCommandViewRow(row) {
			continue
		}
		rows = append(rows, row)
	}
	layout := m.layoutConfig
	layout.ShowSidebar = false
	for _, row := range renderTUILayoutItems(rows, -1, layout, m.terminalWidth, m.sizeMode) {
		builder.WriteString(row + "\n")
	}
}

func (m TUIModel) skipCommandViewRow(row string) bool {
	if m.activeView == TUICommandEngines && m.engineFilter == "enabled" && !strings.Contains(row, "enabled=true") {
		return true
	}
	if m.activeView == TUICommandEngines && m.engineFilter == "disabled" && !strings.Contains(row, "enabled=false") {
		return true
	}
	return m.activeView == TUICommandBangs && m.bangFilter != "" && !strings.Contains(strings.ToLower(row), strings.ToLower(m.bangFilter))
}

func (m TUIModel) appendCommandDetails(builder *strings.Builder) {
	switch m.activeView {
	case TUICommandProbe:
		m.appendProbeDetails(builder)
	case TUICommandLogin:
		m.appendLoginDetails(builder)
	case TUICommandHealth:
		builder.WriteString(tuiTranslate(m.language, "health_instructions"))
	case TUICommandFavorites:
		m.appendFavoritesDetails(builder)
	case TUICommandAPI:
		m.appendAPIDetails(builder)
	case TUICommandUpdate:
		builder.WriteString(tuiTranslate(m.language, "update_instructions"))
	case TUICommandSetup:
		builder.WriteString(tuiTranslate(m.language, "setup_instructions"))
	default:
		m.appendListViewDetails(builder)
	}
}

func (m TUIModel) appendProbeDetails(builder *strings.Builder) {
	verbose := tuiTranslate(m.language, "off")
	if m.probeVerbose {
		verbose = tuiTranslate(m.language, "on")
	}
	builder.WriteString(tuiTranslate(m.language, "engines") + ": " + m.probeEngines + "\n" + tuiTranslate(m.language, "query") + ": " + m.probeQuery + "\n" + tuiTranslate(m.language, "verbose") + ": " + verbose + "\n" + tuiTranslate(m.language, "probe_instructions"))
}

func (m TUIModel) appendLoginDetails(builder *strings.Builder) {
	serverPrefix, tokenPrefix := "  ", "  "
	if m.loginField == 0 {
		serverPrefix = "> "
	} else {
		tokenPrefix = "> "
	}
	builder.WriteString(serverPrefix + tuiTranslate(m.language, "server_url") + ": " + m.loginServerURL + "\n")
	builder.WriteString(tokenPrefix + tuiTranslate(m.language, "api_token") + ": " + strings.Repeat(tuiSymbol("*", "•"), len(m.loginToken)) + "\n" + tuiTranslate(m.language, "login_instructions"))
}

func (m TUIModel) appendFavoritesDetails(builder *strings.Builder) {
	builder.WriteString(tuiTranslate(m.language, "favorites_instructions") + "\n")
	switch m.utilityMode {
	case "add":
		m.appendFavoriteAddFields(builder)
	case "remove":
		builder.WriteString(tuiTranslate(m.language, "favorite_id") + ": " + m.utilityValues[0] + "_\n")
	}
}

func (m TUIModel) appendFavoriteAddFields(builder *strings.Builder) {
	labels := []string{"favorite_url", "favorite_title", "favorite_thumbnail", "favorite_source"}
	for index, label := range labels {
		prefix, value := "  ", m.utilityValues[index]
		if index == m.utilityField {
			prefix, value = "> ", value+"_"
		}
		builder.WriteString(prefix + tuiTranslate(m.language, label) + ": " + value + "\n")
	}
}

func (m TUIModel) appendAPIDetails(builder *strings.Builder) {
	apiFields := []struct{ label, value string }{
		{tuiTranslate(m.language, "api_method"), m.apiMethod},
		{tuiTranslate(m.language, "api_path"), m.apiPath},
		{tuiTranslate(m.language, "api_body"), m.apiBody},
		{tuiTranslate(m.language, "api_token_file"), m.apiTokenFile},
		{tuiTranslate(m.language, "api_output_file"), m.apiOutputFile},
	}
	for index, field := range apiFields {
		prefix, value := "  ", field.value
		if index == m.apiField {
			prefix, value = "> ", value+"_"
		}
		builder.WriteString(prefix + field.label + ": " + value + "\n")
	}
	builder.WriteString(tuiTranslate(m.language, "api_instructions"))
}

func (m TUIModel) appendListViewDetails(builder *strings.Builder) {
	if m.activeView == TUICommandEngines {
		builder.WriteString(tuiTranslate(m.language, "engines_instructions") + "\n")
	}
	if m.activeView == TUICommandBangs {
		builder.WriteString(tuiTranslate(m.language, "filter") + ": " + m.bangFilter + " " + tuiSymbol("/", "·") + " " + tuiTranslate(m.language, "filter_instructions") + "\n")
	}
	if m.statusMessage != "" {
		builder.WriteString(tuiStyles.Status.Render(m.statusMessage) + "\n")
	}
}

func (m TUIModel) viewSearch() string {
	if m.sizeMode == terminal.SizeModeMicro {
		return m.viewMicroSearch()
	}
	var builder strings.Builder
	for _, line := range cliStartupBannerLines() {
		builder.WriteString(tuiStyles.Title.Render(line) + "\n")
	}
	builder.WriteByte('\n')
	m.appendSearchFields(&builder)
	m.appendSearchStatus(&builder)
	m.appendSearchHelp(&builder)
	m.appendSearchResults(&builder)
	m.appendSearchFooter(&builder)
	return builder.String()
}

func (m TUIModel) viewMicroSearch() string {
	width := m.terminalWidth
	if width < 1 {
		width = 1
	}
	var builder strings.Builder
	builder.WriteString(truncateTUIText("VidVeil", width) + "\n")
	builder.WriteString(truncateTUIText("> "+m.searchQuery+"_", width) + "\n")
	if m.isLoading {
		builder.WriteString(truncateTUIText(tuiTranslate(m.language, "searching"), width) + "\n")
	} else if m.lastError != nil {
		builder.WriteString(truncateTUIText(tuiErrorMessage(m.language, m.lastError), width) + "\n")
	} else if len(m.searchResults) > 0 {
		selected := m.selectedIndex
		if selected < 0 || selected >= len(m.searchResults) {
			selected = 0
		}
		result := m.searchResults[selected]
		builder.WriteString(truncateTUIText(fmt.Sprintf("%d/%d %s", selected+1, len(m.searchResults), result.Title), width) + "\n")
	}
	help := tuiTranslate(m.language, "footer_empty_short")
	if m.showShortcutsHelp {
		help = tuiTranslate(m.language, "footer_results_short")
	}
	builder.WriteString(truncateTUIText(help, width))
	return builder.String()
}

func truncateTUIText(value string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if lipgloss.Width(value) <= maxWidth {
		return value
	}
	if maxWidth <= 3 {
		return strings.Repeat(".", maxWidth)
	}
	var builder strings.Builder
	width := 0
	for _, character := range value {
		characterWidth := lipgloss.Width(string(character))
		if width+characterWidth > maxWidth-3 {
			break
		}
		builder.WriteRune(character)
		width += characterWidth
	}
	return builder.String() + "..."
}

func (m TUIModel) appendSearchFields(builder *strings.Builder) {
	fields := []struct{ label, value string }{
		{tuiTranslate(m.language, "query"), m.searchQuery}, {tuiTranslate(m.language, "page"), m.searchPage},
		{tuiTranslate(m.language, "limit"), m.searchLimit}, {tuiTranslate(m.language, "engines"), m.searchEngines},
	}
	for index, field := range fields {
		prefix, value := "  ", field.value
		if m.searchField == index {
			prefix, value = "> ", value+"_"
		}
		builder.WriteString(prefix + field.label + ": " + tuiStyles.Input.Render(value) + "\n")
	}
	builder.WriteString(tuiTranslate(m.language, "search_instructions") + "\n\n")
}

func (m TUIModel) appendSearchStatus(builder *strings.Builder) {
	if m.isLoading {
		builder.WriteString(tuiStyles.Status.Render(tuiTranslate(m.language, "searching")) + "\n\n")
	} else if m.lastError != nil {
		builder.WriteString(tuiStyles.Error.Render(tuiTranslate(m.language, "error_prefix")+": "+tuiErrorMessage(m.language, m.lastError)) + "\n\n")
	} else if m.statusMessage != "" {
		builder.WriteString(tuiStyles.Status.Render(m.statusMessage) + "\n\n")
	}
}

func (m TUIModel) appendSearchHelp(builder *strings.Builder) {
	if !m.showShortcutsHelp {
		return
	}
	helpLines := []string{
		tuiTranslate(m.language, "shortcuts"),
		"  enter  " + tuiTranslate(m.language, "shortcut_search_open"),
		"  /      " + tuiTranslate(m.language, "shortcut_new_search"),
		"  j/k    " + tuiTranslate(m.language, "shortcut_navigate"),
		"  o      " + tuiTranslate(m.language, "shortcut_browser"),
		"  esc    " + tuiTranslate(m.language, "shortcut_escape"),
		"  q      " + tuiTranslate(m.language, "shortcut_quit"),
		"  ?      " + tuiTranslate(m.language, "shortcut_toggle_help"),
	}
	builder.WriteString(tuiStyles.Help.Render(strings.Join(helpLines, "\n")) + "\n\n")
}

func (m TUIModel) appendSearchResults(builder *strings.Builder) {
	if len(m.searchResults) == 0 {
		return
	}
	layout := m.layoutConfig
	fmt.Fprintf(builder, "%s\n", i18n.TranslateFormat(m.language, "tui.results", "count", len(m.searchResults)))
	if layout.ShowBorders {
		builder.WriteString(strings.Repeat("-", 50) + "\n")
	}
	maxResults := m.searchResultDisplayLimit()
	if m.searchScroll > 0 {
		builder.WriteString(tuiStyles.Muted.Render(i18n.TranslateFormat(m.language, "tui.results_above", "count", m.searchScroll) + "\n"))
	}
	end := m.searchScroll + maxResults
	if end > len(m.searchResults) {
		end = len(m.searchResults)
	}
	m.appendSearchResultRows(builder, m.searchScroll, end, layout.TruncateAt)
	if end < len(m.searchResults) {
		builder.WriteString(tuiStyles.Muted.Render(i18n.TranslateFormat(m.language, "tui.results_below", "count", len(m.searchResults)-end) + "\n"))
	}
	builder.WriteString("\n")
}

func (m TUIModel) searchResultDisplayLimit() int {
	if !m.layoutConfig.VerticalScroll {
		return len(m.searchResults)
	}
	maxResults := TUIDefaultMaxResults
	if m.terminalHeight <= 0 {
		return maxResults
	}
	maxResults = m.terminalHeight - TUIReservedSpaceForUI
	if maxResults < 1 {
		maxResults = 1
	}
	if maxResults > len(m.searchResults) {
		maxResults = len(m.searchResults)
	}
	return maxResults
}

func (m TUIModel) appendSearchResultRows(builder *strings.Builder, start, end, configuredWidth int) {
	columns, mainWidth := tuiSearchGridDimensions(m.layoutConfig, m.terminalWidth)
	cellWidth := mainWidth / columns
	if configuredWidth > 0 && cellWidth > configuredWidth {
		cellWidth = configuredWidth
	}
	if cellWidth < 1 {
		cellWidth = 1
	}
	rows := m.searchResultRows(start, end, columns, cellWidth)
	sidebar := m.searchSidebarLines()
	for rowIndex, row := range rows {
		var line strings.Builder
		for column, cell := range row {
			line.WriteString(cell)
			if column < len(row)-1 {
				padding := cellWidth - lipgloss.Width(cell)
				if padding < 1 {
					padding = 1
				}
				line.WriteString(strings.Repeat(" ", padding+2))
			}
		}
		if m.layoutConfig.ShowSidebar && rowIndex < len(sidebar) {
			line.WriteString("  |  " + truncateTUIText(sidebar[rowIndex], m.layoutConfig.SidebarWidth))
		}
		builder.WriteString(line.String() + "\n")
	}
	appendRemainingSearchSidebar(builder, rows, sidebar, m.layoutConfig, mainWidth)
}

func (m TUIModel) searchResultRows(start, end, columns, cellWidth int) [][]string {
	rows := make([][]string, 0, (end-start+columns-1)/columns)
	for index := start; index < end; {
		row := make([]string, 0, columns)
		for column := 0; column < columns && index < end; column++ {
			result := m.searchResults[index]
			line := fmt.Sprintf("%s [%s] - %s", result.Title, result.Duration, result.Engine)
			prefix := "  "
			style := tuiStyles.Result
			if index == m.selectedIndex {
				prefix = "> "
				style = tuiStyles.Selected
			}
			if m.layoutConfig.TileLayout {
				line = fmt.Sprintf("[%d] %s", index+1, line)
			}
			row = append(row, style.Render(truncateTUIText(prefix+line, cellWidth)))
			index++
		}
		rows = append(rows, row)
	}
	return rows
}

func appendRemainingSearchSidebar(builder *strings.Builder, rows [][]string, sidebar []string, layout TUILayoutConfig, mainWidth int) {
	if !layout.ShowSidebar {
		return
	}
	for rowIndex := len(rows); rowIndex < len(sidebar); rowIndex++ {
		builder.WriteString(strings.Repeat(" ", mainWidth) + "  |  " + truncateTUIText(sidebar[rowIndex], layout.SidebarWidth) + "\n")
	}
	if len(rows) == 0 {
		for _, sidebarLine := range sidebar {
			builder.WriteString("  |  " + truncateTUIText(sidebarLine, layout.SidebarWidth) + "\n")
		}
	}
}

func (m TUIModel) searchSidebarLines() []string {
	if !m.layoutConfig.ShowSidebar {
		return nil
	}
	if len(m.searchResults) == 0 || m.selectedIndex < 0 || m.selectedIndex >= len(m.searchResults) {
		return []string{i18n.TranslateFormat(m.language, "tui.results", "count", 0)}
	}
	result := m.searchResults[m.selectedIndex]
	return []string{
		i18n.TranslateFormat(m.language, "tui.results", "count", 1),
		result.Title,
		result.Engine + " " + tuiSymbol("/", "·") + " " + result.Duration,
		i18n.TranslateFormat(m.language, "tui.url", "url", result.URL),
	}
}

func (m TUIModel) appendSearchFooter(builder *strings.Builder) {
	if !m.layoutConfig.ShowFooter {
		return
	}
	key := "footer_empty"
	if len(m.searchResults) > 0 {
		key = "footer_results"
	}
	if m.layoutConfig.UseAbbrev {
		key += "_short"
	}
	builder.WriteString(tuiStyles.Help.Render(tuiTranslate(m.language, key)))
}

func visibleTUISearchResultCount(model TUIModel) int {
	if !model.layoutConfig.VerticalScroll {
		return len(model.searchResults)
	}
	if model.terminalHeight <= 0 {
		return TUIDefaultMaxResults
	}
	visible := model.terminalHeight - TUIReservedSpaceForUI
	if visible < 1 {
		visible = 1
	}
	if visible > len(model.searchResults) {
		visible = len(model.searchResults)
	}
	return visible
}

func ensureTUISearchSelectionVisible(model *TUIModel) {
	if len(model.searchResults) == 0 {
		model.searchScroll = 0
		return
	}
	visible := visibleTUISearchResultCount(*model)
	if visible < 1 {
		visible = 1
	}
	if model.selectedIndex < model.searchScroll {
		model.searchScroll = model.selectedIndex
	}
	if model.selectedIndex >= model.searchScroll+visible {
		model.searchScroll = model.selectedIndex - visible + 1
	}
	maxScroll := len(model.searchResults) - visible
	if maxScroll < 0 {
		maxScroll = 0
	}
	if model.searchScroll > maxScroll {
		model.searchScroll = maxScroll
	}
}

func (m TUIModel) updateCommandViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.activeView {
	case TUICommandEngines, TUICommandBangs:
		return m.updateListViewKey(msg)
	case TUICommandProbe:
		return m.updateProbeViewKey(msg)
	case TUICommandLogin:
		return m.updateLoginViewKey(msg)
	case TUICommandAPI:
		return m.updateAPIViewKey(msg)
	case TUICommandHealth:
		return m.updateHealthViewKey(msg)
	case TUICommandUpdate:
		return m.updateUpdateViewKey(msg)
	case TUICommandFavorites:
		return m.updateFavoritesViewKey(msg)
	default:
		return m, nil
	}
}

func (m TUIModel) updateListViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "q" || key == "ctrl+c" {
		m.isQuitting = true
		return m, tea.Quit
	}
	if key == "r" && !m.viewLoading {
		m.viewLoading = true
		return m, loadTUIView(m.activeView, m.language)
	}
	visibleRows := m.terminalHeight - TUIReservedSpaceForUI
	if visibleRows < 1 {
		visibleRows = 1
	}
	if model, handled := m.updateListScrollKey(key, visibleRows); handled {
		return model, nil
	}
	if m.activeView == TUICommandEngines {
		m.updateEngineFilterKey(key)
	} else {
		m.updateBangFilterKey(key)
	}
	return m, nil
}

func (m TUIModel) updateListScrollKey(key string, visibleRows int) (TUIModel, bool) {
	maxScroll := len(m.viewRows) - visibleRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	switch key {
	case "up", "k":
		if m.viewScroll > 0 {
			m.viewScroll--
		}
	case "down", "j":
		if m.viewScroll < maxScroll {
			m.viewScroll++
		}
	case "pageup":
		m.viewScroll -= visibleRows
		if m.viewScroll < 0 {
			m.viewScroll = 0
		}
	case "pagedown":
		m.viewScroll += visibleRows
		if m.viewScroll > maxScroll {
			m.viewScroll = maxScroll
		}
	default:
		return m, false
	}
	return m, true
}

func (m *TUIModel) updateEngineFilterKey(key string) {
	switch key {
	case "e":
		m.engineFilter = "enabled"
	case "d":
		m.engineFilter = "disabled"
	case "a":
		m.engineFilter = "all"
	}
}

func (m *TUIModel) updateBangFilterKey(key string) {
	switch key {
	case "backspace":
		m.bangFilter = removeLastSearchCharacter(m.bangFilter)
	case "enter":
		m.bangFilter = ""
	default:
		if key != "" {
			m.bangFilter += key
		}
	}
}

func (m TUIModel) updateProbeViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "tab":
		m.loginField = (m.loginField + 1) % 2
	case "enter":
		m.viewLoading = true
		return m, runTUIProbe(m.probeEngines, m.probeQuery, m.probeVerbose, m.language)
	case "v":
		m.probeVerbose = !m.probeVerbose
	case "backspace":
		m.eraseProbeField()
	default:
		m.appendProbeCharacter(msg.Text)
	}
	return m, nil
}

func (m *TUIModel) eraseProbeField() {
	if m.loginField == 0 {
		m.probeEngines = removeLastSearchCharacter(m.probeEngines)
	} else {
		m.probeQuery = removeLastSearchCharacter(m.probeQuery)
	}
}

func (m *TUIModel) appendProbeCharacter(key string) {
	if key == "" {
		return
	}
	if m.loginField == 0 {
		m.probeEngines += key
	} else {
		m.probeQuery += key
	}
}

func (m TUIModel) updateLoginViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "tab":
		m.loginField = (m.loginField + 1) % 2
	case "enter":
		return m.saveTUILogin()
	case "backspace":
		m.eraseLoginField()
	default:
		m.appendLoginCharacter(msg.Text)
	}
	return m, nil
}

func (m TUIModel) saveTUILogin() (tea.Model, tea.Cmd) {
	if strings.TrimSpace(m.loginServerURL) == "" || strings.TrimSpace(m.loginToken) == "" {
		m.lastError = fmt.Errorf("%s", tuiTranslate(m.language, "error.login_required"))
		return m, nil
	}
	if err := saveCLILogin(m.loginServerURL, m.loginToken); err != nil {
		m.lastError = err
		return m, nil
	}
	if cliConfig == nil {
		cliConfig = &CLIConfig{}
	}
	cliConfig.Server.Address, cliConfig.Server.Token = m.loginServerURL, m.loginToken
	initAPIClient()
	m.loginToken = ""
	m.statusMessage = tuiTranslate(m.language, "login_saved")
	return m, nil
}

func (m *TUIModel) eraseLoginField() {
	if m.loginField == 0 {
		m.loginServerURL = removeLastSearchCharacter(m.loginServerURL)
	} else {
		m.loginToken = removeLastSearchCharacter(m.loginToken)
	}
}

func (m *TUIModel) appendLoginCharacter(key string) {
	if key == "" {
		return
	}
	if m.loginField == 0 {
		m.loginServerURL += key
	} else {
		m.loginToken += key
	}
}

func (m TUIModel) updateAPIViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "tab":
		m.apiField = (m.apiField + 1) % 5
	case "ctrl+s":
		if apiClient == nil {
			m.lastError = fmt.Errorf("%s", tuiTranslate(m.language, "error.server_unconfigured"))
			return m, nil
		}
		m.viewLoading = true
		return m, runTUIAPIRequest(m.apiMethod, m.apiPath, m.apiBody, m.apiTokenFile, m.apiOutputFile, m.language)
	case "backspace":
		m.eraseAPIField()
	case "enter":
		m.normalizeAPIFocusedField()
	default:
		m.appendAPICharacter(msg.Text)
	}
	return m, nil
}

func (m *TUIModel) eraseAPIField() {
	switch m.apiField {
	case 0:
		m.apiMethod = removeLastSearchCharacter(m.apiMethod)
	case 1:
		m.apiPath = removeLastSearchCharacter(m.apiPath)
	case 2:
		m.apiBody = removeLastSearchCharacter(m.apiBody)
	case 3:
		m.apiTokenFile = removeLastSearchCharacter(m.apiTokenFile)
	case 4:
		m.apiOutputFile = removeLastSearchCharacter(m.apiOutputFile)
	}
}

func (m *TUIModel) normalizeAPIFocusedField() {
	switch m.apiField {
	case 0:
		m.apiMethod = strings.ToUpper(strings.TrimSpace(m.apiMethod))
	case 1:
		m.apiPath = strings.TrimSpace(m.apiPath)
	}
}

func (m *TUIModel) appendAPICharacter(key string) {
	if key == "" {
		return
	}
	switch m.apiField {
	case 0:
		m.apiMethod += strings.ToUpper(key)
	case 1:
		m.apiPath += key
	case 2:
		m.apiBody += key
	case 3:
		m.apiTokenFile += key
	case 4:
		m.apiOutputFile += key
	}
}

func (m TUIModel) updateHealthViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() != "r" {
		return m, nil
	}
	m.viewLoading = true
	return m, loadTUIView(m.activeView, m.language)
}

func (m TUIModel) updateUpdateViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "c":
		m.viewLoading = true
		return m, loadTUIView(m.activeView, m.language)
	case "y":
		if err := RunCLIUpdateCommand([]string{"yes"}); err != nil {
			m.lastError = err
		} else {
			m.statusMessage = tuiTranslate(m.language, "update_started")
		}
	}
	return m, nil
}

func (m TUIModel) updateFavoritesViewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.statusMessage == tuiTranslate(m.language, "favorites_clear_confirm") && key != "y" {
		m.statusMessage = ""
		return m, nil
	}
	if m.utilityMode == "add" || m.utilityMode == "remove" {
		return m.updateFavoriteFormKey(msg)
	}
	return m.updateFavoriteListKey(key)
}

func (m TUIModel) updateFavoriteFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "tab":
		fieldCount := 1
		if m.utilityMode == "add" {
			fieldCount = 4
		}
		m.utilityField = (m.utilityField + 1) % fieldCount
	case "ctrl+s":
		if apiClient == nil {
			m.lastError = fmt.Errorf("%s", tuiTranslate(m.language, "error.server_unconfigured"))
			return m, nil
		}
		if m.utilityMode == "add" {
			return m.saveTUIFavorite()
		}
		return m.removeTUIFavorite()
	case "backspace":
		m.utilityValues[m.utilityField] = removeLastSearchCharacter(m.utilityValues[m.utilityField])
	default:
		if msg.Text != "" {
			m.utilityValues[m.utilityField] += msg.Text
		}
	}
	return m, nil
}

func (m TUIModel) saveTUIFavorite() (tea.Model, tea.Cmd) {
	favorite := api.Favorite{URL: strings.TrimSpace(m.utilityValues[0]), Title: strings.TrimSpace(m.utilityValues[1]), Thumbnail: strings.TrimSpace(m.utilityValues[2]), Source: strings.TrimSpace(m.utilityValues[3])}
	if err := apiClient.AddFavorite(favorite); err != nil {
		m.lastError = err
		return m, nil
	}
	m.utilityMode, m.utilityValues = "", [4]string{}
	m.statusMessage = tuiTranslate(m.language, "favorite_added")
	return m, loadTUIView(m.activeView, m.language)
}

func (m TUIModel) removeTUIFavorite() (tea.Model, tea.Cmd) {
	id, err := strconv.ParseInt(strings.TrimSpace(m.utilityValues[0]), 10, 64)
	if err != nil || id <= 0 {
		m.lastError = fmt.Errorf("%s", tuiTranslate(m.language, "error.favorite_id_invalid"))
		return m, nil
	}
	if err := apiClient.RemoveFavorite(id); err != nil {
		m.lastError = err
		return m, nil
	}
	m.utilityMode, m.utilityValues = "", [4]string{}
	m.statusMessage = tuiTranslate(m.language, "favorite_removed")
	return m, loadTUIView(m.activeView, m.language)
}

func (m TUIModel) updateFavoriteListKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "a":
		m.utilityMode, m.utilityField, m.utilityValues = "add", 0, [4]string{}
	case "r":
		m.utilityMode, m.utilityField, m.utilityValues = "remove", 0, [4]string{}
	case "l":
		return m, loadTUIView(m.activeView, m.language)
	case "c":
		m.statusMessage = tuiTranslate(m.language, "favorites_clear_confirm")
	case "y":
		return m.clearTUIFavorites()
	}
	return m, nil
}

func (m TUIModel) clearTUIFavorites() (tea.Model, tea.Cmd) {
	if m.statusMessage != tuiTranslate(m.language, "favorites_clear_confirm") {
		return m, nil
	}
	if apiClient == nil {
		m.lastError = fmt.Errorf("%s", tuiTranslate(m.language, "error.server_unconfigured"))
		return m, nil
	}
	if err := apiClient.ClearFavorites(); err != nil {
		m.lastError = err
		return m, nil
	}
	m.statusMessage = tuiTranslate(m.language, "favorites_cleared")
	return m, loadTUIView(m.activeView, m.language)
}

func loadTUIView(view, language string) tea.Cmd {
	return func() tea.Msg { return loadTUIViewResult(view, language) }
}

func loadTUIViewResult(view, language string) TUIViewDoneMsg {
	switch view {
	case TUICommandHealth:
		return loadTUIHealthView(view, language)
	case TUICommandFavorites:
		return loadTUIFavoritesView(view, language)
	case TUICommandUpdate:
		return loadTUIUpdateView(view, language)
	case TUICommandEngines:
		return loadTUIEnginesView(view, language)
	case TUICommandBangs:
		return loadTUIBangsView(view, language)
	default:
		return TUIViewDoneMsg{view: view}
	}
}

func loadTUIHealthView(view, language string) TUIViewDoneMsg {
	if apiClient == nil {
		return TUIViewDoneMsg{view: view, err: fmt.Errorf("%s", tuiTranslate(language, "error.server_unconfigured"))}
	}
	healthy, err := apiClient.Health()
	if err != nil {
		return TUIViewDoneMsg{view: view, err: err}
	}
	if !healthy {
		return TUIViewDoneMsg{view: view, err: fmt.Errorf("%s", tuiTranslate(language, "error.health_failed"))}
	}
	return TUIViewDoneMsg{view: view, rows: []string{tuiTranslate(language, "health_healthy")}}
}

func loadTUIFavoritesView(view, language string) TUIViewDoneMsg {
	if apiClient == nil {
		return TUIViewDoneMsg{view: view, err: fmt.Errorf("%s", tuiTranslate(language, "error.server_unconfigured"))}
	}
	favorites, err := apiClient.ListFavorites()
	if err != nil {
		return TUIViewDoneMsg{view: view, err: err}
	}
	rows := make([]string, 0, len(favorites))
	for _, favorite := range favorites {
		rows = append(rows, i18n.TranslateFormat(language, "tui.favorite_row", "id", favorite.ID, "title", favorite.Title, "url", favorite.URL))
	}
	return TUIViewDoneMsg{view: view, rows: rows}
}

func loadTUIUpdateView(view, language string) TUIViewDoneMsg {
	info, err := CheckCLIUpdate()
	if err != nil {
		return TUIViewDoneMsg{view: view, err: err}
	}
	if info == nil || !info.UpdateAvailable {
		return TUIViewDoneMsg{view: view, rows: []string{tuiTranslate(language, "update_current")}}
	}
	row := i18n.TranslateFormat(language, "tui.update_available", "version", info.LatestVersion)
	return TUIViewDoneMsg{view: view, rows: []string{row}}
}

func loadTUIEnginesView(view, language string) TUIViewDoneMsg {
	data, err := FetchEnginesList()
	if err != nil {
		return TUIViewDoneMsg{view: view, err: err}
	}
	rows := make([]string, 0, len(data.Engines))
	for _, item := range data.Engines {
		rows = append(rows, i18n.TranslateFormat(language, "tui.engine_summary", "display_name", item.DisplayName, "tier", item.Tier, "enabled", item.Enabled, "available", item.Available, "capabilities", item.Capabilities))
	}
	return TUIViewDoneMsg{view: view, rows: rows}
}

func loadTUIBangsView(view, language string) TUIViewDoneMsg {
	data, err := fetchBangsList()
	if err != nil {
		return TUIViewDoneMsg{view: view, err: err}
	}
	rows := make([]string, 0, len(data.Bangs))
	for _, item := range data.Bangs {
		rows = append(rows, i18n.TranslateFormat(language, "tui.bang_summary", "bang", item.Bang, "display_name", item.DisplayName, "engine", item.EngineName))
	}
	return TUIViewDoneMsg{view: view, rows: rows}
}

func runTUIAPIRequest(method, apiPath, requestBody, tokenFilePath, binaryOutputPath, language string) tea.Cmd {
	return func() tea.Msg {
		return executeTUIAPIRequest(method, apiPath, requestBody, tokenFilePath, binaryOutputPath, language)
	}
}

func executeTUIAPIRequest(method, apiPath, requestBody, tokenFilePath, binaryOutputPath, language string) tea.Msg {
	if apiClient == nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s", tuiTranslate(language, "error.server_unconfigured"))}
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if !supportsAPIRequestBody(method) && strings.TrimSpace(requestBody) != "" {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s", tuiTranslate(language, "api_body_not_supported"))}
	}
	if strings.TrimSpace(requestBody) != "" && !json.Valid([]byte(requestBody)) {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s", tuiTranslate(language, "api_body_invalid"))}
	}
	var bodyReader io.Reader
	if strings.TrimSpace(requestBody) != "" {
		bodyReader = bytes.NewBufferString(requestBody)
	}
	response, err := apiClient.DoAPIRequest(method, strings.TrimSpace(apiPath), bodyReader)
	if err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: err}
	}
	defer func() { _ = response.Body.Close() }()
	return completeTUIAPIResponse(response, method, tokenFilePath, binaryOutputPath, language)
}

func completeTUIAPIResponse(response *http.Response, method, tokenFilePath, binaryOutputPath, language string) TUIViewDoneMsg {
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return tuiAPIErrorResponse(response, language)
	}
	if response.StatusCode == http.StatusNoContent || method == http.MethodHead {
		row := i18n.TranslateFormat(language, "tui.api_status", "status", response.StatusCode)
		return TUIViewDoneMsg{view: TUICommandAPI, rows: []string{row}}
	}
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		return persistTUIBinaryResponse(response, binaryOutputPath, language)
	}
	return renderTUIAPIJSONResponse(response, tokenFilePath, language)
}

func tuiAPIErrorResponse(response *http.Response, language string) TUIViewDoneMsg {
	responseBytes, err := io.ReadAll(io.LimitReader(response.Body, TUIAPIResponseMaxBytes+1))
	if err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s: %w", i18n.Translate(language, "cli.api.error_response_read"), err)}
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		if redacted, redactErr := redactAPITokenFields(responseBytes); redactErr == nil {
			responseBytes = redacted
		} else {
			responseBytes = nil
		}
	} else {
		responseBytes = nil
	}
	err = &api.StatusError{StatusCode: response.StatusCode, Body: string(responseBytes)}
	return TUIViewDoneMsg{view: TUICommandAPI, err: err}
}

func persistTUIBinaryResponse(response *http.Response, outputPath, language string) TUIViewDoneMsg {
	outputPath = strings.TrimSpace(outputPath)
	if err := api.PersistBinaryResponse(outputPath, response.Body); err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: err}
	}
	rows := []string{
		i18n.TranslateFormat(language, "tui.api_status", "status", response.StatusCode),
		i18n.TranslateFormat(language, "tui.api_binary_saved", "path", outputPath),
	}
	return TUIViewDoneMsg{view: TUICommandAPI, rows: rows}
}

func renderTUIAPIJSONResponse(response *http.Response, tokenFilePath, language string) TUIViewDoneMsg {
	responseBytes, err := io.ReadAll(io.LimitReader(response.Body, TUIAPIResponseMaxBytes+1))
	if err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s: %w", i18n.Translate(language, "cli.api.response_read"), err)}
	}
	if len(responseBytes) > TUIAPIResponseMaxBytes {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s", tuiTranslate(language, "api_response_too_large"))}
	}
	if err := apiClient.CaptureIssuedOwnerToken(responseBytes); err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: err}
	}
	if err := api.SaveIssuedLinkedToken(responseBytes, strings.TrimSpace(tokenFilePath)); err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: err}
	}
	redacted, err := redactAPITokenFields(responseBytes)
	if err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s: %w", i18n.Translate(language, "cli.api.response_redact"), err)}
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, redacted, "", "  "); err != nil {
		return TUIViewDoneMsg{view: TUICommandAPI, err: fmt.Errorf("%s: %w", i18n.Translate(language, "cli.api.response_format"), err)}
	}
	return TUIViewDoneMsg{view: TUICommandAPI, rows: strings.Split(indented.String(), "\n")}
}

func runTUIProbe(engineList, query string, verbose bool, language string) tea.Cmd {
	return func() tea.Msg {
		if strings.TrimSpace(engineList) == "" {
			return TUIViewDoneMsg{view: TUICommandProbe, err: fmt.Errorf("%s", tuiTranslate(language, "error.engines_required"))}
		}
		if strings.TrimSpace(query) == "" {
			return TUIViewDoneMsg{view: TUICommandProbe, err: fmt.Errorf("%s", tuiTranslate(language, "error.probe_query_required"))}
		}
		engineNames := strings.Split(engineList, ",")
		if strings.TrimSpace(engineList) == "*" {
			var err error
			engineNames, err = fetchEngineList()
			if err != nil {
				return TUIViewDoneMsg{view: TUICommandProbe, err: err}
			}
		}
		var rows []string
		for _, name := range engineNames {
			result := probeEngineByName(strings.TrimSpace(name), query)
			state := "unavailable"
			if result.Available {
				state = "available"
			}
			if result.Error != "" {
				rows = append(rows, i18n.TranslateFormat(language, "tui.probe_error", "name", result.Name, "state", tuiTranslate(language, state), "error", result.Error))
			} else {
				rows = append(rows, i18n.TranslateFormat(language, "tui.probe_summary", "name", result.Name, "state", tuiTranslate(language, state), "count", result.ResultCount, "milliseconds", result.ResponseTimeMS))
			}
			if verbose && result.Capabilities != nil {
				rows = append(rows, i18n.TranslateFormat(language, "tui.probe_details", "capabilities", result.Capabilities, "fields", result.FieldStats))
			}
		}
		return TUIViewDoneMsg{view: TUICommandProbe, rows: rows}
	}
}

func executeTUISearchWithOptions(searchQuery string, page, limit int, engines []string) tea.Cmd {
	return func() tea.Msg {
		resp, err := apiClient.Search(searchQuery, page, limit, engines)
		if err != nil {
			return TUISearchDoneMsg{err: err}
		}

		var searchResults []TUISearchResult
		for _, result := range resp.Results {
			searchResults = append(searchResults, TUISearchResult{
				Title:    result.Title,
				URL:      result.URL,
				Duration: result.Duration,
				Engine:   result.Engine,
			})
		}

		return TUISearchDoneMsg{results: searchResults}
	}
}

// runInteractiveTUI runs the interactive TUI
// Per AI.md PART 1: Function names MUST reveal intent - "runTUI" is ambiguous
func runInteractiveTUI() error {
	for {
		tuiProgram := tea.NewProgram(createInitialTUIModel())
		finalModel, err := tuiProgram.Run()
		if err != nil {
			return err
		}
		model, ok := finalModel.(TUIModel)
		if !ok || !model.setupRequested {
			return nil
		}
		if err := runSetupWizard(); err != nil {
			return err
		}
		if err := LoadCLIConfigFromFile(); err != nil {
			return err
		}
		if err := initializeCLILogging(); err != nil {
			return err
		}
		initAPIClient()
	}
}

func tuiMouseSupported() bool {
	if cliConfig != nil && !cliConfig.TUI.Mouse {
		return false
	}
	environment := display.DetectDisplayEnv()
	return environment.IsTerminal && !environment.IsDumbTerminal() && environment.TerminalType != ""
}

func tuiUnicodeSupported() bool {
	if cliConfig != nil && !cliConfig.TUI.Unicode {
		return false
	}
	environment := display.DetectDisplayEnv()
	return environment.IsTerminal && !environment.IsDumbTerminal() && cliConsoleSupportsUnicode()
}

func tuiSymbol(ascii, unicode string) string {
	if tuiUnicodeSupported() {
		return unicode
	}
	return ascii
}

func (m TUIModel) updateTUIMouseWheel(event tea.Mouse) (tea.Model, tea.Cmd) {
	direction := 1
	if event.Button == tea.MouseWheelUp {
		direction = -1
	}
	switch m.activeView {
	case "menu":
		m.scrollTUIMenuSelection(direction)
	case TUICommandSearch:
		m.scrollTUISearchSelection(direction)
	default:
		m.scrollTUIView(direction)
	}
	return m, nil
}

func (m *TUIModel) scrollTUIMenuSelection(direction int) {
	layout := m.layoutConfig
	layout.ShowSidebar = false
	columns, _ := tuiSearchGridDimensions(layout, m.terminalWidth)
	m.menuIndex += direction * columns
	if m.menuIndex < 0 {
		m.menuIndex = 0
	}
	if m.menuIndex >= len(tuiCommandOrder) {
		m.menuIndex = len(tuiCommandOrder) - 1
	}
	ensureTUIMenuSelectionVisible(m)
}

func (m *TUIModel) scrollTUISearchSelection(direction int) {
	if len(m.searchResults) == 0 {
		return
	}
	m.selectedIndex += direction
	if m.selectedIndex < 0 {
		m.selectedIndex = 0
	}
	if m.selectedIndex >= len(m.searchResults) {
		m.selectedIndex = len(m.searchResults) - 1
	}
	ensureTUISearchSelectionVisible(m)
}

func (m *TUIModel) scrollTUIView(direction int) {
	visibleRows := m.terminalHeight - TUIReservedSpaceForUI
	if visibleRows < 1 {
		visibleRows = 1
	}
	m.viewScroll += direction
	maxScroll := len(m.viewRows) - visibleRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	if m.viewScroll < 0 {
		m.viewScroll = 0
	}
	if m.viewScroll > maxScroll {
		m.viewScroll = maxScroll
	}
}

func (m TUIModel) updateTUIMouseClick(event tea.Mouse) (tea.Model, tea.Cmd) {
	if event.Button != tea.MouseLeft || m.activeView != "menu" {
		return m, nil
	}
	layout := m.layoutConfig
	layout.ShowSidebar = false
	columns, mainWidth := tuiSearchGridDimensions(layout, m.terminalWidth)
	cellWidth := mainWidth / columns
	if cellWidth < 1 {
		cellWidth = 1
	}
	headerRows := 0
	if layout.ShowHeader {
		headerRows = 2
	}
	row := event.Y - headerRows + m.menuScroll
	column := event.X / cellWidth
	if row < 0 || column < 0 || column >= columns {
		return m, nil
	}
	index := row*columns + column
	if index < 0 || index >= len(tuiCommandOrder) {
		return m, nil
	}
	m.menuIndex = index
	ensureTUIMenuSelectionVisible(&m)
	return m.enterTUICommandView()
}
