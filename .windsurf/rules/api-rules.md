---
trigger: always_on
description: "API Rules (PART 13, 14, 15)"
---

# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 8de81aeb254b75cc1c1a11781d608fc351345251e9d02537c72aaa369b00f77c on 2026-12-24. -->

## CRITICAL - NEVER DO
- Leave a defined API route unimplemented, undocumented, or inconsistent with its contract.
- Expose private diagnostics on public endpoints or bypass base URL, validation, authentication, or rate-limit rules.
- Weaken TLS or certificate validation contrary to PART 15.
- Let generated OpenAPI/Swagger output drift from the actual route registry and handlers.

## CRITICAL - ALWAYS DO
- Implement required health, readiness, version, and operational endpoints with their exact public/private data classifications.
- Use the API versioning, route structure, status codes, pagination, error, and content-negotiation rules in PART 14.
- List routes use `page` and `limit`, return `page`, `limit`, `total`, and `pages`, default to 250 with a 250 maximum, and follow any route-specific lower bound in PART 14.
- Keep IDEA.md’s route inventory, handler behavior, route registry, Swagger/OpenAPI, and docs synchronized.
- Keep split sitemap children in route inventory as one `/sitemap-{n}.xml` pattern; return `404` for an out-of-range file or while the sitemap is not split.
- Treat route registries and settings schemas as the API contract; registration, schema, handler, and generated documentation must agree.
- Validate TLS configuration, ACME behavior, certificate lifecycle, and challenge inputs per PART 15.
- Normalize valid certificate domains before validation; host values used for FQDN validation remain bare names and are rejected if they include whitespace or URL components.
- Keep compatibility shims limited to third-party service formats; never retain this project's removed routes or add backward-compatibility aliases for them.
- Apply the request limits, trusted-proxy, Tor semantics, and base URL rules from PART 12.

## KEY RULES
- Public health output must not leak Tier 1 or Tier 3 information.
- GraphQL is public and read-only: expose public data only, without owner, operator, token-gated, or cookie-bound preference fields.
- Route changes require matching API documentation and tests for supported response formats.
- Keep OpenAPI and GraphQL generated output synchronized with the route and response contracts; GraphQL is derived only from eligible public reads and remains read-only.
- The homepage API and `/` use one locale-resolved data model. Human-readable values come from the stable `homepage.*` translation keys; section and item IDs are unique lowercase slugs, and every item has a stable ID.
- Browser report intake uses `/server/reports/{name}`; media types, empty 204, 429/Retry-After, 415, and the generated OpenAPI path parameter must match PART 11 and 14.
- A compatibility layer is an adapter over canonical services: implement only the requested route inventory and preserve the target wire format while enforcing canonical authorization, limits, validation, logging, and privacy.

For complete details, see AI.md PART 13, 14, 15.
