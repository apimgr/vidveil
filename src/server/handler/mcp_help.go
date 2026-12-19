// SPDX-License-Identifier: MIT
package handler

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/apimgr/vidveil/src/swagger"
)

type mcpHelpTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type mcpHelpDocument struct {
	Enabled bool          `json:"enabled"`
	URL     string        `json:"url"`
	Aliases []string      `json:"aliases"`
	Auth    mcpHelpAuth   `json:"auth"`
	Tools   []mcpHelpTool `json:"tools"`
	Project string        `json:"project"`
}

type mcpHelpAuth struct {
	Scheme string `json:"scheme"`
}

// HelpMCPPage renders MCP connection guidance for the always-enabled endpoint.
func (h *ServerHandler) HelpMCPPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APIHelpMCP) {
		return
	}
	tools := mcpPublicTools(h.appConfig, r)
	canonical := h.appConfig.APIBasePath() + "/server/mcp"
	h.renderServerTemplate(w, r, "server-help-mcp", map[string]interface{}{
		"MCPProjectName": paths.ProjectName,
		"MCPURL":         urlvar.BuildPageURL(r, canonical),
		"MCPAPIURL":      urlvar.BuildPageURL(r, "/api/mcp"),
		"MCPAliasURL":    urlvar.BuildPageURL(r, "/mcp"),
		"MCPTools":       tools,
		"MCPProject":     h.appConfig.Server.Pages.Help.MCP,
	})
}

// APIHelpMCP returns connection metadata and the live public-operation list.
func (h *ServerHandler) APIHelpMCP(w http.ResponseWriter, r *http.Request) {
	canonical := h.appConfig.APIBasePath() + "/server/mcp"
	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"ok": true,
		"data": mcpHelpDocument{
			Enabled: true,
			URL:     urlvar.BuildPageURL(r, canonical),
			Aliases: []string{urlvar.BuildPageURL(r, "/api/mcp"), urlvar.BuildPageURL(r, "/mcp")},
			Auth:    mcpHelpAuth{Scheme: "Bearer"},
			Tools:   mcpPublicTools(h.appConfig, r),
			Project: h.appConfig.Server.Pages.Help.MCP,
		},
	})
}

// mcpPublicTools derives public API operations from the live OpenAPI document.
// MCP still requires a Bearer token to call every operation.
func mcpPublicTools(appConfig *config.AppConfig, r *http.Request) []mcpHelpTool {
	if appConfig == nil {
		return []mcpHelpTool{}
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal([]byte(swagger.GenerateSpec(appConfig, r)), &document); err != nil {
		return []mcpHelpTool{}
	}

	methods := map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true}
	var tools []mcpHelpTool
	for path, operations := range document.Paths {
		if !strings.HasPrefix(path, appConfig.APIBasePath()+"/") {
			continue
		}
		if strings.Contains(path, "/server/preferences") || strings.Contains(path, "/server/mcp") {
			continue
		}
		for method, raw := range operations {
			if !methods[method] {
				continue
			}
			var operation struct {
				ID          string `json:"operationId"`
				Description string `json:"description"`
				Security    []any  `json:"security"`
			}
			if json.Unmarshal(raw, &operation) != nil || operation.ID == "" || len(operation.Security) > 0 {
				continue
			}
			tools = append(tools, mcpHelpTool{Name: operation.ID, Description: operation.Description})
		}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}
