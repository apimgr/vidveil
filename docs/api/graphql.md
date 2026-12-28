# GraphQL API

The versioned endpoint is `/api/v1/server/graphql` and
accepts POST and query-only GET requests. The unversioned `/api/graphql` alias
also accepts POST and query-only GET requests. GET parameters are `query`,
optional JSON `variables`, and optional `operationName`. A GET without `query`
returns HTTP 422 with
`Content-Type: application/graphql-response+json` and the JSON error
`{"errors":[{"message":"Missing required query parameter: query","extensions":{"code":"VALIDATION_FAILED","status":422}}]}`;
the message is translated for the request language and the response has no
`data` field. Other malformed GraphQL-over-HTTP requests use the same response
map with an appropriate HTTP status and an `extensions` object containing the
error code and status. GraphQL validation and execution errors use HTTP 200;
their messages are translated, and `extensions` contains the validation or
resolver code plus the HTTP status. Resolver errors preserve their REST error
code and status.

GraphQL is query-only. The read-only `POST /api/v1/search/batch` operation is
available as a GraphQL query. Binary media streams, internal metrics,
authenticated reads, personalized preference reads, state-changing routes,
and document endpoints are outside the GraphQL surface.

Successful query-only GET requests use `Cache-Control: public, max-age=30`
only when every selected root field returns the same data to every visitor.
The current cacheable root fields are `autocompleteBangs`, `bangs`,
`engineDetails`, `engines`, `serverStats`, and `serverVersion`; `__typename`
is also cacheable. Queries containing `health` or another
request-dependent field, mixed queries, failed GraphQL operations, requests
with an `Authorization` header or cookie, and all POST requests use
`Cache-Control: private, no-store`. Public responses vary by `Accept`,
`Accept-Language`, and `User-Agent`.

GraphiQL interface: `/server/docs/graphql`

## Query fields

The query fields currently exposed by the embedded schema are:

```graphql
"""Read-only root operations for VidVeil APIs."""
type Query {
  """Reads the corresponding VidVeil service data."""
  searchVideos(q: String!, page: Int, engines: String, showAi: String, previewFirst: String, sort: String, quality: String, minQuality: Int, duration: String, minDuration: Int, session: String, nocache: String, display: String, displayOffset: Int): SearchResult!
  """Reads the corresponding VidVeil service data."""
  searchRSSFeed(q: String!, page: Int, engines: String): String!
  """Reads the corresponding VidVeil service data."""
  searchAtomFeed(q: String!, page: Int, engines: String): String!
  """Reads the corresponding VidVeil service data."""
  batchSearch(queries: [BatchQueryInput!]!): [BatchSearchItem!]!
  """Reads the corresponding VidVeil service data."""
  bangs: [Bang!]!
  """Reads the corresponding VidVeil service data."""
  autocompleteBangs(q: String!): Autocomplete!
  """Reads the corresponding VidVeil service data."""
  engines: [Engine!]!
  """Reads the corresponding VidVeil service data."""
  health: Health!
  """Reads the corresponding VidVeil service data."""
  engineHealth: [EngineHealth!]!
  """Reads the corresponding VidVeil service data."""
  engineDetails(name: String!): Engine!
  """Reads the corresponding VidVeil service data."""
  serverStats: ServerStats!
  """Reads the corresponding VidVeil service data."""
  serverVersion: ServerVersion!
  """Reads the corresponding VidVeil service data."""
  homepageData: Homepage!
  """Reads the corresponding VidVeil service data."""
  apiRoot: Autodiscover!
  """Reads the corresponding VidVeil service data."""
  autodiscover: Autodiscover!
  """Reads the corresponding VidVeil service data."""
  serverAbout: ServerAbout!
  """Reads the corresponding VidVeil service data."""
  serverPrivacy: ServerPrivacy!
  """Reads the corresponding VidVeil service data."""
  serverHelp: ServerHelp!
  """Reads the corresponding VidVeil service data."""
  serverHelpMCP: ServerHelpMCP!
  """Reads the corresponding VidVeil service data."""
  serverTerms: ServerTerms!
  """Reads the corresponding VidVeil service data."""
  serverSecurity: ServerSecurity!
  """Reads the corresponding VidVeil service data."""
  serverSecurityPolicy: ServerSecurityPolicy!
  """Reads the corresponding VidVeil service data."""
  serverSecurityThanks: ServerSecurityThanks!
  """Reads the corresponding VidVeil service data."""
  serverDPO: ServerDPO!
}

"""Structured data returned by a VidVeil API operation."""
type SearchResult {
  """A value returned in the API result."""
  query: String!
  """A value returned in the API result."""
  searchQuery: String
  """A value returned in the API result."""
  results: [VideoResult!]!
  """A value returned in the API result."""
  enginesUsed: [String!]!
  """A value returned in the API result."""
  enginesFailed: [String!]!
  """A value returned in the API result."""
  searchTimeMs: Int64!
  """A value returned in the API result."""
  hasBang: Boolean
  """A value returned in the API result."""
  bangEngines: [String!]
  """A value returned in the API result."""
  cached: Boolean
  """A value returned in the API result."""
  engineStats: [SearchEngineStatEntry!]!
  """A value returned in the API result."""
  relatedSearches: [String!]
  """A value returned in the API result."""
  spellSuggestion: String
  """A value returned in the API result."""
  invalidBang: String
  """A value returned in the API result."""
  display: SearchDisplay
}

"""Structured data returned by a VidVeil API operation."""
type VideoResult {
  """A value returned in the API result."""
  id: String!
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  url: String!
  """A value returned in the API result."""
  thumbnail: String!
  """A value returned in the API result."""
  previewUrl: String
  """A value returned in the API result."""
  downloadUrl: String
  """A value returned in the API result."""
  duration: String!
  """A value returned in the API result."""
  durationSeconds: Int!
  """A value returned in the API result."""
  views: String!
  """A value returned in the API result."""
  viewsCount: Int64!
  """A value returned in the API result."""
  rating: Float
  """A value returned in the API result."""
  quality: String
  """A value returned in the API result."""
  source: String!
  """A value returned in the API result."""
  sourceDisplay: String!
  """A value returned in the API result."""
  published: String
  """A value returned in the API result."""
  description: String
  """A value returned in the API result."""
  tags: [String!]
  """A value returned in the API result."""
  performer: String
}

"""Structured data returned by a VidVeil API operation."""
type SearchEngineStatEntry {
  """A value returned in the API result."""
  key: String!
  """A value returned in the API result."""
  value: SearchEngineStat!
}

"""Structured data returned by a VidVeil API operation."""
type SearchEngineStat {
  """A value returned in the API result."""
  responseTimeMs: Int64!
  """A value returned in the API result."""
  resultCount: Int!
  """A value returned in the API result."""
  error: String
}

"""Structured data returned by a VidVeil API operation."""
type SearchDisplay {
  """A value returned in the API result."""
  searchTime: String!
  """A value returned in the API result."""
  resultCount: Int!
  """A value returned in the API result."""
  resultCountText: String!
  """A value returned in the API result."""
  resultCountFormats: [String!]!
}

"""Structured data returned by a VidVeil API operation."""
type Bang {
  """A value returned in the API result."""
  bang: String!
  """A value returned in the API result."""
  engineName: String!
  """A value returned in the API result."""
  displayName: String!
  """A value returned in the API result."""
  shortCode: String!
}

"""Structured data returned by a VidVeil API operation."""
type Engine {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  displayName: String!
  """A value returned in the API result."""
  enabled: Boolean!
  """A value returned in the API result."""
  available: Boolean!
  """A value returned in the API result."""
  tier: Int!
  """A value returned in the API result."""
  features: [String!]!
  """A value returned in the API result."""
  capabilities: EngineCapabilities
  """A value returned in the API result."""
  privacy: EnginePrivacy!
}

"""Structured data returned by a VidVeil API operation."""
type EngineCapabilities {
  """A value returned in the API result."""
  hasPreview: Boolean!
  """A value returned in the API result."""
  hasDownload: Boolean!
  """A value returned in the API result."""
  hasDuration: Boolean!
  """A value returned in the API result."""
  hasViews: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type EnginePrivacy {
  """A value returned in the API result."""
  requiresJS: Boolean!
  """A value returned in the API result."""
  setsCookies: Boolean!
  """A value returned in the API result."""
  hasTracking: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type EngineHealth {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  displayName: String!
  """A value returned in the API result."""
  enabled: Boolean!
  """A value returned in the API result."""
  available: Boolean!
  """A value returned in the API result."""
  features: [String!]!
  """A value returned in the API result."""
  tier: Int!
  """A value returned in the API result."""
  capabilities: EngineCapabilities
  """A value returned in the API result."""
  privacy: EnginePrivacy!
  """A value returned in the API result."""
  health: EngineHealthData!
}

"""Structured data returned by a VidVeil API operation."""
type EngineHealthData {
  """A value returned in the API result."""
  circuitState: String!
  """A value returned in the API result."""
  circuitFailures: Int!
  """A value returned in the API result."""
  lastFailureAt: String!
  """A value returned in the API result."""
  totalSuccesses: UInt64!
  """A value returned in the API result."""
  totalFailures: UInt64!
  """A value returned in the API result."""
  lastSuccessAt: String!
  """A value returned in the API result."""
  avgLatencyMs: Int!
  """A value returned in the API result."""
  uptimePct: Float!
  """A value returned in the API result."""
  rateLimitedUntil: String!
  """A value returned in the API result."""
  isRateLimited: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type Health {
  """A value returned in the API result."""
  project: HealthProject!
  """A value returned in the API result."""
  status: String!
  """A value returned in the API result."""
  pendingRestart: Boolean
  """A value returned in the API result."""
  restartReason: [String!]
  """A value returned in the API result."""
  degradedReasons: [String!]
  """A value returned in the API result."""
  maintenance: HealthMaintenance
  """A value returned in the API result."""
  version: String!
  """A value returned in the API result."""
  goVersion: String!
  """A value returned in the API result."""
  build: HealthBuild!
  """A value returned in the API result."""
  uptime: String!
  """A value returned in the API result."""
  mode: String!
  """A value returned in the API result."""
  dbType: String!
  """A value returned in the API result."""
  dbLocality: String!
  """A value returned in the API result."""
  timestamp: String!
  """A value returned in the API result."""
  features: HealthFeatures!
  """A value returned in the API result."""
  checks: [HealthCheckEntry!]!
  """A value returned in the API result."""
  stats: [HealthStatEntry!]!
}

"""Structured data returned by a VidVeil API operation."""
type HealthProject {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  tagline: String!
  """A value returned in the API result."""
  description: String!
}

"""Structured data returned by a VidVeil API operation."""
type HealthBuild {
  """A value returned in the API result."""
  commit: String!
  """A value returned in the API result."""
  date: String!
}

"""Structured data returned by a VidVeil API operation."""
type HealthFeatures {
  """A value returned in the API result."""
  tor: HealthOverlay!
  """A value returned in the API result."""
  i2p: HealthI2P!
  """A value returned in the API result."""
  geoip: String!
  """A value returned in the API result."""
  cache: HealthFallback!
  """A value returned in the API result."""
  database: HealthFallback
}

"""Structured data returned by a VidVeil API operation."""
type HealthOverlay {
  """A value returned in the API result."""
  enabled: Boolean!
  """A value returned in the API result."""
  running: Boolean!
  """A value returned in the API result."""
  state: String!
  """A value returned in the API result."""
  status: String!
  """A value returned in the API result."""
  hostname: String!
}

"""Structured data returned by a VidVeil API operation."""
type HealthI2P {
  """A value returned in the API result."""
  enabled: Boolean!
  """A value returned in the API result."""
  running: Boolean!
  """A value returned in the API result."""
  state: String!
  """A value returned in the API result."""
  status: String!
  """A value returned in the API result."""
  hostname: String!
  """A value returned in the API result."""
  provider: String!
}

"""Structured data returned by a VidVeil API operation."""
type HealthFallback {
  """A value returned in the API result."""
  fallback: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type HealthCheckEntry {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  status: String!
  """A value returned in the API result."""
  message: String!
}

"""Structured data returned by a VidVeil API operation."""
type HealthStatEntry {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  value: UInt64!
}

"""Structured data returned by a VidVeil API operation."""
type HealthMaintenance {
  """A value returned in the API result."""
  reason: String!
  """A value returned in the API result."""
  message: String!
  """A value returned in the API result."""
  since: String!
  """A value returned in the API result."""
  selfHealing: HealthSelfHealing!
}

"""Structured data returned by a VidVeil API operation."""
type HealthSelfHealing {
  """A value returned in the API result."""
  enabled: Boolean!
  """A value returned in the API result."""
  exhausted: Boolean!
  """A value returned in the API result."""
  attempts: UInt64!
  """A value returned in the API result."""
  lastAttempt: String
  """A value returned in the API result."""
  nextAttempt: String
}

"""Structured data returned by a VidVeil API operation."""
scalar UInt64

"""Structured data returned by a VidVeil API operation."""
scalar Int64

"""Structured data returned by a VidVeil API operation."""
type ServerStats {
  """A value returned in the API result."""
  enginesEnabled: Int!
  """A value returned in the API result."""
  enginesTotal: Int!
}

"""Structured data returned by a VidVeil API operation."""
type ServerVersion {
  """A value returned in the API result."""
  version: String!
  """A value returned in the API result."""
  commit: String!
  """A value returned in the API result."""
  buildDate: String!
  """A value returned in the API result."""
  officialSite: String!
}

"""Structured data returned by a VidVeil API operation."""
type Homepage {
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  description: String!
  """A value returned in the API result."""
  badge: HomepageBadge
  """A value returned in the API result."""
  leadComponent: String!
  """A value returned in the API result."""
  actions: [HomepageAction!]!
  """A value returned in the API result."""
  stats: [HomepageStat!]!
  """A value returned in the API result."""
  sections: [HomepageSection!]!
}

"""Structured data returned by a VidVeil API operation."""
type HomepageBadge {
  """A value returned in the API result."""
  label: String!
  """A value returned in the API result."""
  status: String!
}

"""Structured data returned by a VidVeil API operation."""
type HomepageAction {
  """A value returned in the API result."""
  id: String!
  """A value returned in the API result."""
  label: String!
  """A value returned in the API result."""
  url: String!
  """A value returned in the API result."""
  primary: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type HomepageStat {
  """A value returned in the API result."""
  id: String!
  """A value returned in the API result."""
  label: String!
  """A value returned in the API result."""
  value: String!
}

"""Structured data returned by a VidVeil API operation."""
type HomepageSection {
  """A value returned in the API result."""
  id: String!
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  description: String!
  """A value returned in the API result."""
  items: [HomepageItem!]!
  """A value returned in the API result."""
  component: String
}

"""Structured data returned by a VidVeil API operation."""
type HomepageItem {
  """A value returned in the API result."""
  id: String!
  """A value returned in the API result."""
  label: String!
  """A value returned in the API result."""
  url: String
  """A value returned in the API result."""
  description: String!
}

"""Structured data returned by a VidVeil API operation."""
type ServerAbout {
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  content: String!
  """A value returned in the API result."""
  format: String!
}

"""Structured data returned by a VidVeil API operation."""
type ServerTerms {
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  content: String!
  """A value returned in the API result."""
  format: String!
}

"""Structured data returned by a VidVeil API operation."""
type ServerDPO {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  email: String!
  """A value returned in the API result."""
  privacyUrl: String
}

"""Structured data returned by a VidVeil API operation."""
type ServerSecurityPolicy {
  """A value returned in the API result."""
  policy: String!
}

"""Structured data returned by a VidVeil API operation."""
type ServerPrivacy {
  """A value returned in the API result."""
  policyVersion: String!
  """A value returned in the API result."""
  lastUpdated: String!
  """A value returned in the API result."""
  summary: PrivacySummary!
  """A value returned in the API result."""
  dataCollection: PrivacyCollection!
  """A value returned in the API result."""
  clientSideStorage: [String!]!
  """A value returned in the API result."""
  serverSideStorage: [String!]!
  """A value returned in the API result."""
  cookiesUsed: [String!]!
  """A value returned in the API result."""
  thumbnailProxy: Boolean!
  """A value returned in the API result."""
  torSupported: Boolean!
  """A value returned in the API result."""
  thirdPartySent: String!
}

"""Structured data returned by a VidVeil API operation."""
type PrivacySummary {
  """A value returned in the API result."""
  dataStoredOnServer: Boolean!
  """A value returned in the API result."""
  dataSold: Boolean!
  """A value returned in the API result."""
  userControl: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type PrivacyCollection {
  """A value returned in the API result."""
  userAccounts: Boolean!
  """A value returned in the API result."""
  browserFingerprint: Boolean!
  """A value returned in the API result."""
  userProfiles: Boolean!
  """A value returned in the API result."""
  thirdPartySharing: Boolean!
  """A value returned in the API result."""
  dataSold: Boolean!
}

"""Structured data returned by a VidVeil API operation."""
type ServerHelp {
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  content: String!
  """A value returned in the API result."""
  format: String!
  """A value returned in the API result."""
  pages: [HelpPage!]!
}

"""Structured data returned by a VidVeil API operation."""
type HelpPage {
  """A value returned in the API result."""
  title: String!
  """A value returned in the API result."""
  path: String!
}

"""Structured data returned by a VidVeil API operation."""
type ServerSecurity {
  """A value returned in the API result."""
  contacts: [SecurityContact!]!
  """A value returned in the API result."""
  expires: String!
  """A value returned in the API result."""
  pgp: SecurityPGP!
  """A value returned in the API result."""
  policyUrl: String!
  """A value returned in the API result."""
  thanksUrl: String!
  """A value returned in the API result."""
  reportUrl: String
}

"""Structured data returned by a VidVeil API operation."""
type SecurityContact {
  """A value returned in the API result."""
  type: String!
  """A value returned in the API result."""
  value: String!
}

"""Structured data returned by a VidVeil API operation."""
type SecurityPGP {
  """A value returned in the API result."""
  available: Boolean!
  """A value returned in the API result."""
  url: String
  """A value returned in the API result."""
  fingerprint: String
}

"""Structured data returned by a VidVeil API operation."""
type ServerSecurityThanks {
  """A value returned in the API result."""
  entries: [SecurityThanksEntry!]!
}

"""Structured data returned by a VidVeil API operation."""
type SecurityThanksEntry {
  """A value returned in the API result."""
  credit: String!
  """A value returned in the API result."""
  date: String!
  """A value returned in the API result."""
  severity: String!
}

"""Structured data returned by a VidVeil API operation."""
input BatchQueryInput {
  """A value returned in the API result."""
  q: String!
  """A value returned in the API result."""
  page: Int
  """A value returned in the API result."""
  engines: String
}

"""Structured data returned by a VidVeil API operation."""
type Autocomplete {
  """A value returned in the API result."""
  suggestions: [AutocompleteSuggestion!]!
  """A value returned in the API result."""
  type: String!
  """A value returned in the API result."""
  replace: String
}

"""Structured data returned by a VidVeil API operation."""
type AutocompleteSuggestion {
  """A value returned in the API result."""
  term: String!
  """A value returned in the API result."""
  type: String!
  """A value returned in the API result."""
  bang: String
  """A value returned in the API result."""
  engineName: String
  """A value returned in the API result."""
  displayName: String
  """A value returned in the API result."""
  shortCode: String
}

"""Structured data returned by a VidVeil API operation."""
type Autodiscover {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  version: String!
  """A value returned in the API result."""
  api: [StringEntry!]!
  """A value returned in the API result."""
  urls: [String!]!
  """A value returned in the API result."""
  onion: String
  """A value returned in the API result."""
  i2p: String
  """A value returned in the API result."""
  cliMinVersion: String!
  """A value returned in the API result."""
  cliVersions: [CLIVersionEntry!]!
}

"""Structured data returned by a VidVeil API operation."""
type StringEntry {
  """A value returned in the API result."""
  key: String!
  """A value returned in the API result."""
  value: String!
}

"""Structured data returned by a VidVeil API operation."""
type CLIVersionEntry {
  """A value returned in the API result."""
  key: String!
  """A value returned in the API result."""
  value: CLIVersion!
}

"""Structured data returned by a VidVeil API operation."""
type CLIVersion {
  """A value returned in the API result."""
  version: String!
  """A value returned in the API result."""
  sha256: String!
}

"""Structured data returned by a VidVeil API operation."""
type ServerHelpMCP {
  """A value returned in the API result."""
  enabled: Boolean!
  """A value returned in the API result."""
  url: String!
  """A value returned in the API result."""
  aliases: [String!]!
  """A value returned in the API result."""
  auth: MCPAuth!
  """A value returned in the API result."""
  tools: [MCPTool!]!
  """A value returned in the API result."""
  project: String!
}

"""Structured data returned by a VidVeil API operation."""
type MCPAuth {
  """A value returned in the API result."""
  scheme: String!
}

"""Structured data returned by a VidVeil API operation."""
type MCPTool {
  """A value returned in the API result."""
  name: String!
  """A value returned in the API result."""
  description: String!
}

"""Structured data returned by a VidVeil API operation."""
type BatchSearchItem {
  """A value returned in the API result."""
  ok: Boolean!
  """A value returned in the API result."""
  data: SearchResult!
  """A value returned in the API result."""
  pagination: [IntegerEntry!]!
  """A value returned in the API result."""
  error: String
  """A value returned in the API result."""
  message: String
}

"""Structured data returned by a VidVeil API operation."""
type IntegerEntry {
  """A value returned in the API result."""
  key: String!
  """A value returned in the API result."""
  value: Int!
}
```

`batchSearch` accepts the same query objects as `POST /api/v1/search/batch`
and returns typed result objects. Autocomplete, API discovery and MCP help
also use typed fields. Search results, statistics,
version, engine details and health, homepage, `bangs`, `engines`, privacy,
help, security, and `health` use typed fields. Engine-health counters use the
`UInt64` scalar and remain numeric JSON values.
`searchRSSFeed` and `searchAtomFeed` return their respective XML
representation as a GraphQL string. The API contract inventory in IDEA.md
identifies each project-defined
route's field or exclusion reason.

## Search example

```graphql
query Search($q: String!, $page: Int) {
  searchVideos(q: $q, page: $page) {
    query
    results { id title url duration durationSeconds views viewsCount source sourceDisplay }
    enginesUsed
    enginesFailed
    searchTimeMs
  }
}
```

Variables:

```json
{"q":"example","page":1}
```

## Engine detail example

```graphql
query Engine($name: String!) {
  engineDetails(name: $name) {
    name displayName enabled available tier features
    capabilities { hasPreview hasDownload hasDuration hasViews }
    privacy { requiresJS setsCookies hasTracking }
  }
}
```

## Search feed example

```graphql
query RSS($q: String!) {
  searchRSSFeed(q: $q)
}
```

The Atom field is `searchAtomFeed` and accepts the same `q`, optional `page`,
and optional `engines` arguments.

## Theme and localization

GraphQL schema type and field descriptions use the selected request language.
The generated SDL is embedded from Go schema annotations and is regenerated
with the API artifacts during builds.

## Health result

`health` reads the public `/api/v1/server/healthz` response and returns its
bare payload, including project, status, restart and maintenance state, build
metadata, runtime, features, checks, and statistics. The dynamic `checks` and
`stats` objects are returned as name-sorted entry lists. Check entries contain
`name`, `status`, and an empty `message` when the REST check has no message.
Stat entries use the `UInt64` scalar so large counters remain numeric JSON
values without 32-bit truncation.
