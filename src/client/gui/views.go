// SPDX-License-Identifier: MIT
// AI.md PART 32: native GUI command screens.
//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/core/dialog"
	"github.com/gogpu/ui/core/textfield"
	"github.com/gogpu/ui/primitives"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"
)

var guiCommandScreens = []string{"search", "engines", "bangs", "probe", "health", "favorites", "api", "login", "update", "setup"}

const GUIAPIResponseMaxBytes = 32768

type guiSession struct {
	cfg                    *GUIConfig
	app                    *app.App
	theme                  *material3.Theme
	api                    *api.APIClient
	screen                 string
	values                 map[string]string
	output                 []string
	error                  string
	layout                 Layout
	responsiveLayoutLoaded bool
}

func (session *guiSession) translate(key string) string {
	return i18n.Translate(session.cfg.Language, "gui."+key)
}

func (session *guiSession) updateResponsiveLayout(width, height int, dpi float64) bool {
	layout := calculateGUILayout(width, height, dpi)
	if session.responsiveLayoutLoaded && session.layout == layout {
		return false
	}
	session.layout = layout
	session.responsiveLayoutLoaded = true
	return true
}

func (session *guiSession) scaledFontSize(size float32) float32 {
	if session.layout.FontScale <= 0 {
		return size
	}
	return size * float32(session.layout.FontScale)
}

func (session *guiSession) scaledSpacing(size float32) float32 {
	return session.scaledFontSize(size)
}

func (session *guiSession) buildCurrentScreen() *primitives.BoxWidget {
	if session.screen == "" {
		return session.buildMainWindow()
	}
	return session.buildCommandScreen()
}

func (session *guiSession) buildMainWindow() *primitives.BoxWidget {
	version := session.cfg.Version
	if version == "" {
		version = "dev"
	}
	server := session.cfg.ServerURL
	if server == "" {
		server = session.translate("server_unconfigured")
	}
	children := []widget.Widget{primitives.Text(session.cfg.BinaryName).FontSize(session.scaledFontSize(24)).Bold()}
	navigation := make([]widget.Widget, 0, len(guiCommandScreens))
	for _, command := range guiCommandScreens {
		name := command
		navigation = append(navigation, session.newButton(session.translate("screen."+name), func() { session.openScreen(name) }))
	}
	children = append(children, session.buildMainNavigation(navigation, server, version))
	children = append(children, primitives.Text(session.translate("keyboard_help")).FontSize(session.scaledFontSize(13)))
	return primitives.Box(children...).Padding(session.scaledSpacing(24)).Gap(session.scaledSpacing(12))
}

func (session *guiSession) buildMainNavigation(navigation []widget.Widget, server, version string) widget.Widget {
	columns := session.layout.Columns
	if columns < 1 {
		columns = 1
	}
	if columns > len(navigation) {
		columns = len(navigation)
	}
	columnWidgets := make([][]widget.Widget, columns)
	rowsPerColumn := (len(navigation) + columns - 1) / columns
	for index, item := range navigation {
		column := index / rowsPerColumn
		columnWidgets[column] = append(columnWidgets[column], item)
	}
	mainContent := make([]widget.Widget, 0, columns)
	for _, items := range columnWidgets {
		mainContent = append(mainContent, primitives.Box(items...).Gap(session.scaledSpacing(12)))
	}
	var navigationContent widget.Widget = primitives.Box(mainContent...).Gap(session.scaledSpacing(12))
	if columns > 1 {
		navigationContent = primitives.HBox(mainContent...).Gap(session.scaledSpacing(12))
	}
	if !session.layout.Sidebar {
		return navigationContent
	}
	sidebar := primitives.Box(
		primitives.Text(session.translate("server")).FontSize(session.scaledFontSize(16)).Bold(),
		primitives.Text(server).FontSize(session.scaledFontSize(14)),
		primitives.Text(session.translate("version")+" "+version).FontSize(session.scaledFontSize(14)),
	).Padding(session.scaledSpacing(16)).Gap(session.scaledSpacing(8)).Width(float32(session.layout.SidebarW))
	return primitives.HBox(navigationContent, sidebar).Gap(session.scaledSpacing(16))
}

func (session *guiSession) openScreen(name string) {
	session.screen = name
	session.values = make(map[string]string)
	session.output = nil
	session.error = ""
	session.app.SetRoot(session.buildCommandScreen())
}

func (session *guiSession) buildCommandScreen() *primitives.BoxWidget {
	builder := &commandScreenBuilder{
		session: session,
		children: []widget.Widget{
			primitives.Text(session.translate("screen." + session.screen)).FontSize(session.scaledFontSize(24)).Bold(),
			session.newButton(session.translate("main_menu"), func() {
				session.screen = ""
				session.app.SetRoot(session.buildCurrentScreen())
			}),
		},
		fields: make(map[string]*textfield.Widget),
	}
	build := map[string]func(){
		"setup":     builder.buildSetupScreen,
		"search":    builder.buildSearchScreen,
		"engines":   builder.buildEnginesScreen,
		"health":    builder.buildHealthScreen,
		"bangs":     builder.buildBangsScreen,
		"probe":     builder.buildProbeScreen,
		"login":     builder.buildLoginScreen,
		"favorites": builder.buildFavoritesScreen,
		"api":       builder.buildApiScreen,
		"update":    builder.buildUpdateScreen,
	}
	if buildScreen := build[session.screen]; buildScreen != nil {
		buildScreen()
	} else {
		session.error = session.translate("error.unknown_screen")
	}
	if session.error != "" {
		builder.children = append(builder.children, primitives.Text(session.error).FontSize(session.scaledFontSize(14)))
	}
	for _, line := range session.output {
		builder.children = append(builder.children, primitives.Text(line).FontSize(session.scaledFontSize(13)))
	}
	return primitives.Box(builder.children...).Padding(session.scaledSpacing(24)).Gap(session.scaledSpacing(10))
}

type commandScreenBuilder struct {
	session  *guiSession
	children []widget.Widget
	fields   map[string]*textfield.Widget
}

func (builder *commandScreenBuilder) addField(key, label, placeholder, initial string, inputType textfield.InputType) {
	builder.children = append(builder.children, primitives.Text(label).FontSize(builder.session.scaledFontSize(13)))
	if value, ok := builder.session.values[key]; ok {
		initial = value
	}
	field := textfield.New(
		textfield.InitialValue(initial),
		textfield.Placeholder(placeholder),
		textfield.InputTypeOpt(inputType),
		textfield.A11yLabel(label),
		textfield.MaxLength(2048),
		textfield.PainterOpt(material3.TextFieldPainter{Theme: builder.session.theme}),
		textfield.OnChange(func(value string) { builder.session.values[key] = value }),
	)
	builder.fields[key] = field
	builder.children = append(builder.children, field)
}

func (builder *commandScreenBuilder) addAction(label string, action func()) {
	builder.children = append(builder.children, builder.session.newButton(label, action))
}

func (builder *commandScreenBuilder) buildSetupScreen() {
	session := builder.session
	builder.children = append(builder.children, primitives.Text(session.translate("welcome")).FontSize(session.scaledFontSize(16)))
	builder.addField("server", session.translate("server_url"), "https://", session.cfg.ServerURL, textfield.TypeText)
	builder.addField("token", session.translate("api_token"), session.translate("api_token_placeholder"), session.cfg.Token, textfield.TypePassword)
	builder.addSetupToggle("save_config", "save_configuration", true)
	builder.addSetupToggle("set_default", "set_default_server", false)
	builder.addAutostartAction()
	builder.addSetupConnectionActions()
}

func (builder *commandScreenBuilder) addSetupToggle(key, labelKey string, enabledByDefault bool) {
	session := builder.session
	enabled := enabledByDefault
	if value, ok := session.values[key]; ok {
		enabled = value == "true"
	}
	label := "[ ] " + session.translate(labelKey)
	if enabled {
		label = "[x] " + session.translate(labelKey)
	}
	builder.addAction(label, func() {
		session.values[key] = strconv.FormatBool(!enabled)
		session.app.SetRoot(session.buildCommandScreen())
	})
}

func (builder *commandScreenBuilder) addAutostartAction() {
	session := builder.session
	if session.cfg.AutostartEnabled == nil || session.cfg.SetAutostart == nil {
		return
	}
	enabled := session.cfg.AutostartEnabled()
	label := "[ ] " + session.translate("start_automatically")
	if enabled {
		label = "[x] " + session.translate("start_automatically")
	}
	builder.addAction(label, func() {
		if err := session.cfg.SetAutostart(!enabled); err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.app.SetRoot(session.buildCommandScreen())
	})
}

func (builder *commandScreenBuilder) addSetupConnectionActions() {
	session := builder.session
	fields := builder.fields
	builder.addAction(session.translate("test_connection"), func() {
		builder.testSetupConnection(fields["server"].Text(), fields["token"].Text())
	})
	builder.addAction(session.translate("connect"), func() {
		builder.connectFromSetup(fields["server"].Text(), fields["token"].Text())
	})
}

func (builder *commandScreenBuilder) testSetupConnection(serverValue, token string) {
	session := builder.session
	_, serverVersion, err := session.validateServerConnection(serverValue, token)
	if err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	session.values["server"] = strings.TrimSpace(serverValue)
	session.values["token"] = token
	session.showResults([]string{i18n.TranslateFormat(session.cfg.Language, "gui.connection_success", "version", serverVersion.Version)})
}

func (builder *commandScreenBuilder) connectFromSetup(serverValue, token string) {
	session := builder.session
	serverURL := strings.TrimSpace(serverValue)
	apiClient, _, err := session.validateServerConnection(serverURL, token)
	if err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	if err := builder.saveSetup(serverURL, token); err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	session.cfg.ServerURL = serverURL
	session.cfg.Token = token
	session.cfg.FirstRun = false
	session.api = apiClient
	session.screen = ""
	session.values = nil
	session.output = nil
	session.error = ""
	session.app.SetRoot(session.buildMainWindow())
}

func (builder *commandScreenBuilder) saveSetup(serverURL, token string) error {
	session := builder.session
	if session.values["save_config"] == "false" {
		return nil
	}
	setDefault := session.values["set_default"] == "true"
	if session.cfg.SaveSetup != nil {
		return session.cfg.SaveSetup(serverURL, token, true, setDefault)
	}
	if session.cfg.SaveServer != nil {
		return session.cfg.SaveServer(serverURL, token)
	}
	return fmt.Errorf("%s", session.translate("error.setup_storage_unavailable"))
}

func (builder *commandScreenBuilder) buildSearchScreen() {
	session := builder.session
	fields := builder.fields
	addField := builder.addField
	addAction := builder.addAction
	addField("query", session.translate("search_query"), session.translate("search_query_placeholder"), "", textfield.TypeSearch)
	addField("page", session.translate("page"), "1", "1", textfield.TypeNumber)
	addField("limit", session.translate("results_per_page"), "20", "20", textfield.TypeNumber)
	addField("engines", session.translate("engines_comma_separated"), session.translate("all_engines"), "", textfield.TypeText)
	addAction(session.translate("search"), func() {
		query := strings.TrimSpace(fields["query"].Text())
		if query == "" {
			session.showError(session.translate("error.search_query_required"))
			return
		}
		var engines []string
		for _, name := range strings.Split(fields["engines"].Text(), ",") {
			if name = strings.TrimSpace(name); name != "" {
				engines = append(engines, name)
			}
		}
		response, err := session.api.Search(query, guiPositiveInt(fields["page"].Text(), 1), guiPositiveInt(fields["limit"].Text(), 20), engines)
		if err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		rows := []string{i18n.TranslateFormat(session.cfg.Language, "gui.search_summary", "count", response.Count, "milliseconds", response.SearchTimeMS)}
		for _, result := range response.Results {
			rows = append(rows, i18n.TranslateFormat(session.cfg.Language, "gui.search_result", "title", result.Title, "engine", result.Engine, "url", result.URL))
		}
		session.showResults(rows)
	})
}

func (builder *commandScreenBuilder) buildEnginesScreen() {
	session := builder.session
	addAction := builder.addAction
	addAction(session.translate("all_engines"), func() { session.loadEngineRows("all") })
	addAction(session.translate("enabled_engines"), func() { session.loadEngineRows("enabled") })
	addAction(session.translate("disabled_engines"), func() { session.loadEngineRows("disabled") })
	addAction(session.translate("refresh"), func() { session.loadEngineRows("all") })
}

func (builder *commandScreenBuilder) buildHealthScreen() {
	session := builder.session
	addAction := builder.addAction
	addAction(session.translate("check_health"), func() {
		if session.api == nil {
			session.showError(session.translate("error.server_unconfigured"))
			return
		}
		healthy, err := session.api.Health()
		if err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		if !healthy {
			session.showError(session.translate("error.health_failed"))
			return
		}
		session.showResults([]string{session.translate("health_healthy")})
	})
}

func (builder *commandScreenBuilder) buildBangsScreen() {
	session := builder.session
	fields := builder.fields
	addField := builder.addField
	addAction := builder.addAction
	addField("filter", session.translate("filter_shortcuts"), session.translate("filter_shortcuts_placeholder"), "", textfield.TypeSearch)
	addAction(session.translate("load_shortcuts"), func() { session.loadBangRows(fields["filter"].Text()) })
}

func (builder *commandScreenBuilder) buildProbeScreen() {
	session := builder.session
	fields := builder.fields
	addField := builder.addField
	addAction := builder.addAction
	addField("engines", session.translate("engines"), session.translate("engines_placeholder"), "", textfield.TypeText)
	addField("query", session.translate("test_query"), "test", "test", textfield.TypeSearch)
	verbose := session.values["verbose"] == "true"
	verboseText := session.translate("verbose_off")
	if verbose {
		verboseText = session.translate("verbose_on")
	}
	addAction(verboseText, func() {
		session.values["verbose"] = strconv.FormatBool(!verbose)
		session.app.SetRoot(session.buildCommandScreen())
	})
	addAction(session.translate("probe_engines"), func() { session.probe(fields["engines"].Text(), fields["query"].Text(), verbose) })
}

func (builder *commandScreenBuilder) buildLoginScreen() {
	session := builder.session
	fields := builder.fields
	addField := builder.addField
	addAction := builder.addAction
	serverURL := session.cfg.ServerURL
	addField("server", session.translate("server_url"), "https://server.example", serverURL, textfield.TypeText)
	addField("token", session.translate("api_token"), session.translate("api_token_placeholder"), "", textfield.TypePassword)
	addAction(session.translate("save_login"), func() {
		serverURL := strings.TrimSpace(fields["server"].Text())
		token := strings.TrimSpace(fields["token"].Text())
		parsed, err := url.ParseRequestURI(serverURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			session.showError(session.translate("error.server_url_invalid"))
			return
		}
		if token == "" {
			session.showError(session.translate("error.api_token_required"))
			return
		}
		if session.cfg.SaveLogin == nil {
			session.showError(session.translate("error.login_storage_unavailable"))
			return
		}
		if err := session.cfg.SaveLogin(serverURL, token); err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.cfg.ServerURL = serverURL
		session.cfg.Token = token
		session.api = api.NewAPIClient(serverURL, token, session.cfg.Timeout, session.cfg.APIVersion)
		session.api.SetRetryPolicy(session.cfg.Retry, session.cfg.RetryDelay)
		session.api.SetLanguage(session.cfg.Language)
		session.api.SetOwnerTokenSaver(session.cfg.SaveOwnerToken)
		session.showResults([]string{session.translate("login_saved")})
	})
}

func (builder *commandScreenBuilder) buildFavoritesScreen() {
	session := builder.session
	fields := builder.fields
	addField := builder.addField
	addAction := builder.addAction
	addField("url", session.translate("favorite_url"), "https://", "", textfield.TypeText)
	addField("title", session.translate("favorite_title"), "", "", textfield.TypeText)
	addField("thumbnail", session.translate("favorite_thumbnail"), "https://", "", textfield.TypeText)
	addField("source", session.translate("favorite_source"), "", "", textfield.TypeText)
	addField("id", session.translate("favorite_id"), "1", "1", textfield.TypeNumber)
	addAction(session.translate("favorites_list"), func() {
		favorites, err := session.api.ListFavorites()
		if err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		rows := make([]string, 0, len(favorites))
		for _, favorite := range favorites {
			rows = append(rows, i18n.TranslateFormat(session.cfg.Language, "gui.favorite_row", "id", favorite.ID, "title", favorite.Title, "url", favorite.URL))
		}
		session.showResults(rows)
	})
	addAction(session.translate("favorites_add"), func() {
		if err := session.api.AddFavorite(api.Favorite{URL: strings.TrimSpace(fields["url"].Text()), Title: strings.TrimSpace(fields["title"].Text()), Thumbnail: strings.TrimSpace(fields["thumbnail"].Text()), Source: strings.TrimSpace(fields["source"].Text())}); err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.showResults([]string{session.translate("favorite_added")})
	})
	addAction(session.translate("favorites_remove"), func() {
		id, err := strconv.ParseInt(strings.TrimSpace(fields["id"].Text()), 10, 64)
		if err != nil || id <= 0 {
			session.showError(session.translate("error.favorite_id_invalid"))
			return
		}
		if err := session.api.RemoveFavorite(id); err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.showResults([]string{session.translate("favorite_removed")})
	})
	addAction(session.translate("favorites_clear"), func() {
		session.confirmClearFavorites()
	})
}

func (builder *commandScreenBuilder) buildApiScreen() {
	session := builder.session
	fields := builder.fields
	addField := builder.addField
	addAction := builder.addAction
	addField("method", session.translate("api_method"), "GET", "GET", textfield.TypeText)
	addField("path", session.translate("api_path"), "/api/v1/stats", "/api/v1/stats", textfield.TypeText)
	addField("body", session.translate("api_body"), session.translate("api_body_placeholder"), "", textfield.TypeText)
	addField("token_file", session.translate("api_token_file"), session.translate("api_token_file_placeholder"), "", textfield.TypeText)
	addField("output_file", session.translate("api_output_file"), session.translate("api_output_file_placeholder"), "", textfield.TypeText)
	builder.children = append(builder.children, primitives.Text(session.translate("api_instructions")).FontSize(session.scaledFontSize(13)))
	addAction(session.translate("api_send"), func() {
		rows, err := session.requestAPIRoute(fields["method"].Text(), fields["path"].Text(), fields["body"].Text(), fields["token_file"].Text(), fields["output_file"].Text())
		if err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.showResults(rows)
	})
}

func (builder *commandScreenBuilder) buildUpdateScreen() {
	session := builder.session
	addAction := builder.addAction
	addAction(session.translate("check_update"), func() {
		if session.cfg.CheckUpdate == nil {
			session.showError(session.translate("error.update_unavailable"))
			return
		}
		status, err := session.cfg.CheckUpdate()
		if err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.showResults([]string{status})
	})
	addAction(session.translate("apply_update"), func() {
		if session.cfg.ApplyUpdate == nil {
			session.showError(session.translate("error.update_unavailable"))
			return
		}
		if err := session.cfg.ApplyUpdate(); err != nil {
			session.showError(guiErrorMessage(session.cfg.Language, err))
			return
		}
		session.showResults([]string{session.translate("update_started")})
	})
}

func (session *guiSession) confirmClearFavorites() {
	confirmation := dialog.New(
		dialog.Title(session.translate("favorites_clear")),
		dialog.Content(primitives.Text(session.translate("favorites_clear_confirm"))),
		dialog.Actions(
			dialog.Action{Label: session.translate("cancel"), Variant: dialog.VariantTextOnly},
			dialog.Action{Label: session.translate("favorites_clear"), Default: true, OnClick: func() {
				if err := session.api.ClearFavorites(); err != nil {
					session.showError(guiErrorMessage(session.cfg.Language, err))
					return
				}
				session.showResults([]string{session.translate("favorites_cleared")})
			}},
		),
		dialog.PainterOpt(material3.DialogPainter{Theme: session.theme}),
	)
	confirmation.Show(session.app.Window().Context())
}

func (session *guiSession) newButton(label string, action func()) *button.Widget {
	return button.New(
		button.Text(label),
		button.A11yHint(label),
		button.PainterOpt(material3.ButtonPainter{Theme: session.theme}),
		button.OnClick(action),
	)
}

func (session *guiSession) loadEngineRows(filter string) {
	body, err := session.api.FetchURLResponseBytes(session.api.GetAPIBaseURL() + "/engines")
	if err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	var response struct {
		OK   bool `json:"ok"`
		Data []struct {
			Name        string `json:"name"`
			DisplayName string `json:"display_name"`
			Enabled     bool   `json:"enabled"`
			Available   bool   `json:"available"`
			Tier        int    `json:"tier"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	if !response.OK {
		session.showError(response.Error)
		return
	}
	rows := make([]string, 0, len(response.Data))
	for _, engine := range response.Data {
		if filter == "enabled" && !engine.Enabled || filter == "disabled" && engine.Enabled {
			continue
		}
		rows = append(rows, i18n.TranslateFormat(session.cfg.Language, "gui.engine_summary", "display_name", engine.DisplayName, "name", engine.Name, "enabled", engine.Enabled, "available", engine.Available, "tier", engine.Tier))
	}
	session.showResults(rows)
}

func (session *guiSession) loadBangRows(filter string) {
	body, err := session.api.FetchURLResponseBytes(session.api.GetAPIBaseURL() + "/bangs")
	if err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	var response struct {
		OK   bool `json:"ok"`
		Data []struct {
			Bang        string `json:"bang"`
			EngineName  string `json:"engine_name"`
			DisplayName string `json:"display_name"`
			ShortCode   string `json:"short_code"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	if !response.OK {
		session.showError(response.Error)
		return
	}
	filter = strings.ToLower(strings.TrimSpace(filter))
	rows := make([]string, 0, len(response.Data))
	for _, bang := range response.Data {
		line := fmt.Sprintf("%s — %s — %s (%s)", bang.Bang, bang.DisplayName, bang.EngineName, bang.ShortCode)
		if filter == "" || strings.Contains(strings.ToLower(line), filter) {
			rows = append(rows, line)
		}
	}
	session.showResults(rows)
}

func (session *guiSession) probe(engineText, query string, verbose bool) {
	query = strings.TrimSpace(query)
	if query == "" {
		session.showError(session.translate("error.test_query_required"))
		return
	}
	names, err := session.probeEngineNames(engineText)
	if err != nil {
		session.showError(guiErrorMessage(session.cfg.Language, err))
		return
	}
	if len(names) == 0 {
		session.showError(session.translate("error.engine_ids_required"))
		return
	}
	rows := make([]string, 0, len(names))
	for _, name := range names {
		rows = append(rows, session.probeEngine(name, query, verbose)...)
	}
	session.showResults(rows)
}

func (session *guiSession) probeEngineNames(engineText string) ([]string, error) {
	engineText = strings.TrimSpace(engineText)
	if engineText != "*" {
		var names []string
		for _, name := range strings.Split(engineText, ",") {
			if name = strings.TrimSpace(name); name != "" {
				names = append(names, name)
			}
		}
		return names, nil
	}
	body, err := session.api.FetchURLResponseBytes(session.api.GetAPIBaseURL() + "/engines")
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(response.Data))
	for _, engine := range response.Data {
		names = append(names, engine.Name)
	}
	return names, nil
}

func (session *guiSession) probeEngine(name, query string, verbose bool) []string {
	started := time.Now()
	response, err := session.api.Search(query, 1, 20, []string{name})
	if err != nil {
		return []string{i18n.TranslateFormat(session.cfg.Language, "gui.probe_failed", "name", name, "error", err.Error())}
	}
	rows := []string{i18n.TranslateFormat(session.cfg.Language, "gui.probe_summary", "name", name, "count", response.Count, "milliseconds", time.Since(started).Milliseconds())}
	if verbose {
		stats := api.CountSearchResultFields(response.Results)
		rows = append(rows, i18n.TranslateFormat(session.cfg.Language, "gui.probe_fields",
			"thumbnail", stats[api.SearchFieldStatHasThumbnail], "preview", stats[api.SearchFieldStatHasPreviewURL],
			"download", stats[api.SearchFieldStatHasDownloadURL], "duration", stats[api.SearchFieldStatHasDuration],
			"views", stats[api.SearchFieldStatHasViews]))
		rows = append(rows, session.probeEngineCapabilities(name)...)
	}
	return rows
}

func (session *guiSession) probeEngineCapabilities(name string) []string {
	body, err := session.api.FetchURLResponseBytes(session.api.GetAPIBaseURL() + "/engines/" + url.PathEscape(name))
	if err != nil {
		return nil
	}
	var details struct {
		Data struct {
			Capabilities map[string]interface{} `json:"capabilities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &details); err != nil {
		return nil
	}
	return []string{session.translate("capabilities") + ": " + fmt.Sprint(details.Data.Capabilities)}
}

func (session *guiSession) showResults(rows []string) {
	session.output = rows
	session.error = ""
	session.app.SetRoot(session.buildCommandScreen())
}

func (session *guiSession) validateServerConnection(serverURL, token string) (*api.APIClient, *api.VersionResponse, error) {
	parsed, err := url.ParseRequestURI(strings.TrimSpace(serverURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, nil, fmt.Errorf("%s", session.translate("error.server_url_invalid"))
	}
	client := api.NewAPIClient(serverURL, token, session.cfg.Timeout, session.cfg.APIVersion)
	client.SetRetryPolicy(session.cfg.Retry, session.cfg.RetryDelay)
	client.SetLanguage(session.cfg.Language)
	client.SetOwnerTokenSaver(session.cfg.SaveOwnerToken)
	healthy, err := client.Health()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", session.translate("error.connection_failed"), err)
	}
	if !healthy {
		return nil, nil, fmt.Errorf("%s", session.translate("error.server_not_healthy"))
	}
	serverVersion, err := client.GetVersion()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", session.translate("error.server_info_failed"), err)
	}
	if strings.TrimSpace(token) != "" {
		if _, err := client.CheckAuth(); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", session.translate("error.api_token_invalid"), err)
		}
	}
	return client, serverVersion, nil
}

func (session *guiSession) requestAPIRoute(method, apiPath, requestBody, tokenFilePath, binaryOutputPath string) ([]string, error) {
	if session.api == nil {
		return nil, fmt.Errorf("%s", session.translate("error.server_unconfigured"))
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	requestBody = strings.TrimSpace(requestBody)
	bodyReader, err := session.apiRequestBody(method, requestBody)
	if err != nil {
		return nil, err
	}
	response, err := session.api.DoAPIRequest(method, strings.TrimSpace(apiPath), bodyReader)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	return session.renderAPIResponse(response, method, tokenFilePath, binaryOutputPath)
}

func (session *guiSession) apiRequestBody(method, requestBody string) (io.Reader, error) {
	if (method == http.MethodGet || method == http.MethodHead) && requestBody != "" {
		return nil, fmt.Errorf("%s", session.translate("api_body_not_supported"))
	}
	var bodyReader io.Reader
	if requestBody != "" {
		if !json.Valid([]byte(requestBody)) {
			return nil, fmt.Errorf("%s", session.translate("api_body_invalid"))
		}
		bodyReader = strings.NewReader(requestBody)
	}
	return bodyReader, nil
}

func (session *guiSession) renderAPIResponse(response *http.Response, method, tokenFilePath, binaryOutputPath string) ([]string, error) {
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, session.apiStatusError(response)
	}
	if response.StatusCode == http.StatusNoContent || method == http.MethodHead {
		return []string{i18n.TranslateFormat(session.cfg.Language, "gui.api_status", "status", response.StatusCode)}, nil
	}
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		if err := api.PersistBinaryResponse(strings.TrimSpace(binaryOutputPath), response.Body); err != nil {
			return nil, err
		}
		return []string{
			i18n.TranslateFormat(session.cfg.Language, "gui.api_status", "status", response.StatusCode),
			i18n.TranslateFormat(session.cfg.Language, "gui.api_binary_saved", "path", strings.TrimSpace(binaryOutputPath)),
		}, nil
	}
	return session.renderJSONAPIResponse(response, tokenFilePath)
}

func (session *guiSession) apiStatusError(response *http.Response) error {
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, GUIAPIResponseMaxBytes+1))
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.Translate(session.cfg.Language, "cli.api.error_response_read"), err)
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		if redacted, redactErr := api.RedactTokenFields(responseBody); redactErr == nil {
			responseBody = redacted
		} else {
			responseBody = nil
		}
	} else {
		responseBody = nil
	}
	return &api.StatusError{StatusCode: response.StatusCode, Body: string(responseBody)}
}

func (session *guiSession) renderJSONAPIResponse(response *http.Response, tokenFilePath string) ([]string, error) {
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, GUIAPIResponseMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.Translate(session.cfg.Language, "cli.api.response_read"), err)
	}
	if len(responseBody) > GUIAPIResponseMaxBytes {
		return nil, fmt.Errorf("%s", session.translate("api_response_too_large"))
	}
	if err := session.api.CaptureIssuedOwnerToken(responseBody); err != nil {
		return nil, err
	}
	if err := api.SaveIssuedLinkedToken(responseBody, strings.TrimSpace(tokenFilePath)); err != nil {
		return nil, err
	}
	redacted, err := api.RedactTokenFields(responseBody)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.Translate(session.cfg.Language, "cli.api.response_redact"), err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, redacted, "", "  "); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.Translate(session.cfg.Language, "cli.api.response_format"), err)
	}
	return strings.Split(indented.String(), "\n"), nil
}

func (session *guiSession) showError(message string) {
	session.error = message
	session.output = nil
	session.app.SetRoot(session.buildCommandScreen())
	alert := dialog.New(
		dialog.Title(session.translate("error.title")),
		dialog.Content(primitives.Text(message)),
		dialog.Actions(dialog.Action{Label: session.translate("ok"), Default: true}),
		dialog.PainterOpt(material3.DialogPainter{Theme: session.theme}),
	)
	alert.Show(session.app.Window().Context())
}

func guiErrorMessage(language string, err error) string {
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
			if json.Unmarshal(body, &response) == nil && strings.TrimSpace(response.Message) != "" {
				return response.Message
			}
		}
		return i18n.TranslateFormat(language, "cli.error.server_status", "status", statusError.StatusCode)
	}
	return err.Error()
}

func guiPositiveInt(value string, fallback int) int {
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || parsed < 1 {
		return fallback
	}
	return parsed
}
