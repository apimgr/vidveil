// SPDX-License-Identifier: MIT
// See AI.md PART 14 for API/Swagger rules
package swagger

import (
	"embed"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

//go:embed openapi.json
var generatedOpenAPIFS embed.FS

// GenerateSourceSpec returns the canonical versioned superset written by specgen.
func GenerateSourceSpec() string {
	request := &http.Request{Host: "generated.invalid", URL: &url.URL{Scheme: "https", Host: "generated.invalid"}}
	return generateSourceSpec(nil, request)
}

// GenerateSpec generates the OpenAPI 3.0 specification.
// servers[0].url is resolved per request via BuildURL (AI.md PART 8/12) —
// never a static/frozen value, so it matches the Host/proto the client
// actually used, including behind a reverse proxy or over Tor.
func generateSourceSpec(appConfig *config.AppConfig, r *http.Request) string {
	apiBase := "/api/v1"
	if appConfig != nil {
		apiBase = appConfig.APIBasePath()
	}
	document := sourceSpecDocument(apiBase)
	builder := sourceSpecBuilder{apiBase: apiBase, paths: document["paths"].(map[string]interface{})}
	builder.addCatalogOperations()
	builder.addSecurityOperations()
	builder.addGraphQLOperations()
	builder.addMCPAndFavoriteOperations()
	builder.addContactOperation()
	builder.addBrowserReportOperation()
	builder.addPreferenceOperations()
	builder.addOwnerTokenOperations()
	builder.addProxyOperations()
	synchronizeRouteDefinitions(builder.paths, apiBase)
	setOpenAPIServerURL(document, sourceServerURL(r))
	data, _ := json.MarshalIndent(document, "", "  ")
	return string(data)
}

func sourceSpecDocument(apiBase string) map[string]interface{} {
	return map[string]interface{}{
		"openapi": "3.0.0",
		"info": map[string]interface{}{
			"title":       "VidVeil API",
			"description": "Privacy-respecting meta search for adult video content",
			"version":     "1.0.0",
			"license": map[string]string{
				"name": "MIT",
				"url":  "https://opensource.org/licenses/MIT",
			},
		},
		"paths":      sourceSpecBasePaths(apiBase),
		"components": sourceSpecComponents(),
	}
}

func sourceSpecBasePaths(apiBase string) map[string]interface{} {
	paths := map[string]interface{}{
		apiBase + "/search":         sourceSearchPath(),
		apiBase + "/search/batch":   sourceBatchSearchPath(),
		apiBase + "/engines":        sourceEnginesPath(),
		apiBase + "/engines/health": sourceEngineHealthPath(),
		apiBase + "/server/healthz": sourceHealthPath(),
		apiBase + "/search.rss":     sourceRSSPath(),
		apiBase + "/search.atom":    sourceAtomPath(),
	}
	return paths
}

func sourceSearchPath() map[string]interface{} {
	return map[string]interface{}{"get": map[string]interface{}{
		"operationId": "searchVideos", "summary": "Search videos",
		"description": "Search across multiple adult video engines",
		"parameters":  searchQueryParameters(),
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": "Search results with optional spell suggestion",
			"content": map[string]interface{}{
				"application/json": map[string]interface{}{"schema": map[string]string{"type": "object"}},
				"text/plain":       map[string]interface{}{"schema": map[string]string{"type": "string"}},
			},
		}},
	}}
}

func searchQueryParameters() []map[string]interface{} {
	return []map[string]interface{}{
		querySpecParameter("q", "Search query; supports bang syntax such as !ph and !xv.", "string", true),
		querySpecParameter("page", "Page number (default: 1).", "integer", false),
		querySpecParameter("limit", "Optional result count from 1 through 250; omitted values use the saved preference or configured default.", "integer", false),
		querySpecParameter("engines", "Comma-separated or repeated engine names; overrides the browser's engine selection.", "string", false),
		querySpecParameter("show_ai", "Include AI-generated results (0 or 1); otherwise use the saved preference.", "string", false),
		querySpecParameter("preview_first", "Put previewable results first (0 or 1); otherwise use the saved preference.", "string", false),
		querySpecParameter("sort", "Result ordering: duration-desc, duration-asc, views, quality, or empty for relevance.", "string", false),
		querySpecParameter("quality", "Minimum quality preset: 4k, 1080, or 720.", "string", false),
		querySpecParameter("min_quality", "Minimum video height in pixels; positive integer, otherwise use the saved preference (default: 360).", "integer", false),
		querySpecParameter("duration", "Duration preset: short (under 10 minutes), medium (10–30 minutes), or long (30 minutes or more).", "string", false),
		querySpecParameter("min_duration", "Minimum duration in seconds; positive integer, otherwise use the saved preference (default: 600).", "integer", false),
		querySpecParameter("session", "Opaque search-session identifier used to keep paginated requests in the same session.", "string", false),
		querySpecParameter("nocache", "Set to 1 to bypass the result cache.", "string", false),
		querySpecParameter("display", "Set to human to add localized presentation values under data.display.", "string", false),
		querySpecParameter("display_offset", "Prior result count used by browser SSE presentation; ignored by direct clients.", "integer", false),
	}
}

func sourceBatchSearchPath() map[string]interface{} {
	return map[string]interface{}{"post": map[string]interface{}{
		"operationId": "batchSearch", "summary": "Batch search",
		"description": "Search multiple queries in one request (max 5 queries)",
		"requestBody": map[string]interface{}{"required": true,
			"content": map[string]interface{}{"application/json": map[string]interface{}{
				"schema": map[string]interface{}{
					"type": "object", "properties": map[string]interface{}{
						"queries": map[string]interface{}{"type": "array", "maxItems": 5,
							"description": "List of search queries", "items": map[string]string{"type": "string"}},
					}, "required": []string{"queries"},
				},
			}},
		},
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": "Batch search results",
			"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]string{"type": "object"}}},
		}},
	}}
}

func sourceEnginesPath() map[string]interface{} {
	return map[string]interface{}{"get": map[string]interface{}{
		"operationId": "listEngines", "summary": "List engines",
		"description": "Get all search engines with status and privacy scores",
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": "Engine list with privacy metadata",
			"content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
				"type": "array",
				"items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
					"check_status": map[string]interface{}{"type": "string", "enum": []string{"ok", "degraded", "error"}},
				}},
			}}},
		}},
	}}
}

func sourceEngineHealthPath() map[string]interface{} {
	return map[string]interface{}{"get": map[string]interface{}{
		"operationId": "getEngineHealth", "summary": "Engine health",
		"description": "Get engine health including circuit breaker state and the cached health registry status for each enabled engine.",
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": "Engine health data",
			"content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
				"type": "array",
				"items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
					"check_status": map[string]interface{}{"type": "string", "enum": []string{"ok", "degraded", "error"}, "description": "Cached status from the shared health registry for enabled engines; omitted when the engine is disabled."},
					"health":       map[string]interface{}{"type": "object", "description": "Detailed engine health statistics."},
				}},
			}}},
		}},
	}}
}

func sourceHealthPath() map[string]interface{} {
	return map[string]interface{}{"get": map[string]interface{}{
		"operationId": "getServerHealth", "summary": "Health check",
		"description": "Get API health status (per AI.md PART 13)",
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": "Healthy",
			"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]string{"type": "object"}}},
		}},
	}}
}

func sourceRSSPath() map[string]interface{} {
	return sourceFeedPath("getSearchRSSFeed", "RSS feed", "Search results as RSS 2.0 feed", "application/rss+xml")
}

func sourceAtomPath() map[string]interface{} {
	return sourceFeedPath("getSearchAtomFeed", "Atom feed", "Search results as Atom 1.0 feed", "application/atom+xml")
}

func sourceFeedPath(operationID, summary, description, mediaType string) map[string]interface{} {
	return map[string]interface{}{"get": map[string]interface{}{
		"operationId": operationID, "summary": summary, "description": description,
		"parameters": []map[string]interface{}{{
			"name": "q", "in": "query", "required": true, "description": "Search query",
			"schema": map[string]string{"type": "string"},
		}, querySpecParameter("page", "Page number (default: 1).", "integer", false), querySpecParameter("engines", "Comma-separated or repeated engine names.", "string", false)},
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": description,
			"content":     map[string]interface{}{mediaType: map[string]interface{}{"schema": map[string]string{"type": "string"}}},
		}},
	}}
}

func sourceSpecComponents() map[string]interface{} {
	return map[string]interface{}{"securitySchemes": map[string]interface{}{
		"BearerAuth":        map[string]interface{}{"type": "http", "scheme": "bearer", "bearerFormat": "VidVeil bearer token"},
		"OwnerTokenAuth":    map[string]interface{}{"type": "http", "scheme": "bearer", "bearerFormat": "own_ token"},
		"OperatorTokenAuth": map[string]interface{}{"type": "http", "scheme": "bearer", "bearerFormat": "adm_ token"},
		"ServiceTokenAuth":  map[string]interface{}{"type": "http", "scheme": "bearer", "bearerFormat": "mtr_ token"},
	}}
}

type sourceSpecBuilder struct {
	apiBase string
	paths   map[string]interface{}
}

func (b sourceSpecBuilder) addOperation(path, method, id, summary, description string, parameters []map[string]interface{}, requestBody map[string]interface{}) {
	pathName := b.apiBase + path
	pathItem, ok := b.paths[pathName].(map[string]interface{})
	if !ok {
		pathItem = map[string]interface{}{}
		b.paths[pathName] = pathItem
	}
	operation := map[string]interface{}{
		"operationId": id, "summary": summary, "description": description,
		"responses": map[string]interface{}{"200": map[string]interface{}{
			"description": "Successful response",
			"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]string{"type": "object"}}},
		}},
	}
	if len(parameters) > 0 {
		operation["parameters"] = parameters
	}
	if requestBody != nil {
		operation["requestBody"] = requestBody
	}
	pathItem[method] = operation
}

func querySpecParameter(name, description, typ string, required bool) map[string]interface{} {
	return map[string]interface{}{"name": name, "in": "query", "required": required, "description": description, "schema": map[string]string{"type": typ}}
}

func pathSpecParameter(name, description string) map[string]interface{} {
	return map[string]interface{}{"name": name, "in": "path", "required": true, "description": description, "schema": map[string]string{"type": "string"}}
}

func objectSpecBody(properties map[string]interface{}, required []string, mediaType string) map[string]interface{} {
	return map[string]interface{}{"required": true, "content": map[string]interface{}{
		mediaType: map[string]interface{}{"schema": map[string]interface{}{"type": "object", "properties": properties, "required": required}},
	}}
}

func stringSpecProperty(description string) map[string]string {
	return map[string]string{"type": "string", "description": description}
}

func (b sourceSpecBuilder) addCatalogOperations() {
	b.addOperation("/bangs", "get", "listBangs", "List bang shortcuts", "Return all available bang shortcuts and their search engines.", nil, nil)
	b.addOperation("/bangs/autocomplete", "get", "autocompleteBangs", "Autocomplete bang shortcuts", "Return popular search terms or matching bang shortcuts.", []map[string]interface{}{querySpecParameter("q", "Search text or bang prefix", "string", false)}, nil)
	b.addOperation("/engines/{name}", "get", "getEngineDetails", "Get search engine details", "Return the status and capabilities of a named search engine.", []map[string]interface{}{pathSpecParameter("name", "Engine identifier")}, nil)
	b.addOperation("/stats", "get", "getServerStats", "Get search statistics", "Return enabled and total search engine counts.", nil, nil)
	b.addOperation("/version", "get", "getServerVersion", "Get server version", "Return version, commit, build date, and official site.", nil, nil)
	b.addOperation("/server/about", "get", "getServerAbout", "Get server about information", "Return the localized About source content with its title and format.", nil, nil)
	b.setResponseSchema("/server/about", "get", map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"title": stringSpecProperty("Application title"), "content": stringSpecProperty("Localized About source content after placeholder substitution"),
		"format": map[string]interface{}{"type": "string", "enum": []string{"markdown", "html", "text"}},
	}, "required": []string{"title", "content", "format"}})
	b.addOperation("/server/privacy", "get", "getServerPrivacy", "Get privacy information", "Return the server privacy policy and privacy signals.", nil, nil)
	b.addOperation("/server/dpo", "get", "getServerDPO", "Get DPO contact", "Return the configured DPO contact and privacy policy URL.", nil, nil)
	b.setResponseSchema("/server/dpo", "get", map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"name": map[string]string{"type": "string"}, "email": map[string]string{"type": "string"},
		"privacy_url": map[string]interface{}{"type": "string", "nullable": true},
	}, "required": []string{"name", "email", "privacy_url"}})
	b.addOperation("/server/help", "get", "getServerHelp", "Get server help", "Return usage and help information for this server.", nil, nil)
	b.addOperation("/server/help/mcp", "get", "getServerHelpMCP", "Get MCP connection help", "Return MCP endpoint metadata, connection guidance, and tools available to a valid Bearer token.", nil, nil)
	b.addOperation("/server/terms", "get", "getServerTerms", "Get server terms", "Return the localized terms source content with its title and format.", nil, nil)
	b.setResponseSchema("/server/terms", "get", map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"title": stringSpecProperty("Localized terms page title"), "content": stringSpecProperty("Localized terms source content after placeholder substitution"),
		"format": map[string]interface{}{"type": "string", "enum": []string{"markdown", "html", "text"}},
	}, "required": []string{"title", "content", "format"}})
	b.addOperation("/server/swagger", "get", "getOpenAPISpec", "Get the OpenAPI specification", "Return the generated OpenAPI JSON document.", nil, nil)
}

func (b sourceSpecBuilder) addSecurityOperations() {
	b.addOperation("/server/contact", "get", "getServerContactForm", "Get contact form description", "Return the public contact form fields and captcha descriptor without exposing recipients.", []map[string]interface{}{querySpecParameter("security_id", "Current security-report mode identifier.", "string", false)}, nil)
	b.addOperation("/server/auth/check", "get", "checkServerToken", "Check bearer token", "Return the kind of a valid bearer token without updating token use metadata or echoing the credential.", nil, nil)
	b.addOperation("/server/security", "get", "getServerSecurity", "Get security reporting information", "Return public security contacts, disclosure policy links, and published key metadata.", nil, nil)
	b.addOperation("/server/security/policy", "get", "getServerSecurityPolicy", "Get the security disclosure policy", "Return the configured or built-in disclosure policy as Markdown.", nil, nil)
	b.addOperation("/server/security/thanks", "get", "getServerSecurityThanks", "List security acknowledgments", "Return opted-in security researchers in newest-first order.", nil, nil)
	b.setResponseSchema("/server/security", "get", securityResponseSchema())
	b.setResponseSchema("/server/security/policy", "get", map[string]interface{}{"type": "object", "properties": map[string]interface{}{"policy": map[string]string{"type": "string"}}, "required": []string{"policy"}})
	b.setResponseSchema("/server/security/thanks", "get", securityThanksResponseSchema())
}

func securityResponseSchema() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"contacts": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
			"type": map[string]string{"type": "string"}, "value": map[string]string{"type": "string"},
		}, "required": []string{"type", "value"}}},
		"expires": map[string]string{"type": "string", "format": "date-time"},
		"pgp": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
			"available": map[string]string{"type": "boolean"}, "url": map[string]interface{}{"type": "string", "format": "uri", "nullable": true},
			"fingerprint": map[string]interface{}{"type": "string", "nullable": true},
		}, "required": []string{"available", "url", "fingerprint"}},
		"policy_url": map[string]string{"type": "string", "format": "uri"},
		"thanks_url": map[string]string{"type": "string", "format": "uri"},
		"report_url": map[string]string{"type": "string", "format": "uri"},
	}, "required": []string{"contacts", "expires", "pgp", "policy_url", "thanks_url"}}
}

func securityThanksResponseSchema() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"entries": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
			"credit": map[string]string{"type": "string"}, "date": map[string]string{"type": "string", "format": "date"},
			"severity": map[string]interface{}{"type": "string", "enum": []string{"critical", "high", "medium", "low", "informational"}},
		}, "required": []string{"credit", "date", "severity"}}},
	}, "required": []string{"entries"}}
}

func (b sourceSpecBuilder) addGraphQLOperations() {
	for _, annotation := range graphQLOperations {
		b.addGraphQLOperation(annotation)
	}
}

func (b sourceSpecBuilder) addGraphQLOperation(annotation operationAnnotation) {
	parameters := graphQLSpecParameters(annotation.parameters)
	var body map[string]interface{}
	if annotation.requestBody {
		body = objectSpecBody(map[string]interface{}{
			"query":         stringSpecProperty("GraphQL query document"),
			"operationName": stringSpecProperty("Name of the operation to execute"),
			"variables":     map[string]interface{}{"type": "object"},
		}, []string{"query"}, "application/json")
	}
	b.addOperation(annotation.path, annotation.method, annotation.operationID, annotation.summary, annotation.description, parameters, body)
}

func graphQLSpecParameters(annotations []parameterAnnotation) []map[string]interface{} {
	parameters := make([]map[string]interface{}, 0, len(annotations))
	for _, parameter := range annotations {
		parameters = append(parameters, querySpecParameter(parameter.name, parameter.description, parameter.schemaType, parameter.required))
	}
	return parameters
}

func (b sourceSpecBuilder) addMCPAndFavoriteOperations() {
	b.addOperation("/server/mcp", "post", "executeMCP", "Call MCP tools", "Streamable HTTP endpoint for the Model Context Protocol.", nil, nil)
	b.addOperation("/favorites/", "get", "listFavorites", "List favorites", "List private favorites belonging to the current anonymous owner.", nil, nil)
	b.addOperation("/favorites/", "post", "addFavorite", "Add a favorite", "Save a result as a private favorite for the current anonymous owner.", nil,
		objectSpecBody(favoriteSpecProperties(false), []string{"url", "title"}, "application/json"))
	b.addFavoriteImportOperation()
	b.addOperation("/favorites/{id}", "delete", "removeFavorite", "Remove a favorite", "Remove one private favorite belonging to the current anonymous owner.", []map[string]interface{}{pathSpecParameter("id", "Favorite identifier")}, nil)
	b.addOperation("/favorites/", "delete", "clearFavorites", "Clear favorites", "Remove all private favorites belonging to the current anonymous owner.", nil, nil)
}

func favoriteSpecProperties(includeDescription bool) map[string]interface{} {
	properties := map[string]interface{}{
		"url": stringSpecProperty("Result URL"), "title": stringSpecProperty("Result title"),
		"thumbnail": stringSpecProperty("Thumbnail URL"), "source": stringSpecProperty("Canonical source name"),
	}
	if includeDescription {
		properties["description"] = stringSpecProperty("Result description")
	}
	return properties
}

func (b sourceSpecBuilder) addFavoriteImportOperation() {
	items := map[string]interface{}{"type": "object", "properties": favoriteSpecProperties(true), "required": []string{"url", "title"}}
	body := objectSpecBody(map[string]interface{}{"favorites": map[string]interface{}{"type": "array", "items": items}}, []string{"favorites"}, "application/json")
	content := body["content"].(map[string]interface{})
	content["text/plain"] = map[string]interface{}{"schema": map[string]string{"type": "string", "description": "Newline-separated video page URLs"}}
	content["text/html"] = map[string]interface{}{"schema": map[string]string{"type": "string", "description": "HTML document containing video links"}}
	b.addOperation("/favorites/import", "post", "importFavorites", "Import favorites", "Import JSON favorites or extract metadata from URLs in plain text or HTML. Unsupported and unavailable sources are skipped.", nil, body)
}

func (b sourceSpecBuilder) addContactOperation() {
	definition := apiroute.Definition{Path: "/api/{api_version}/server/contact", Request: apiroute.ContactRequest{}}
	schema, _ := requestBodySchema(definition)
	properties := schema["properties"].(map[string]interface{})
	properties["email"].(map[string]interface{})["format"] = "email"
	properties["type"].(map[string]interface{})["enum"] = []string{"abuse", "dmca", "privacy", "security"}
	properties["reason"].(map[string]interface{})["enum"] = []string{"illegal_content", "terms_violation", "harassment", "malware_phishing", "other"}
	properties["request_kind"].(map[string]interface{})["enum"] = []string{"access", "export", "deletion", "correction", "opt_out", "other"}
	properties["captcha_response"].(map[string]interface{})["description"] = "Provider CAPTCHA proof; accepted on the submit step only."
	properties["captcha_id"].(map[string]interface{})["description"] = "Single-use simple CAPTCHA challenge id; pair with captcha_answer."
	properties["captcha_answer"].(map[string]interface{})["description"] = "Answer to the single-use simple CAPTCHA challenge; pair with captcha_id."
	properties["form_token"].(map[string]interface{})["maxLength"] = 128
	properties["review_token"].(map[string]interface{})["maxLength"] = 300
	properties["step"].(map[string]interface{})["enum"] = []string{"submit", "confirm", "edit"}
	properties["step"].(map[string]interface{})["maxLength"] = 10
	schema = contactSubmissionSchema(properties)
	schema["description"] = "Submit an abuse, DMCA, privacy, or security report. The initial submit step requires exactly one CAPTCHA proof (captcha_response, or captcha_id with captcha_answer), the current form_token, and no website honeypot field. It returns a review_token without delivery. The confirm step repeats the report fields with review_token and confirmed=true and does not repeat CAPTCHA. Security reports require security_id as a query parameter and use summary as the review subject; their request body has no type, subject, or message field."
	body := map[string]interface{}{"required": true, "content": map[string]interface{}{
		"application/x-www-form-urlencoded": map[string]interface{}{"schema": schema},
	}}
	parameters := []map[string]interface{}{querySpecParameter("security_id", "Current security-report mode identifier.", "string", false)}
	b.addOperation("/server/contact", "post", "submitServerContact", "Submit a contact or security report", "Submit the report in two steps: the submit step returns a review token without delivery; the confirm step repeats the fields with review_token and confirmed=true before delivery.", parameters, body)
}

func contactSubmissionSchema(properties map[string]interface{}) map[string]interface{} {
	variants := make([]map[string]interface{}, 0, 4)
	for _, reportType := range []string{"abuse", "dmca", "privacy"} {
		fields := []string{"name", "email", "subject", "message", "type", "captcha_response", "captcha_id", "captcha_answer", "form_token", "review_token", "step", "confirmed"}
		required := []string{"name", "email", "subject", "message", "type", "form_token"}
		switch reportType {
		case "abuse":
			fields = append(fields, "reported_url", "reason")
			required = append(required, "reported_url", "reason")
		case "dmca":
			fields = append(fields, "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature")
			required = append(required, "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature")
		case "privacy":
			fields = append(fields, "request_kind")
			required = append(required, "request_kind")
		}
		variantProperties := selectContactProperties(properties, fields)
		variantProperties["type"] = map[string]interface{}{"type": "string", "enum": []string{reportType}}
		variants = append(variants, map[string]interface{}{
			"type": "object", "properties": variantProperties, "required": required, "additionalProperties": false,
		})
	}
	securityFields := []string{
		"name", "email", "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix",
		"cve_requested", "disclosure_days", "credit_preference", "credit_handle", "disclosure_agreement",
		"captcha_response", "captcha_id", "captcha_answer", "form_token", "review_token", "step", "confirmed",
	}
	variants = append(variants, map[string]interface{}{
		"type": "object", "properties": selectContactProperties(properties, securityFields),
		"required":             []string{"name", "email", "component", "severity", "summary", "steps", "impact", "credit_preference", "disclosure_agreement", "form_token"},
		"additionalProperties": false,
	})
	return map[string]interface{}{"type": "object", "oneOf": variants}
}

func selectContactProperties(properties map[string]interface{}, names []string) map[string]interface{} {
	selected := make(map[string]interface{}, len(names))
	for _, name := range names {
		if property, exists := properties[name]; exists {
			selected[name] = property
		}
	}
	return selected
}

func (b sourceSpecBuilder) addBrowserReportOperation() {
	parameter := pathSpecParameter("name", "Browser report category")
	parameter["schema"] = map[string]interface{}{"type": "string", "enum": []string{"csp", "nel", "default", "deprecation", "intervention", "crash", "error"}}
	b.addOperation("/server/reports/{name}", "post", "submitBrowserReport", "Submit a browser report", "Submit a CSP, network error, browser report, or browser error report.", []map[string]interface{}{parameter},
		objectSpecBody(map[string]interface{}{}, nil, "application/reports+json"))
}

func (b sourceSpecBuilder) addPreferenceOperations() {
	b.addOperation("/server/preferences", "get", "getPreferences", "Get preferences", "Return effective guest preferences from cookies.", nil, nil)
	b.addOperation("/server/preferences", "post", "savePreferences", "Save preferences", "Apply a partial guest preference update.", nil,
		objectSpecBody(preferenceSpecProperties(), nil, "application/json"))
	b.addOperation("/server/preferences/sync", "get", "exportPreferences", "Export preferences", "Return effective preferences as a shareable import URL and code.", nil, nil)
	b.addOperation("/server/preferences/sync/import", "get", "importPreferences", "Import preferences", "Apply preference values or a share code to the current browser.", preferenceImportSpecParameters(), nil)
}

func preferenceSpecProperties() map[string]interface{} {
	return map[string]interface{}{
		"theme":                         map[string]interface{}{"type": "string", "enum": []string{"dark", "light", "auto"}},
		"lang":                          stringSpecProperty("Supported language tag"),
		"vidveil_pref_results_per_page": map[string]interface{}{"type": "string", "enum": []string{"0", "20", "50", "100"}},
		"vidveil_pref_open_new_tab":     map[string]interface{}{"type": "string", "enum": []string{"0", "1"}},
	}
}

func preferenceImportSpecParameters() []map[string]interface{} {
	return []map[string]interface{}{
		querySpecParameter("theme", "Theme value", "string", false),
		querySpecParameter("lang", "Language code", "string", false),
		querySpecParameter("vidveil_pref_results_per_page", "Results per page preference", "string", false),
		querySpecParameter("vidveil_pref_open_new_tab", "Open links in new tab preference", "string", false),
		querySpecParameter("code", "Exported preferences code or URL", "string", false),
	}
}

func (b sourceSpecBuilder) addOwnerTokenOperations() {
	b.addOwnerTokenBaseOperations()
	b.addPrimaryTokenOperations()
	b.addLinkedTokenOperations()
	b.secureOwnerTokenOperations()
}

func (b sourceSpecBuilder) addOwnerTokenBaseOperations() {
	b.addOperation("/server/preferences/tokens", "get", "listOwnerTokens", "List owner tokens", "Return masked primary and linked-token metadata.", nil, nil)
	b.addOperation("/server/preferences/tokens", "post", "createLinkedToken", "Create linked token", "Create a linked owner token. The raw value is returned only in this response.", nil,
		objectSpecBody(linkedTokenSpecProperties(true), []string{"name"}, "application/json"))
}

func linkedTokenSpecProperties(includeDefault bool) map[string]interface{} {
	properties := map[string]interface{}{
		"name":       stringSpecProperty("Token name"),
		"expires":    map[string]interface{}{"type": "string", "enum": []string{"never", "7d", "30d", "90d", "1y"}},
		"expires_on": map[string]interface{}{"type": "string", "format": "date", "description": "UTC date, today or later"},
	}
	if includeDefault {
		properties["scope"] = map[string]interface{}{"type": "string", "enum": []string{"read", "read-write"}, "default": "read-write"}
		properties["expires"].(map[string]interface{})["default"] = "never"
	}
	return properties
}

func (b sourceSpecBuilder) addPrimaryTokenOperations() {
	b.addOperation("/server/preferences/tokens/primary", "post", "issuePrimaryOwnerToken", "Issue primary owner token", "Create a new anonymous owner and return its primary token once. No bearer token is required; a valid existing token receives 409.", nil, nil)
	operation := b.paths[b.apiBase+"/server/preferences/tokens/primary"].(map[string]interface{})["post"].(map[string]interface{})
	operation["responses"] = primaryTokenResponseSpec()
	b.addOperation("/server/preferences/tokens/primary/reveal", "post", "revealPrimaryToken", "Reveal primary token", "Decrypt and return the primary token for this explicit reveal action.", nil, nil)
	b.addOperation("/server/preferences/tokens/primary/rotate", "post", "rotatePrimaryToken", "Rotate primary token", "Replace the primary token in place; linked tokens remain active.", nil, nil)
}

func primaryTokenResponseSpec() map[string]interface{} {
	return map[string]interface{}{
		"201": map[string]interface{}{"description": "Primary owner token issued once", "content": map[string]interface{}{
			"application/json": map[string]interface{}{"schema": map[string]interface{}{
				"type": "object", "properties": map[string]interface{}{
					"ok":   map[string]string{"type": "boolean"},
					"data": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"owner_token": stringSpecProperty("Raw primary owner token; store securely")}},
				},
			}},
		}},
		"409": map[string]interface{}{"description": "A valid bearer token is already present"},
		"429": map[string]interface{}{"description": "The strict token-action rate limit was exceeded"},
	}
}

func (b sourceSpecBuilder) addLinkedTokenOperations() {
	b.addOperation("/server/preferences/tokens/{token_id}/reveal", "post", "revealLinkedToken", "Reveal linked token", "Decrypt and return the linked token for this explicit reveal action.", []map[string]interface{}{pathSpecParameter("token_id", "Linked token ID")}, nil)
	b.addOperation("/server/preferences/tokens/{token_id}/rotate", "post", "rotateLinkedToken", "Rotate linked token", "Replace a linked token in place.", []map[string]interface{}{pathSpecParameter("token_id", "Linked token ID")}, nil)
	b.addOperation("/server/preferences/tokens/{token_id}", "patch", "updateLinkedToken", "Update linked token", "Change a linked token name or expiry.", []map[string]interface{}{pathSpecParameter("token_id", "Linked token ID")},
		objectSpecBody(linkedTokenSpecProperties(false), nil, "application/json"))
	b.addOperation("/server/preferences/tokens/{token_id}", "delete", "revokeLinkedToken", "Revoke linked token", "Permanently revoke a linked token.", []map[string]interface{}{pathSpecParameter("token_id", "Linked token ID")}, nil)
}

func (b sourceSpecBuilder) secureOwnerTokenOperations() {
	for _, route := range ownerTokenRoutes() {
		pathItem := b.paths[b.apiBase+route.path].(map[string]interface{})
		operation := pathItem[route.method].(map[string]interface{})
		operation["security"] = []map[string]interface{}{{"BearerAuth": []string{}}}
	}
}

type sourceRouteMethod struct{ path, method string }

func ownerTokenRoutes() []sourceRouteMethod {
	return []sourceRouteMethod{
		{"/server/preferences/tokens", "get"}, {"/server/preferences/tokens", "post"},
		{"/server/preferences/tokens/primary/reveal", "post"}, {"/server/preferences/tokens/primary/rotate", "post"},
		{"/server/preferences/tokens/{token_id}/reveal", "post"}, {"/server/preferences/tokens/{token_id}/rotate", "post"},
		{"/server/preferences/tokens/{token_id}", "patch"}, {"/server/preferences/tokens/{token_id}", "delete"},
	}
}

func (b sourceSpecBuilder) addProxyOperations() {
	b.addOperation("/proxy/thumbnails", "get", "proxyThumbnail", "Fetch a remote thumbnail", "Fetch a validated public HTTP or HTTPS thumbnail URL through the server.", []map[string]interface{}{querySpecParameter("url", "Remote thumbnail URL", "string", true)}, nil)
	b.addOperation("/proxy/videos", "get", "proxyVideo", "Fetch a remote video", "Fetch a validated public HTTP or HTTPS video URL through the server.", []map[string]interface{}{querySpecParameter("url", "Remote video URL", "string", true)}, nil)
}

func (b sourceSpecBuilder) setResponseSchema(path, method string, schema map[string]interface{}) {
	operation := b.paths[b.apiBase+path].(map[string]interface{})[method].(map[string]interface{})
	responses := operation["responses"].(map[string]interface{})
	response := responses["200"].(map[string]interface{})
	content := response["content"].(map[string]interface{})
	media := content["application/json"].(map[string]interface{})
	media["schema"] = schema
}

func sourceServerURL(r *http.Request) string {
	if r != nil && r.Host == "generated.invalid" {
		return "https://generated.invalid"
	}
	return urlvar.BuildURL(r, "")
}

// synchronizeRouteDefinitions makes the route registry authoritative for the
// API path/method inventory while retaining detailed legacy schemas where the
// registered model is intentionally generic.
func synchronizeRouteDefinitions(paths map[string]interface{}, apiBase string) {
	wanted := routeDefinitionOperations(paths, apiBase)
	removeUnregisteredOperations(paths, wanted)
	installRouteOperations(paths, wanted)
}

type operationKey struct{ path, method string }

func routeDefinitionOperations(paths map[string]interface{}, apiBase string) map[operationKey]map[string]interface{} {
	wanted := make(map[operationKey]map[string]interface{})
	for _, definition := range apiroute.Definitions() {
		if definition.Internal {
			continue
		}
		path := strings.ReplaceAll(definition.Path, "/api/{api_version}", apiBase)
		method := strings.ToLower(definition.Method)
		operation := routeOperation(paths, path, method, definition)
		wanted[operationKey{path, method}] = operation
		for _, alias := range definition.Aliases {
			aliasPath := strings.ReplaceAll(alias.Path, "/api/{api_version}", apiBase)
			aliasMethod := strings.ToLower(alias.Method)
			aliasOperation := cloneOperation(operation)
			aliasOperation["operationId"] = aliasOperationID(definition.OperationID, aliasPath)
			if alias.Condition != "" {
				aliasOperation["x-mounted-when"] = alias.Condition
			}
			wanted[operationKey{aliasPath, aliasMethod}] = aliasOperation
		}
	}
	return wanted
}

func removeUnregisteredOperations(paths map[string]interface{}, wanted map[operationKey]map[string]interface{}) {
	for path, raw := range paths {
		if !isRegistryAPIPath(path) {
			continue
		}
		operations, ok := raw.(map[string]interface{})
		if !ok {
			delete(paths, path)
			continue
		}
		for method := range operations {
			if _, exists := wanted[operationKey{path, method}]; !exists {
				delete(operations, method)
			}
		}
		if len(operations) == 0 {
			delete(paths, path)
		}
	}
}

func installRouteOperations(paths map[string]interface{}, wanted map[operationKey]map[string]interface{}) {
	for key, operation := range wanted {
		pathItem, ok := paths[key.path].(map[string]interface{})
		if !ok {
			pathItem = make(map[string]interface{})
			paths[key.path] = pathItem
		}
		pathItem[key.method] = operation
	}
}

func routeOperation(paths map[string]interface{}, path, method string, definition apiroute.Definition) map[string]interface{} {
	var operation map[string]interface{}
	if item, ok := paths[path].(map[string]interface{}); ok {
		operation, _ = item[method].(map[string]interface{})
	}
	if operation == nil {
		operation = map[string]interface{}{
			"responses": map[string]interface{}{
				"200": map[string]interface{}{"description": "Successful response"},
			},
		}
	}
	operation = cloneOperation(operation)
	operation["operationId"] = definition.OperationID
	operation["summary"] = definition.Summary
	operation["x-listed"] = definition.Listed
	applyRouteAccess(operation, definition)
	applyPathParameters(operation, path)
	applyRouteCondition(operation, definition.Condition)
	if definition.Binary != "" {
		applyBinaryResponse(operation, definition)
	} else {
		applyRouteModels(operation, definition)
	}
	return operation
}

func applyPathParameters(operation map[string]interface{}, path string) {
	parameters, _ := operation["parameters"].([]interface{})
	for index := 0; index < len(path); index++ {
		if path[index] != '{' {
			continue
		}
		end := strings.IndexByte(path[index+1:], '}')
		if end < 0 {
			return
		}
		name := path[index+1 : index+1+end]
		index += end + 1
		found := false
		for _, raw := range parameters {
			parameter, ok := raw.(map[string]interface{})
			if ok && parameter["name"] == name && parameter["in"] == "path" {
				found = true
				break
			}
		}
		if !found {
			parameters = append(parameters, map[string]interface{}{
				"name": name, "in": "path", "required": true,
				"description": "Path parameter.", "schema": map[string]string{"type": "string"},
			})
		}
	}
	if len(parameters) > 0 {
		operation["parameters"] = parameters
	}
}

func applyRouteAccess(operation map[string]interface{}, definition apiroute.Definition) {
	if definition.Auth == "operator" {
		operation["x-admin-only"] = true
	} else {
		delete(operation, "x-admin-only")
	}
	scheme := ""
	switch definition.Auth {
	case "owner":
		scheme = "OwnerTokenAuth"
	case "operator":
		scheme = "OperatorTokenAuth"
	case "service":
		scheme = "ServiceTokenAuth"
	case "bearer":
		scheme = "BearerAuth"
	}
	if scheme != "" {
		operation["security"] = []map[string]interface{}{{scheme: []string{}}}
	} else {
		delete(operation, "security")
	}
}

func applyRouteCondition(operation map[string]interface{}, condition string) {
	if condition != "" {
		operation["x-mounted-when"] = condition
	} else {
		delete(operation, "x-mounted-when")
	}
}

func applyBinaryResponse(operation map[string]interface{}, definition apiroute.Definition) {
	operation["responses"] = map[string]interface{}{
		"200": map[string]interface{}{"description": definition.Summary, "content": map[string]interface{}{
			definition.Binary: map[string]interface{}{"schema": map[string]string{"type": "string", "format": "binary"}},
		}},
	}
}

func applyRouteModels(operation map[string]interface{}, definition apiroute.Definition) {
	applyRouteRequestModel(operation, definition)
	if definition.Response != nil {
		applyRouteResponseModel(operation, definition)
	}
}

func applyRouteRequestModel(operation map[string]interface{}, definition apiroute.Definition) {
	if definition.Request != nil && definition.Method != http.MethodGet && definition.Method != http.MethodHead {
		if _, exists := operation["requestBody"]; !exists {
			if schema, ok := requestBodySchema(definition); ok {
				operation["requestBody"] = map[string]interface{}{
					"required": true,
					"content":  map[string]interface{}{"application/json": map[string]interface{}{"schema": schema}},
				}
			}
		}
	}
}

func applyRouteResponseModel(operation map[string]interface{}, definition apiroute.Definition) {
	successStatus := definition.SuccessStatus
	if successStatus == 0 {
		successStatus = http.StatusOK
	}
	responses, ok := operation["responses"].(map[string]interface{})
	if !ok {
		responses = map[string]interface{}{}
		operation["responses"] = responses
	}
	statusKey := strconv.Itoa(successStatus)
	for code := range responses {
		if code != statusKey && len(code) == 3 && strings.HasPrefix(code, "2") {
			delete(responses, code)
		}
	}
	response, ok := responses[statusKey].(map[string]interface{})
	if !ok {
		response = map[string]interface{}{"description": "Successful response"}
		responses[statusKey] = response
	}
	if successStatus == http.StatusNoContent {
		delete(response, "content")
		return
	}
	content, ok := response["content"].(map[string]interface{})
	if !ok {
		content = map[string]interface{}{}
		response["content"] = content
	}
	media, ok := content["application/json"].(map[string]interface{})
	if !ok {
		media = map[string]interface{}{}
		content["application/json"] = media
	}
	if _, exists := media["schema"]; !exists || isGenericSchema(media["schema"]) {
		media["schema"] = openAPISchema(definition.Response)
	}
}

func requestBodySchema(definition apiroute.Definition) (map[string]interface{}, bool) {
	schema := openAPISchema(definition.Request)
	if reflect.TypeOf(definition.Request).Name() == "RawMessage" {
		return schema, true
	}
	properties, ok := schema["properties"].(map[string]interface{})
	if !ok || len(properties) == 0 {
		return schema, false
	}
	pathFields := make(map[string]struct{})
	for index := 0; index < len(definition.Path); index++ {
		if definition.Path[index] != '{' {
			continue
		}
		end := strings.IndexByte(definition.Path[index+1:], '}')
		if end < 0 {
			break
		}
		pathFields[definition.Path[index+1:index+1+end]] = struct{}{}
		index += end + 1
	}
	for field := range pathFields {
		delete(properties, field)
	}
	return schema, len(properties) > 0
}

func openAPISchema(model any) map[string]interface{} {
	return schemaForValue(reflect.ValueOf(model))
}

func schemaForValue(value reflect.Value) map[string]interface{} {
	if !value.IsValid() {
		return map[string]interface{}{"type": "object"}
	}
	if value.Type().Name() == "RawMessage" || (value.Type().PkgPath() == "time" && value.Type().Name() == "Time") {
		return schemaForType(value.Type())
	}
	for value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return map[string]interface{}{"type": "object", "nullable": true}
		}
		value = value.Elem()
	}
	return schemaForValueKind(value)
}

func schemaForValueKind(value reflect.Value) map[string]interface{} {
	switch value.Kind() {
	case reflect.Bool:
		return map[string]interface{}{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]interface{}{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]interface{}{"type": "number"}
	case reflect.String:
		if value.String() == "string" || value.String() == "integer" || value.String() == "number" || value.String() == "boolean" || value.String() == "array" || value.String() == "object" {
			return map[string]interface{}{"type": value.String()}
		}
		return map[string]interface{}{"type": "string"}
	case reflect.Slice, reflect.Array:
		return schemaForCollection(value)
	case reflect.Map:
		return schemaForMap(value)
	case reflect.Struct:
		return schemaForStruct(value)
	default:
		return map[string]interface{}{"type": "object"}
	}
}

func schemaForCollection(value reflect.Value) map[string]interface{} {
	items := map[string]interface{}{"type": "object"}
	if value.Len() > 0 {
		items = schemaForValue(value.Index(0))
	} else if value.Type().Elem().Kind() != reflect.Interface {
		items = schemaForType(value.Type().Elem())
	}
	return map[string]interface{}{"type": "array", "items": items}
}

func schemaForMap(value reflect.Value) map[string]interface{} {
	if value.Len() == 0 {
		return map[string]interface{}{"type": "object", "additionalProperties": schemaForType(value.Type().Elem())}
	}
	properties := make(map[string]interface{}, value.Len())
	iter := value.MapRange()
	for iter.Next() {
		properties[iter.Key().String()] = schemaForValue(iter.Value())
	}
	return map[string]interface{}{"type": "object", "properties": properties}
}

func schemaForStruct(value reflect.Value) map[string]interface{} {
	properties := make(map[string]interface{}, value.NumField())
	required := structSchemaProperties(value, properties)
	schema := map[string]interface{}{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func structSchemaProperties(value reflect.Value, properties map[string]interface{}) []string {
	var required []string
	for index := 0; index < value.NumField(); index++ {
		field := value.Type().Field(index)
		if field.PkgPath != "" {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if field.Anonymous && name == field.Name {
			required = append(required, mergeEmbeddedSchema(field.Type, properties)...)
			continue
		}
		fieldValue := value.Field(index)
		if field.Type.Kind() == reflect.Interface && !fieldValue.IsNil() {
			properties[name] = schemaForValue(fieldValue)
		} else {
			properties[name] = schemaForType(field.Type)
		}
		if !strings.Contains(field.Tag.Get("json"), "omitempty") {
			required = append(required, name)
		}
	}
	return required
}

func mergeEmbeddedSchema(typ reflect.Type, properties map[string]interface{}) []string {
	embedded := schemaForType(typ)
	if embeddedProperties, ok := embedded["properties"].(map[string]interface{}); ok {
		for property, schema := range embeddedProperties {
			properties[property] = schema
		}
	}
	if required, ok := embedded["required"].([]string); ok {
		return required
	}
	return nil
}

func schemaForType(typ reflect.Type) map[string]interface{} {
	nullable := false
	for typ.Kind() == reflect.Pointer {
		nullable = true
		typ = typ.Elem()
	}
	if typ.Name() == "RawMessage" {
		return withNullable(map[string]interface{}{"type": "object"}, nullable)
	}
	if typ.PkgPath() == "time" && typ.Name() == "Time" {
		return withNullable(map[string]interface{}{"type": "string", "format": "date-time"}, nullable)
	}
	switch typ.Kind() {
	case reflect.Bool:
		return withNullable(map[string]interface{}{"type": "boolean"}, nullable)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return withNullable(map[string]interface{}{"type": "integer"}, nullable)
	case reflect.Float32, reflect.Float64:
		return withNullable(map[string]interface{}{"type": "number"}, nullable)
	case reflect.String:
		return withNullable(map[string]interface{}{"type": "string"}, nullable)
	case reflect.Slice, reflect.Array:
		return withNullable(map[string]interface{}{"type": "array", "items": schemaForType(typ.Elem())}, nullable)
	case reflect.Map:
		return withNullable(map[string]interface{}{"type": "object", "additionalProperties": schemaForType(typ.Elem())}, nullable)
	case reflect.Struct:
		return withNullable(schemaForValue(reflect.New(typ).Elem()), nullable)
	default:
		return withNullable(map[string]interface{}{"type": "object"}, nullable)
	}
}

func withNullable(schema map[string]interface{}, nullable bool) map[string]interface{} {
	if nullable {
		schema["nullable"] = true
	}
	return schema
}

func isGenericSchema(value any) bool {
	schema, ok := value.(map[string]interface{})
	return !ok || (schema["type"] == "object" && schema["properties"] == nil)
}

func cloneOperation(operation map[string]interface{}) map[string]interface{} {
	data, err := json.Marshal(operation)
	if err != nil {
		return map[string]interface{}{}
	}
	var clone map[string]interface{}
	if err := json.Unmarshal(data, &clone); err != nil {
		return map[string]interface{}{}
	}
	return clone
}

func aliasOperationID(operationID, path string) string {
	var suffix strings.Builder
	upper := true
	for _, character := range path {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' {
			if upper && character >= 'a' && character <= 'z' {
				character -= 'a' - 'A'
			}
			suffix.WriteRune(character)
			upper = false
		} else {
			upper = true
		}
	}
	return operationID + "Alias" + suffix.String()
}

func isRegistryAPIPath(path string) bool {
	return strings.HasPrefix(path, "/api/") || path == "/mcp" || path == "/metrics" ||
		strings.HasPrefix(path, "/metrics/") || path == "/server/metrics" || strings.HasPrefix(path, "/server/metrics/")
}

// GenerateSpec adapts the embedded generated superset to the current request.
func GenerateSpec(appConfig *config.AppConfig, r *http.Request) string {
	return generateEmbeddedSpec(appConfig, r, false)
}

// GenerateMCPToolSpec returns operation metadata for MCP's internal tool
// catalog, including operations whose visibility depends on caller identity.
func GenerateMCPToolSpec(appConfig *config.AppConfig, r *http.Request) string {
	return generateEmbeddedSpec(appConfig, r, true)
}

func generateEmbeddedSpec(appConfig *config.AppConfig, r *http.Request, includeUnlisted bool) string {
	base, err := generatedOpenAPIFS.ReadFile("openapi.json")
	if err != nil {
		return "{}"
	}
	var document map[string]interface{}
	if json.Unmarshal(base, &document) != nil {
		return "{}"
	}
	paths, ok := document["paths"].(map[string]interface{})
	if !ok {
		return "{}"
	}
	apiBase := "/api/v1"
	if appConfig != nil {
		apiBase = appConfig.APIBasePath()
	}
	rewriteEmbeddedPaths(paths, apiBase, appConfig, includeUnlisted)
	setOpenAPIServerURL(document, urlvar.BuildURL(r, ""))
	output, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(output)
}

func rewriteEmbeddedPaths(paths map[string]interface{}, apiBase string, appConfig *config.AppConfig, includeUnlisted bool) {
	for path, rawOperations := range paths {
		operations, ok := rawOperations.(map[string]interface{})
		if !ok {
			continue
		}
		if path == "/api/v1" {
			delete(paths, path)
			path = apiBase
			paths[path] = operations
		} else if strings.HasPrefix(path, "/api/v1/") {
			delete(paths, path)
			path = apiBase + strings.TrimPrefix(path, "/api/v1")
			paths[path] = operations
		}
		for method, rawOperation := range operations {
			operation, ok := rawOperation.(map[string]interface{})
			if !ok {
				continue
			}
			condition, _ := operation["x-mounted-when"].(string)
			if condition != "" && !routeConditionEnabled(condition, appConfig) {
				delete(operations, method)
				continue
			}
			delete(operation, "x-mounted-when")
			delete(operation, "x-listed")
			if !includeUnlisted {
				delete(operation, "x-admin-only")
			}
		}
		if len(operations) == 0 {
			delete(paths, path)
		}
	}
	applyBinaryDownloadDescription(paths, apiBase, appConfig)
}

func applyBinaryDownloadDescription(paths map[string]interface{}, apiBase string, appConfig *config.AppConfig) {
	if operations, ok := paths[apiBase+"/cli/binaries/{filename}"].(map[string]interface{}); ok {
		if operation, ok := operations["get"].(map[string]interface{}); ok {
			operation["description"] = "Streams a locally provisioned CLI binary after verifying its SHA-256 checksum."
			if appConfig != nil && appConfig.CLI.BinaryDownload.RequireAuth {
				operation["security"] = []map[string]interface{}{{"BearerAuth": []string{}}}
			}
		}
	}
}

func setOpenAPIServerURL(document map[string]interface{}, serverURL string) {
	if strings.TrimSpace(serverURL) == "" {
		delete(document, "servers")
		return
	}
	document["servers"] = []map[string]string{{
		"url":         serverURL,
		"description": "Current server",
	}}
}

func routeConditionEnabled(condition string, appConfig *config.AppConfig) bool {
	switch condition {
	case "debug":
		return mode.IsDebugEnabled() || (appConfig != nil && appConfig.IsDebugMode())
	case "server.metrics.enabled":
		return appConfig != nil && appConfig.Server.Metrics.Enabled
	case "server.metrics.root.enabled":
		return appConfig != nil && appConfig.Server.Metrics.Enabled && appConfig.Server.Metrics.Root.Enabled
	default:
		return false
	}
}

// SpecHandler returns the OpenAPI 3.0 specification in JSON format
func SpecHandler(appConfig *config.AppConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Generated per request (not cached at handler-creation time) so
		// servers[0].url reflects the resolved Host/proto per AI.md PART 12.
		spec := GenerateSpec(appConfig, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(spec))
	}
}
