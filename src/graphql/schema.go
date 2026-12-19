// SPDX-License-Identifier: MIT
// GraphQL schema contract for VidVeil read operations (AI.md PART 14).
package graphql

import (
	_ "embed"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/graph-gophers/graphql-go"
)

// schemaAnnotations are the source declarations for the generated GraphQL
// schema. Descriptions use i18n keys and are resolved when building the schema.
var schemaAnnotations = []schemaTypeAnnotation{
	{name: "Query", descriptionKey: "graphql.type_descriptions.query", fields: []schemaFieldAnnotation{
		{name: "searchVideos", args: "q: String!, page: Int, engines: String, showAi: String, previewFirst: String, sort: String, quality: String, minQuality: Int, duration: String, minDuration: Int, session: String, nocache: String, display: String, displayOffset: Int", typeName: "SearchResult!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "searchRSSFeed", args: "q: String!, page: Int, engines: String", typeName: "String!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "searchAtomFeed", args: "q: String!, page: Int, engines: String", typeName: "String!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "batchSearch", args: "queries: [BatchQueryInput!]!", typeName: "[BatchSearchItem!]!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "bangs", typeName: "[Bang!]!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "autocompleteBangs", args: "q: String!", typeName: "Autocomplete!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "engines", typeName: "[Engine!]!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "health", typeName: "Health!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "engineHealth", typeName: "[EngineHealth!]!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "engineDetails", args: "name: String!", typeName: "Engine!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverStats", typeName: "ServerStats!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverVersion", typeName: "ServerVersion!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "homepageData", typeName: "Homepage!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "apiRoot", typeName: "Autodiscover!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "autodiscover", typeName: "Autodiscover!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverAbout", typeName: "ServerAbout!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverPrivacy", typeName: "ServerPrivacy!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverHelp", typeName: "ServerHelp!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverHelpMCP", typeName: "ServerHelpMCP!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverTerms", typeName: "ServerTerms!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverSecurity", typeName: "ServerSecurity!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverSecurityPolicy", typeName: "ServerSecurityPolicy!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverSecurityThanks", typeName: "ServerSecurityThanks!", descriptionKey: "graphql.field_descriptions.query"},
		{name: "serverDPO", typeName: "ServerDPO!", descriptionKey: "graphql.field_descriptions.query"},
	}},
	{name: "SearchResult", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "query", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "searchQuery", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "results", typeName: "[VideoResult!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "enginesUsed", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "enginesFailed", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "searchTimeMs", typeName: "Int64!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "hasBang", typeName: "Boolean", descriptionKey: "graphql.field_descriptions.value"}, {name: "bangEngines", typeName: "[String!]", descriptionKey: "graphql.field_descriptions.value"},
		{name: "cached", typeName: "Boolean", descriptionKey: "graphql.field_descriptions.value"}, {name: "engineStats", typeName: "[SearchEngineStatEntry!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "relatedSearches", typeName: "[String!]", descriptionKey: "graphql.field_descriptions.value"}, {name: "spellSuggestion", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "invalidBang", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "display", typeName: "SearchDisplay", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "VideoResult", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "id", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "url", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "thumbnail", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "previewUrl", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "downloadUrl", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "duration", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "durationSeconds", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "views", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "viewsCount", typeName: "Int64!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "rating", typeName: "Float", descriptionKey: "graphql.field_descriptions.value"}, {name: "quality", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "source", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "sourceDisplay", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "published", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "description", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "tags", typeName: "[String!]", descriptionKey: "graphql.field_descriptions.value"}, {name: "performer", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "SearchEngineStatEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "key", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "value", typeName: "SearchEngineStat!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "SearchEngineStat", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "responseTimeMs", typeName: "Int64!", descriptionKey: "graphql.field_descriptions.value"}, {name: "resultCount", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "error", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "SearchDisplay", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "searchTime", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "resultCount", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "resultCountText", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "resultCountFormats", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "Bang", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "bang", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "engineName", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "displayName", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "shortCode", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "Engine", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "displayName", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "enabled", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "available", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "tier", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"}, {name: "features", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "capabilities", typeName: "EngineCapabilities", descriptionKey: "graphql.field_descriptions.value"}, {name: "privacy", typeName: "EnginePrivacy!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "EngineCapabilities", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "hasPreview", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "hasDownload", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "hasDuration", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "hasViews", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "EnginePrivacy", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "requiresJS", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "setsCookies", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "hasTracking", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "EngineHealth", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "displayName", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "enabled", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "available", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "features", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "tier", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "capabilities", typeName: "EngineCapabilities", descriptionKey: "graphql.field_descriptions.value"}, {name: "privacy", typeName: "EnginePrivacy!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "health", typeName: "EngineHealthData!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "EngineHealthData", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "circuitState", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "circuitFailures", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "lastFailureAt", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "totalSuccesses", typeName: "UInt64!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "totalFailures", typeName: "UInt64!", descriptionKey: "graphql.field_descriptions.value"}, {name: "lastSuccessAt", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "avgLatencyMs", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"}, {name: "uptimePct", typeName: "Float!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "rateLimitedUntil", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "isRateLimited", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "Health", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "project", typeName: "HealthProject!", descriptionKey: "graphql.field_descriptions.value"}, {name: "status", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "pendingRestart", typeName: "Boolean", descriptionKey: "graphql.field_descriptions.value"}, {name: "restartReason", typeName: "[String!]", descriptionKey: "graphql.field_descriptions.value"},
		{name: "degradedReasons", typeName: "[String!]", descriptionKey: "graphql.field_descriptions.value"}, {name: "maintenance", typeName: "HealthMaintenance", descriptionKey: "graphql.field_descriptions.value"},
		{name: "version", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "goVersion", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "build", typeName: "HealthBuild!", descriptionKey: "graphql.field_descriptions.value"}, {name: "uptime", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "mode", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "dbType", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "dbLocality", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "timestamp", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "features", typeName: "HealthFeatures!", descriptionKey: "graphql.field_descriptions.value"}, {name: "checks", typeName: "[HealthCheckEntry!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "stats", typeName: "[HealthStatEntry!]!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthProject", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "tagline", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "description", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthBuild", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "commit", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "date", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthFeatures", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "tor", typeName: "HealthOverlay!", descriptionKey: "graphql.field_descriptions.value"}, {name: "i2p", typeName: "HealthI2P!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "geoip", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "cache", typeName: "HealthFallback!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "database", typeName: "HealthFallback", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthOverlay", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "enabled", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "running", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "state", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "status", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "hostname", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthI2P", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "enabled", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "running", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "state", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "status", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "hostname", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "provider", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthFallback", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "fallback", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthCheckEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "status", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "message", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthStatEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "value", typeName: "UInt64!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthMaintenance", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "reason", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "message", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "since", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "selfHealing", typeName: "HealthSelfHealing!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HealthSelfHealing", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "enabled", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "exhausted", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "attempts", typeName: "UInt64!", descriptionKey: "graphql.field_descriptions.value"}, {name: "lastAttempt", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "nextAttempt", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "UInt64", kind: "scalar", descriptionKey: "graphql.type_descriptions.object"},
	{name: "Int64", kind: "scalar", descriptionKey: "graphql.type_descriptions.object"},
	{name: "ServerStats", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "enginesEnabled", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"}, {name: "enginesTotal", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerVersion", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "version", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "commit", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "buildDate", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "officialSite", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "Homepage", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "description", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "badge", typeName: "HomepageBadge", descriptionKey: "graphql.field_descriptions.value"}, {name: "leadComponent", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "actions", typeName: "[HomepageAction!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "stats", typeName: "[HomepageStat!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "sections", typeName: "[HomepageSection!]!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HomepageBadge", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "label", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "status", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HomepageAction", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "id", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "label", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "url", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "primary", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HomepageStat", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "id", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "label", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "value", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HomepageSection", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "id", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "description", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "items", typeName: "[HomepageItem!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "component", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HomepageItem", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "id", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "label", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "url", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "description", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerAbout", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "content", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "format", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerTerms", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "content", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "format", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerDPO", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "email", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "privacyUrl", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerSecurityPolicy", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "policy", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerPrivacy", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "policyVersion", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "lastUpdated", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "summary", typeName: "PrivacySummary!", descriptionKey: "graphql.field_descriptions.value"}, {name: "dataCollection", typeName: "PrivacyCollection!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "clientSideStorage", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "serverSideStorage", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "cookiesUsed", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "thumbnailProxy", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "torSupported", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "thirdPartySent", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "PrivacySummary", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "dataStoredOnServer", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "dataSold", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "userControl", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "PrivacyCollection", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "userAccounts", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "browserFingerprint", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "userProfiles", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "thirdPartySharing", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "dataSold", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerHelp", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "content", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "format", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "pages", typeName: "[HelpPage!]!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "HelpPage", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "title", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "path", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerSecurity", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "contacts", typeName: "[SecurityContact!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "expires", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "pgp", typeName: "SecurityPGP!", descriptionKey: "graphql.field_descriptions.value"}, {name: "policyUrl", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "thanksUrl", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "reportUrl", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "SecurityContact", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "type", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "value", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "SecurityPGP", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "available", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "url", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "fingerprint", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerSecurityThanks", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "entries", typeName: "[SecurityThanksEntry!]!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "SecurityThanksEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "credit", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "date", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "severity", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "BatchQueryInput", kind: "input", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "q", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "page", typeName: "Int", descriptionKey: "graphql.field_descriptions.value"},
		{name: "engines", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "Autocomplete", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "suggestions", typeName: "[AutocompleteSuggestion!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "type", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "replace", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "AutocompleteSuggestion", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "term", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "type", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "bang", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "engineName", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "displayName", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "shortCode", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "Autodiscover", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "version", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "api", typeName: "[StringEntry!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "urls", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "onion", typeName: "String", descriptionKey: "graphql.field_descriptions.value"}, {name: "i2p", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "cliMinVersion", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "cliVersions", typeName: "[CLIVersionEntry!]!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "StringEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "key", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "value", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "CLIVersionEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "key", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "value", typeName: "CLIVersion!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "CLIVersion", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "version", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "sha256", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "ServerHelpMCP", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "enabled", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "url", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "aliases", typeName: "[String!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "auth", typeName: "MCPAuth!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "tools", typeName: "[MCPTool!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "project", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "MCPAuth", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "scheme", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "MCPTool", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "name", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "description", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "BatchSearchItem", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "ok", typeName: "Boolean!", descriptionKey: "graphql.field_descriptions.value"}, {name: "data", typeName: "SearchResult!", descriptionKey: "graphql.field_descriptions.value"},
		{name: "pagination", typeName: "[IntegerEntry!]!", descriptionKey: "graphql.field_descriptions.value"}, {name: "error", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
		{name: "message", typeName: "String", descriptionKey: "graphql.field_descriptions.value"},
	}},
	{name: "IntegerEntry", descriptionKey: "graphql.type_descriptions.object", fields: []schemaFieldAnnotation{
		{name: "key", typeName: "String!", descriptionKey: "graphql.field_descriptions.value"}, {name: "value", typeName: "Int!", descriptionKey: "graphql.field_descriptions.value"},
	}},
}

type schemaTypeAnnotation struct {
	name, descriptionKey string
	kind                 string
	fields               []schemaFieldAnnotation
}

type schemaFieldAnnotation struct {
	name, args, typeName, descriptionKey string
}

func renderSchemaAnnotations(translate func(string) string) string {
	var b strings.Builder
	for _, typ := range schemaAnnotations {
		if description := strings.TrimSpace(translate(typ.descriptionKey)); description != "" {
			fmt.Fprintf(&b, "\"\"\"%s\"\"\"\n", strings.ReplaceAll(description, `"""`, `'''`))
		}
		kind := typ.kind
		if kind == "" {
			kind = "type"
		}
		if kind == "scalar" {
			fmt.Fprintf(&b, "scalar %s\n\n", typ.name)
			continue
		}
		fmt.Fprintf(&b, "%s %s {\n", kind, typ.name)
		for _, field := range typ.fields {
			if description := strings.TrimSpace(translate(field.descriptionKey)); description != "" {
				fmt.Fprintf(&b, "  \"\"\"%s\"\"\"\n", strings.ReplaceAll(description, `"""`, `'''`))
			}
			args := ""
			if field.args != "" {
				args = "(" + field.args + ")"
			}
			fmt.Fprintf(&b, "  %s%s: %s\n", field.name, args, field.typeName)
		}
		b.WriteString("}\n\n")
	}
	return strings.TrimSpace(b.String()) + "\n"
}

//go:embed schema.graphql
var schemaSDL string

// SchemaSource is consumed by the deterministic generator to write the embedded artifact.
func SchemaSource() string {
	return renderSchemaAnnotations(func(key string) string { return i18n.Translate(i18n.DefaultLocale, key) })
}

// GraphQLHandler owns the executable GraphQL schema and its read-only resolvers.
type GraphQLHandler struct {
	appConfig      *config.AppConfig
	engineMgr      *engine.EngineManager
	searchRecorder func(string)
	readers        map[string]ReadOperation
	schema         *graphql.Schema
	schemaCache    map[string]*graphql.Schema
	schemaMu       sync.Mutex
}

// NewGraphQLHandler constructs the query-only schema with bounded parsing and execution.
func NewGraphQLHandler(appConfig *config.AppConfig, engineMgr *engine.EngineManager) *GraphQLHandler {
	h := &GraphQLHandler{appConfig: appConfig, engineMgr: engineMgr, readers: make(map[string]ReadOperation)}
	h.schemaCache = make(map[string]*graphql.Schema)
	h.schema = h.buildSchema(i18n.DefaultLocale)
	h.schemaCache[i18n.DefaultLocale] = h.schema
	return h
}

func (h *GraphQLHandler) buildSchema(lang string) *graphql.Schema {
	sdl := renderSchemaAnnotations(func(key string) string {
		return i18n.Translate(lang, key)
	})
	if lang == i18n.DefaultLocale && schemaSDL != "" {
		sdl = schemaSDL
	}
	return graphql.MustParseSchema(sdl, &queryResolver{handler: h},
		graphql.MaxDepth(12),
		graphql.MaxQueryLength(16<<10),
		graphql.MaxParallelism(8),
	)
}

func (h *GraphQLHandler) schemaForLocale(lang string) *graphql.Schema {
	if lang == "" {
		lang = i18n.DefaultLocale
	}
	h.schemaMu.Lock()
	defer h.schemaMu.Unlock()
	if schema := h.schemaCache[lang]; schema != nil {
		return schema
	}
	schema := h.buildSchema(lang)
	h.schemaCache[lang] = schema
	return schema
}

// ReadOperation adapts an existing JSON REST read handler without bypassing
// its request authentication, cookie, ownership, or content-negotiation rules.
type ReadOperation func(*http.Request, map[string]any) (string, error)

// SetReadOperation wires one existing REST read operation into GraphQL.
func (h *GraphQLHandler) SetReadOperation(name string, operation ReadOperation) {
	if h.readers == nil {
		h.readers = make(map[string]ReadOperation)
	}
	h.readers[name] = operation
}

// SetSearchRecorder wires the application callback for privacy-filtered search feed entries.
func (h *GraphQLHandler) SetSearchRecorder(record func(string)) {
	h.searchRecorder = record
}
