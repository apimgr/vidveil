# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 5651fda3febf4c894066fff8023dc9df6d4170dc4c140f430baf3baae0acf4ab on 2026-12-13. -->

## CRITICAL - NEVER DO
- Leave a defined API route unimplemented, undocumented, or inconsistent with its contract.
- Expose private diagnostics on public endpoints or bypass base URL, validation, authentication, or rate-limit rules.
- Weaken TLS or certificate validation contrary to PART 15.
- Let generated OpenAPI/Swagger output drift from the actual route registry and handlers.

## CRITICAL - ALWAYS DO
- Implement required health, readiness, version, and operational endpoints with their exact public/private data classifications.
- Use the API versioning, route structure, status codes, pagination, error, and content-negotiation rules in PART 14.
- Keep IDEA.md’s route inventory, handler behavior, route registry, Swagger/OpenAPI, and docs synchronized.
- Treat route registries and settings schemas as the API contract; registration, schema, handler, and generated documentation must agree.
- Validate TLS configuration, ACME behavior, certificate lifecycle, and challenge inputs per PART 15.
- Apply the request limits, trusted-proxy, Tor semantics, and base URL rules from PART 12.

## KEY RULES
- Public health output must not leak Tier 1 or Tier 3 information.
- GraphQL is public and read-only: expose public data only, without owner, operator, token-gated, or cookie-bound preference fields.
- Route changes require matching API documentation and tests for supported response formats.
- The homepage API and `/` use one locale-resolved data model. Human-readable values come from the stable `homepage.*` translation keys; section and item IDs are unique lowercase slugs, and every item has a stable ID.
- Browser report intake uses `/server/reports/{name}`; media types, empty 204, 429/Retry-After, 415, and the generated OpenAPI path parameter must match PART 11 and 14.

For complete details, see AI.md PART 13, 14, 15.
