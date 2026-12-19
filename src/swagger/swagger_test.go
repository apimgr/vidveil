// SPDX-License-Identifier: MIT
package swagger

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/apiroute"
	sharedtheme "github.com/apimgr/vidveil/src/common/theme"
	"github.com/apimgr/vidveil/src/config"
)

// TestDetectTheme covers all theme resolution paths: default, cookie, query param,
// invalid values, and cookie-over-query precedence.
func TestDetectTheme(t *testing.T) {
	tests := []struct {
		name       string
		cookie     string
		queryParam string
		wantTheme  string
	}{
		{
			name:      "no cookie no query returns auto",
			wantTheme: "auto",
		},
		{
			name:      "cookie light returns light",
			cookie:    "light",
			wantTheme: "light",
		},
		{
			name:      "cookie dark returns dark",
			cookie:    "dark",
			wantTheme: "dark",
		},
		{
			name:      "cookie invalid returns auto",
			cookie:    "invalid",
			wantTheme: "auto",
		},
		{
			name:       "query param light returns light",
			queryParam: "light",
			wantTheme:  "light",
		},
		{
			name:       "query param dark returns dark",
			queryParam: "dark",
			wantTheme:  "dark",
		},
		{
			name:       "query param invalid returns auto",
			queryParam: "invalid",
			wantTheme:  "auto",
		},
		{
			name:       "cookie takes precedence over query param",
			cookie:     "dark",
			queryParam: "light",
			wantTheme:  "dark",
		},
		{
			name:       "invalid cookie falls through to valid query param",
			cookie:     "bogus",
			queryParam: "light",
			wantTheme:  "light",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := "/"
			if tt.queryParam != "" {
				target = "/?theme=" + tt.queryParam
			}
			r := httptest.NewRequest(http.MethodGet, target, nil)
			if tt.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "theme", Value: tt.cookie})
			}

			got := DetectTheme(r)
			if got != tt.wantTheme {
				t.Errorf("DetectTheme() = %q, want %q", got, tt.wantTheme)
			}
		})
	}
}

// TestDetectThemeNilCookieField ensures DetectTheme never panics on an empty URL.
func TestDetectThemeEmptyURL(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	got := DetectTheme(r)
	if got != "auto" {
		t.Errorf("DetectTheme with no cookies or params = %q, want %q", got, "auto")
	}
}

func TestThemeClassAndPaletteUseSharedThemeTokens(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := ThemeClass(request); got != "theme-auto" {
		t.Fatalf("ThemeClass without preference = %q, want theme-auto", got)
	}
	if got := Palette(DetectTheme(request)); got != sharedtheme.ThemePaletteDark {
		t.Errorf("auto theme palette = %+v, want the shared dark default", got)
	}

	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	if got := ThemeClass(request); got != "theme-light" {
		t.Errorf("ThemeClass with light cookie = %q, want theme-light", got)
	}
	if got := Palette(DetectTheme(request)); got != sharedtheme.ThemePaletteLight {
		t.Errorf("light theme palette = %+v, want the shared light palette", got)
	}
}

func TestStylesheetUsesBothSharedPalettes(t *testing.T) {
	css := Stylesheet()
	for _, want := range []string{
		".swagger-ui.theme-dark", ".swagger-ui.theme-light",
		sharedtheme.ThemePaletteDark.Background,
		sharedtheme.ThemePaletteDark.Info,
		sharedtheme.ThemePaletteDark.Success,
		sharedtheme.ThemePaletteDark.Warning,
		sharedtheme.ThemePaletteDark.Error,
		sharedtheme.ThemePaletteLight.Background,
		sharedtheme.ThemePaletteLight.Primary,
		"color-mix(in srgb",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("Stylesheet() missing %q", want)
		}
	}
}

// TestGenerateSpecNilConfig covers the nil-config path: must return non-empty
// valid JSON containing the "openapi" key.
func TestGenerateSpecNilConfig(t *testing.T) {
	spec := GenerateSpec(nil, httptest.NewRequest("GET", "/", nil))

	if spec == "" {
		t.Fatal("GenerateSpec(nil) returned empty string")
	}

	if !json.Valid([]byte(spec)) {
		t.Fatalf("GenerateSpec(nil) returned invalid JSON:\n%s", spec)
	}

	if !strings.Contains(spec, "openapi") {
		t.Errorf("GenerateSpec(nil) missing \"openapi\" key")
	}
}

func TestGenerateSourceSpecUsesDeterministicServerURL(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal([]byte(GenerateSourceSpec()), &document); err != nil {
		t.Fatal(err)
	}
	servers, ok := document["servers"].([]any)
	if !ok || len(servers) != 1 || servers[0].(map[string]any)["url"] != "https://generated.invalid" {
		t.Fatalf("source spec servers = %#v, want stable generated.invalid URL", document["servers"])
	}
}

func TestGenerateSourceSpecMatchesRouteStatusesAndSearchParameters(t *testing.T) {
	var document struct {
		Paths map[string]map[string]map[string]interface{} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(GenerateSourceSpec()), &document); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		path   string
		method string
		status string
	}{
		{path: "/api/v1/server/reports/{name}", method: "post", status: "204"},
		{path: "/api/v1/favorites", method: "post", status: "201"},
		{path: "/api/v1/server/preferences/tokens", method: "post", status: "201"},
		{path: "/api/v1/server/preferences/tokens/primary", method: "post", status: "201"},
	}
	for _, test := range tests {
		responses := document.Paths[test.path][test.method]["responses"].(map[string]interface{})
		if _, exists := responses[test.status]; !exists {
			t.Errorf("OpenAPI %s %s is missing success response %s", test.method, test.path, test.status)
		}
		if _, exists := responses["200"]; exists {
			t.Errorf("OpenAPI %s %s advertises incorrect success response 200", test.method, test.path)
		}
	}
	reportResponses := document.Paths["/api/v1/server/reports/{name}"]["post"]["responses"].(map[string]interface{})
	if response := reportResponses["204"].(map[string]interface{}); response["content"] != nil {
		t.Errorf("OpenAPI 204 response unexpectedly has content: %#v", response["content"])
	}
	parameters := document.Paths["/api/v1/search"]["get"]["parameters"].([]interface{})
	got := make(map[string]bool, len(parameters))
	for _, raw := range parameters {
		got[raw.(map[string]interface{})["name"].(string)] = true
	}
	for _, name := range []string{"q", "page", "engines", "show_ai", "preview_first", "sort", "quality", "min_quality", "duration", "min_duration", "session", "nocache", "display", "display_offset"} {
		if !got[name] {
			t.Errorf("OpenAPI search parameter %q is missing", name)
		}
	}
}

func TestGenerateSourceSpecCoversEveryPublicRouteContract(t *testing.T) {
	var document struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(GenerateSourceSpec()), &document); err != nil {
		t.Fatal(err)
	}

	for _, definition := range apiroute.Definitions() {
		if definition.Internal {
			continue
		}
		path := strings.ReplaceAll(definition.Path, "{api_version}", "v1")
		operation, ok := document.Paths[path][strings.ToLower(definition.Method)]
		if !ok {
			t.Errorf("OpenAPI is missing %s %s", definition.Method, path)
			continue
		}
		if got := operation["operationId"]; got != definition.OperationID {
			t.Errorf("OpenAPI %s %s operationId = %v, want %q", definition.Method, path, got, definition.OperationID)
		}

		responses, ok := operation["responses"].(map[string]any)
		if !ok {
			t.Errorf("OpenAPI %s %s has no response map", definition.Method, path)
		} else {
			status := definition.SuccessStatus
			if status == 0 {
				status = http.StatusOK
			}
			wantStatus := strconv.Itoa(status)
			if _, ok := responses[wantStatus]; !ok {
				t.Errorf("OpenAPI %s %s is missing success status %s", definition.Method, path, wantStatus)
			}
			for code := range responses {
				if len(code) == 3 && strings.HasPrefix(code, "2") && code != wantStatus {
					t.Errorf("OpenAPI %s %s advertises unexpected success status %s", definition.Method, path, code)
				}
			}
		}

		wantScheme := map[string]string{
			"bearer":   "BearerAuth",
			"owner":    "OwnerTokenAuth",
			"operator": "OperatorTokenAuth",
			"service":  "ServiceTokenAuth",
		}[definition.Auth]
		security, hasSecurity := operation["security"].([]any)
		if wantScheme == "" {
			if hasSecurity {
				t.Errorf("public route %s %s unexpectedly declares auth", definition.Method, path)
			}
		} else if !openAPISecurityIncludes(security, wantScheme) {
			t.Errorf("OpenAPI %s %s is missing auth scheme %s", definition.Method, path, wantScheme)
		}

		for _, parameter := range openAPIPathParameters(path) {
			if !openAPIHasRequiredPathParameter(operation, parameter) {
				t.Errorf("OpenAPI %s %s is missing required path parameter %q", definition.Method, path, parameter)
			}
		}
		if definition.Method == http.MethodGet {
			pathParameters := make(map[string]struct{})
			for _, name := range openAPIPathParameters(path) {
				pathParameters[name] = struct{}{}
			}
			wantParameters := make(map[string]struct{}, len(pathParameters))
			for name := range pathParameters {
				wantParameters["path:"+name] = struct{}{}
			}
			for _, field := range append(openAPIRequestFields(definition.Request), openAPIRequestFields(definition.Query)...) {
				if _, isPath := pathParameters[field.name]; isPath {
					continue
				}
				wantParameters["query:"+field.name] = struct{}{}
				if !openAPIHasQueryParameter(operation, field.name, field.required, field.checkRequired) {
					t.Errorf("OpenAPI %s %s is missing query parameter %q or documents its required flag incorrectly", definition.Method, path, field.name)
				}
			}
			assertOpenAPIParametersMatch(t, definition, operation, wantParameters)
		} else if definition.Method != http.MethodHead {
			pathParameters := make(map[string]struct{})
			for _, name := range openAPIPathParameters(path) {
				pathParameters[name] = struct{}{}
			}
			wantParameters := make(map[string]struct{}, len(pathParameters))
			for name := range pathParameters {
				wantParameters["path:"+name] = struct{}{}
			}
			for _, field := range openAPIRequestFields(definition.Query) {
				wantParameters["query:"+field.name] = struct{}{}
			}
			fields := make([]string, 0)
			for _, field := range openAPIRequestFields(definition.Request) {
				if _, isPath := pathParameters[field.name]; !isPath {
					fields = append(fields, field.name)
				}
			}
			if len(fields) > 0 || isOpenAPIOpaqueRequest(definition.Request) {
				if _, exists := operation["requestBody"]; !exists {
					t.Errorf("OpenAPI %s %s is missing a request body", definition.Method, path)
				}
				for _, field := range fields {
					if !openAPIRequestBodyHasField(operation, field) {
						t.Errorf("OpenAPI %s %s request body is missing field %q", definition.Method, path, field)
					}
				}
				if !isOpenAPIOpaqueRequest(definition.Request) {
					assertOpenAPIRequestBodyFieldsMatch(t, definition, operation, fields)
				}
			}
			assertOpenAPIParametersMatch(t, definition, operation, wantParameters)
		}
	}
}

func assertOpenAPIParametersMatch(t *testing.T, definition apiroute.Definition, operation map[string]any, want map[string]struct{}) {
	t.Helper()
	parameters, _ := operation["parameters"].([]any)
	seen := make(map[string]struct{}, len(parameters))
	for _, raw := range parameters {
		parameter, ok := raw.(map[string]any)
		if !ok {
			t.Errorf("OpenAPI %s %s has a malformed parameter", definition.Method, definition.Path)
			continue
		}
		name, _ := parameter["name"].(string)
		location, _ := parameter["in"].(string)
		key := location + ":" + name
		if _, duplicate := seen[key]; duplicate {
			t.Errorf("OpenAPI %s %s duplicates parameter %s", definition.Method, definition.Path, key)
		}
		seen[key] = struct{}{}
		if _, expected := want[key]; !expected {
			t.Errorf("OpenAPI %s %s documents unexpected parameter %s", definition.Method, definition.Path, key)
		}
	}
	for key := range want {
		if _, exists := seen[key]; !exists {
			t.Errorf("OpenAPI %s %s is missing parameter %s", definition.Method, definition.Path, key)
		}
	}
}

func assertOpenAPIRequestBodyFieldsMatch(t *testing.T, definition apiroute.Definition, operation map[string]any, want []string) {
	t.Helper()
	wantFields := make(map[string]struct{}, len(want))
	for _, name := range want {
		wantFields[name] = struct{}{}
	}
	requestBody, _ := operation["requestBody"].(map[string]any)
	content, _ := requestBody["content"].(map[string]any)
	for mediaType, raw := range content {
		media, _ := raw.(map[string]any)
		schema, _ := media["schema"].(map[string]any)
		for name := range openAPISchemaPropertyNames(schema) {
			if _, expected := wantFields[name]; !expected {
				t.Errorf("OpenAPI %s %s request body %s documents unexpected field %q", definition.Method, definition.Path, mediaType, name)
			}
		}
	}
}

type openAPIRequestField struct {
	name          string
	required      bool
	checkRequired bool
}

func openAPIRequestFields(request any) []openAPIRequestField {
	value := reflect.ValueOf(request)
	if !value.IsValid() {
		return nil
	}
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return nil
		}
		value = value.Elem()
	}
	if value.Kind() == reflect.Map {
		fields := make([]openAPIRequestField, 0, value.Len())
		iter := value.MapRange()
		for iter.Next() {
			if name := iter.Key().String(); name != "" {
				fields = append(fields, openAPIRequestField{name: name})
			}
		}
		return fields
	}
	if value.Kind() != reflect.Struct {
		return nil
	}
	typ := value.Type()
	fields := make([]openAPIRequestField, 0, typ.NumField())
	for index := 0; index < typ.NumField(); index++ {
		field := typ.Field(index)
		if field.PkgPath != "" {
			continue
		}
		tag := field.Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		fields = append(fields, openAPIRequestField{
			name: name, required: !strings.Contains(tag, "omitempty"), checkRequired: true,
		})
	}
	return fields
}

func openAPIHasQueryParameter(operation map[string]any, name string, required, checkRequired bool) bool {
	parameters, ok := operation["parameters"].([]any)
	if !ok {
		return false
	}
	for _, raw := range parameters {
		parameter, ok := raw.(map[string]any)
		if !ok || parameter["name"] != name || parameter["in"] != "query" {
			continue
		}
		return !checkRequired || parameter["required"] == required
	}
	return false
}

func isOpenAPIOpaqueRequest(request any) bool {
	typ := reflect.TypeOf(request)
	return typ != nil && typ.PkgPath() == "encoding/json" && typ.Name() == "RawMessage"
}

func openAPIRequestBodyHasField(operation map[string]any, name string) bool {
	requestBody, ok := operation["requestBody"].(map[string]any)
	if !ok {
		return false
	}
	content, ok := requestBody["content"].(map[string]any)
	if !ok {
		return false
	}
	for _, rawMedia := range content {
		media, ok := rawMedia.(map[string]any)
		if !ok {
			continue
		}
		schema, ok := media["schema"].(map[string]any)
		if !ok {
			continue
		}
		properties, ok := schema["properties"].(map[string]any)
		if ok {
			if _, exists := properties[name]; exists {
				return true
			}
		}
		if variants, ok := schema["oneOf"].([]any); ok {
			for _, variant := range variants {
				variantSchema, ok := variant.(map[string]any)
				if !ok {
					continue
				}
				variantProperties, _ := variantSchema["properties"].(map[string]any)
				if _, exists := variantProperties[name]; exists {
					return true
				}
			}
		}
	}
	return false
}

func openAPISchemaPropertyNames(schema map[string]any) map[string]struct{} {
	names := make(map[string]struct{})
	for name := range schemaProperties(schema) {
		names[name] = struct{}{}
	}
	variants, _ := schema["oneOf"].([]any)
	for _, variant := range variants {
		variantSchema, ok := variant.(map[string]any)
		if !ok {
			continue
		}
		for name := range schemaProperties(variantSchema) {
			names[name] = struct{}{}
		}
	}
	return names
}

func schemaProperties(schema map[string]any) map[string]any {
	properties, _ := schema["properties"].(map[string]any)
	return properties
}

func openAPISecurityIncludes(security []any, scheme string) bool {
	for _, raw := range security {
		requirements, ok := raw.(map[string]any)
		if ok {
			if _, exists := requirements[scheme]; exists {
				return true
			}
		}
	}
	return false
}

func openAPIPathParameters(path string) []string {
	var parameters []string
	for index := 0; index < len(path); index++ {
		if path[index] != '{' {
			continue
		}
		end := strings.IndexByte(path[index+1:], '}')
		if end < 0 {
			return parameters
		}
		parameters = append(parameters, path[index+1:index+1+end])
		index += end + 1
	}
	return parameters
}

func openAPIHasRequiredPathParameter(operation map[string]any, name string) bool {
	parameters, ok := operation["parameters"].([]any)
	if !ok {
		return false
	}
	for _, raw := range parameters {
		parameter, ok := raw.(map[string]any)
		if !ok || parameter["name"] != name || parameter["in"] != "path" || parameter["required"] != true {
			continue
		}
		return true
	}
	return false
}

func TestOpenAPIServerIsOmittedWithoutResolvedOrigin(t *testing.T) {
	document := map[string]interface{}{"servers": []map[string]string{{"url": "https://old.example"}}}
	setOpenAPIServerURL(document, "")
	if _, exists := document["servers"]; exists {
		t.Fatalf("OpenAPI servers = %#v, want servers omitted", document["servers"])
	}
}

// TestGenerateSpecWithConfig covers the default-config path: must return valid JSON
// containing VidVeil branding, the "paths" key, and the two required API paths.
func TestGenerateSpecWithConfig(t *testing.T) {
	cfg := config.DefaultAppConfig()
	spec := GenerateSpec(cfg, httptest.NewRequest("GET", "/", nil))

	if spec == "" {
		t.Fatal("GenerateSpec(DefaultAppConfig()) returned empty string")
	}

	if !json.Valid([]byte(spec)) {
		t.Fatalf("GenerateSpec(DefaultAppConfig()) returned invalid JSON:\n%s", spec)
	}

	for _, want := range []string{"openapi", "VidVeil", "paths"} {
		if !strings.Contains(spec, want) {
			t.Errorf("GenerateSpec(DefaultAppConfig()) missing %q", want)
		}
	}
}

// TestGenerateSpecContainsRequiredPaths verifies the spec documents both the
// /api/v1/search and /api/v1/engines routes regardless of config.
func TestGenerateSpecContainsRequiredPaths(t *testing.T) {
	paths := []string{
		"/api/v1/search",
		"/api/v1/engines",
		"/api/v1/server/preferences/tokens",
		"/api/v1/server/preferences/tokens/primary",
		"/api/v1/server/preferences/tokens/primary/reveal",
		"/api/v1/server/preferences/tokens/{token_id}",
		"/api/v1/server/help/mcp",
	}

	for _, cfg := range []*config.AppConfig{nil, config.DefaultAppConfig()} {
		label := "nil config"
		if cfg != nil {
			label = "default config"
		}

		spec := GenerateSpec(cfg, httptest.NewRequest("GET", "/", nil))
		for _, p := range paths {
			if !strings.Contains(spec, p) {
				t.Errorf("GenerateSpec(%s) missing path %q", label, p)
			}
		}
	}
}

func TestGenerateSpecDocumentsImplementedAPIOperations(t *testing.T) {
	var document struct {
		Paths map[string]map[string]map[string]interface{} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(GenerateSpec(config.DefaultAppConfig(), httptest.NewRequest(http.MethodGet, "/", nil))), &document); err != nil {
		t.Fatalf("unmarshal OpenAPI document: %v", err)
	}
	operations := map[string]string{
		"get /api/v1/server/help/mcp":                "getServerHelpMCP",
		"get /api/v1/server/graphql":                 "executeGraphQLQuery",
		"post /api/v1/server/graphql":                "executeGraphQL",
		"get /api/v1/server/dpo":                     "getServerDPO",
		"get /api/v1/bangs":                          "listBangs",
		"get /api/v1/bangs/autocomplete":             "autocompleteBangs",
		"get /api/v1/engines/{name}":                 "getEngineDetails",
		"get /api/v1/stats":                          "getServerStats",
		"get /api/v1/version":                        "getServerVersion",
		"post /api/v1/server/contact":                "submitServerContact",
		"post /api/v1/server/reports/{name}":         "submitBrowserReport",
		"get /api/v1/server/preferences/sync":        "exportPreferences",
		"get /api/v1/server/preferences/sync/import": "importPreferences",
		"get /api/v1/proxy/thumbnails":               "proxyThumbnail",
		"get /api/v1/proxy/videos":                   "proxyVideo",
	}
	for endpoint, operationID := range operations {
		parts := strings.SplitN(endpoint, " ", 2)
		method, path := parts[0], parts[1]
		operation, ok := document.Paths[path][method]
		if !ok {
			t.Errorf("OpenAPI missing %s %s", method, path)
			continue
		}
		if got := operation["operationId"]; got != operationID {
			t.Errorf("OpenAPI %s %s operationId = %v, want %s", method, path, got, operationID)
		}
	}
}

func TestGenerateSpecDocumentsGraphQLGETParameters(t *testing.T) {
	var document struct {
		Paths map[string]map[string]map[string]interface{} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(GenerateSpec(config.DefaultAppConfig(), httptest.NewRequest(http.MethodGet, "/", nil))), &document); err != nil {
		t.Fatalf("unmarshal OpenAPI document: %v", err)
	}
	operation := document.Paths["/api/v1/server/graphql"]["get"]
	parameters, ok := operation["parameters"].([]interface{})
	if !ok || len(parameters) != 3 {
		t.Fatalf("GraphQL GET parameters = %#v, want query, variables, operationName", operation["parameters"])
	}
	got := make(map[string]bool, len(parameters))
	for _, raw := range parameters {
		parameter := raw.(map[string]interface{})
		got[parameter["name"].(string)] = true
	}
	for _, name := range []string{"query", "variables", "operationName"} {
		if !got[name] {
			t.Errorf("GraphQL GET parameter %q is missing", name)
		}
	}
}

func TestGenerateSpecDocumentsContactCaptchaProofContract(t *testing.T) {
	var document struct {
		Paths map[string]map[string]map[string]interface{} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(GenerateSpec(config.DefaultAppConfig(), httptest.NewRequest(http.MethodGet, "/", nil))), &document); err != nil {
		t.Fatalf("unmarshal OpenAPI document: %v", err)
	}
	operation := document.Paths["/api/v1/server/contact"]["post"]
	requestBody := operation["requestBody"].(map[string]interface{})
	content := requestBody["content"].(map[string]interface{})
	media := content["application/x-www-form-urlencoded"].(map[string]interface{})
	schema := media["schema"].(map[string]interface{})
	variants, ok := schema["oneOf"].([]interface{})
	if !ok || len(variants) != 4 {
		t.Fatalf("contact request schema variants = %#v, want abuse, DMCA, privacy, and security", schema["oneOf"])
	}
	for index, variant := range variants {
		variantSchema := variant.(map[string]interface{})
		properties := variantSchema["properties"].(map[string]interface{})
		for _, name := range []string{"captcha_response", "captcha_id", "captcha_answer"} {
			if _, ok := properties[name]; !ok {
				t.Errorf("contact variant %d is missing CAPTCHA proof field %q", index, name)
			}
		}
		for _, name := range []string{"g-recaptcha-response", "h-captcha-response", "website"} {
			if _, ok := properties[name]; ok {
				t.Errorf("API contact variant %d must omit browser-only field %q", index, name)
			}
		}
	}
	securityProperties := variants[3].(map[string]interface{})["properties"].(map[string]interface{})
	for _, name := range []string{"type", "subject", "message"} {
		if _, ok := securityProperties[name]; ok {
			t.Errorf("security request schema must omit generic field %q", name)
		}
	}
	for _, name := range []string{"summary", "component", "form_token"} {
		if _, ok := securityProperties[name]; !ok {
			t.Errorf("security request schema is missing field %q", name)
		}
	}
	if schema["description"] == nil || !strings.Contains(schema["description"].(string), "exactly one CAPTCHA proof") {
		t.Errorf("contact request schema does not explain the one-proof contract: %#v", schema["description"])
	}
	if !strings.Contains(schema["description"].(string), "summary as the review subject") {
		t.Errorf("contact request schema does not explain security summary mapping: %#v", schema["description"])
	}
}

// TestGenerateSpecOmitsAdminAPIRoutes ensures the spec does not publish
// nonexistent admin route or credential contracts.
func TestGenerateSpecOmitsAdminAPIRoutes(t *testing.T) {
	spec := GenerateSpec(config.DefaultAppConfig(), httptest.NewRequest("GET", "/", nil))
	for _, forbidden := range []string{"/server/admin", "X-Admin-Token", "AdminToken"} {
		if strings.Contains(spec, forbidden) {
			t.Errorf("GenerateSpec() unexpectedly contains %q", forbidden)
		}
	}
}

// TestGenerateSpecIsIdempotent verifies that calling GenerateSpec twice with the
// same config produces identical output — important for caching correctness.
func TestGenerateSpecIsIdempotent(t *testing.T) {
	cfg := config.DefaultAppConfig()
	req := httptest.NewRequest("GET", "/", nil)
	first := GenerateSpec(cfg, req)
	second := GenerateSpec(cfg, req)
	if first != second {
		t.Error("GenerateSpec is not idempotent: two calls with the same config produced different output")
	}
}

// TestSpecHandlerReturns200 verifies that SpecHandler returns HTTP 200 with an
// application/json Content-Type.
func TestSpecHandlerReturns200(t *testing.T) {
	cfg := config.DefaultAppConfig()
	h := SpecHandler(cfg)

	r := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	rr := httptest.NewRecorder()
	h(rr, r)

	if rr.Code != http.StatusOK {
		t.Errorf("SpecHandler() status = %d, want %d", rr.Code, http.StatusOK)
	}

	ct := rr.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("SpecHandler() Content-Type = %q, want %q", ct, "application/json")
	}
}

// TestSpecHandlerBodyIsValidJSON verifies that the SpecHandler body is valid JSON.
func TestSpecHandlerBodyIsValidJSON(t *testing.T) {
	cfg := config.DefaultAppConfig()
	h := SpecHandler(cfg)

	r := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	rr := httptest.NewRecorder()
	h(rr, r)

	body := rr.Body.Bytes()
	if !json.Valid(body) {
		t.Errorf("SpecHandler() body is not valid JSON:\n%s", body)
	}
}

// TestSpecHandlerBodyContainsOpenAPI verifies that the JSON body includes the
// "openapi" field so a misconfigured spec generation is caught immediately.
func TestSpecHandlerBodyContainsOpenAPI(t *testing.T) {
	cfg := config.DefaultAppConfig()
	h := SpecHandler(cfg)

	r := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	rr := httptest.NewRecorder()
	h(rr, r)

	body := rr.Body.String()
	if !strings.Contains(body, "openapi") {
		t.Error("SpecHandler() body missing \"openapi\" field")
	}
}

// TestSpecHandlerIsIdempotent verifies that repeated requests to SpecHandler
// return identical bodies (the spec is generated once at construction time).
func TestSpecHandlerIsIdempotent(t *testing.T) {
	cfg := config.DefaultAppConfig()
	h := SpecHandler(cfg)

	makeBody := func() string {
		r := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
		rr := httptest.NewRecorder()
		h(rr, r)
		return rr.Body.String()
	}

	first := makeBody()
	second := makeBody()

	if first != second {
		t.Error("SpecHandler() returned different bodies on consecutive calls")
	}
}

// TestSpecHandlerNilConfig verifies that SpecHandler(nil) does not panic and
// returns a non-empty JSON response.
func TestSpecHandlerNilConfig(t *testing.T) {
	h := SpecHandler(nil)

	r := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	rr := httptest.NewRecorder()

	defer func() {
		if rec := recover(); rec != nil {
			t.Errorf("SpecHandler(nil) panicked: %v", rec)
		}
	}()

	h(rr, r)

	if rr.Code != http.StatusOK {
		t.Errorf("SpecHandler(nil) status = %d, want %d", rr.Code, http.StatusOK)
	}

	if !json.Valid(rr.Body.Bytes()) {
		t.Errorf("SpecHandler(nil) body is not valid JSON:\n%s", rr.Body.String())
	}
}
