---
trigger: always_on
description: "Frontend Rules (PART 16)"
---

# Frontend Rules (PART 16)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 150fb338b490333332ace3118fbe09bb072765b34aecb10fbd87cd1d9e258415 on 2026-12-24. -->

## CRITICAL - NEVER DO
- Use client-side rendering (React, Vue, Angular, etc.), client-side routing, or JavaScript for core functionality.
- Put business logic in JavaScript or require JavaScript for core functionality.
- Use desktop-first CSS, inline CSS/JavaScript, JavaScript alerts, placeholder pages, or empty handlers.
- Let long strings break mobile layouts.

## CRITICAL - ALWAYS DO
- Use server-side Go templates and progressive enhancement; every core flow must work without JavaScript.
- Use mobile-first responsive CSS, WCAG 2.1 AA accessibility, and touch targets of at least 44×44px.
- Footer links use `.site-footer a` as inline blocks with `min-height` and `line-height` of `var(--size-md)`; keep their base link colors.
- Include the canonical documentation link in the public footer when its destination answers; do not expose external destinations through Tor or I2P pages.
- Apply `word-break: break-all`, `overflow-wrap: break-word`, and monospace styling to specified long strings; use the separate scroll-box treatment for onion/I2P copy targets.
- Source about/help content from IDEA.md; source privacy, terms, and contact content/settings exactly as PART 16 specifies.
- Keep every server page useful, complete, secure, localized, and consistent with real routes and behavior.
- Render cookie-consent categories and analytics disclosure from canonical localized content, matching the operator's configured sharing state.
- The `/` page and homepage API share one locale-resolved, validated data model; every homepage locale ships the stable keys, including translated section/item values when IDEA.md declares them.
- Raw owner tokens remain in HttpOnly cookies and are never stored in JavaScript-readable storage. Browser favorite actions use the cookie-authorized same-origin route; `/api/**` remains Bearer-authenticated.

## KEY RULES
- Server owns validation, rendering, formatting, and business logic. JavaScript is limited to browser-only enhancements.
- Follow the page, theme, CSP, responsive breakpoint, form, and no-JS requirements in PART 16.
- Search query and filters share one server-rendered GET `/search` form; result and favorite cards use the specified responsive grid breakpoints and remain usable without JavaScript.
- Follow responsive action-row ordering and omit the header theme-toggle form only on `/server/preferences`, where the page form provides the theme control.
- Every `/server/*` page uses the shared page shell and registry-driven hubs; each table scrolls only inside its `.table-wrapper`, and long content must wrap or use its specified scroll-box component.
- Include the specified 640px small+ and 1280px large-desktop+ responsive breakpoints.
- Verify layouts at the required narrow mobile widths without using global horizontal clipping to hide overflow.
- The navigation checkbox carries the accessible name; do not add `aria-label` to its hamburger, close, or scrim labels.
- Persist the theme cookie only after consent to the Preferences category; without consent, leave it unset and show the required consent notice.
- Place `.nav-panel` and `.nav-overlay` after the footer as siblings of `<main>`; they must never sit between `<main>` and the footer.
- Cache only eligible public navigation responses under `/__offline/{variant}{path}{query}`; the server supplies the preference-only variant in a header and page meta tag, and the worker never uses `ignoreVary`.
- Register the worker only for installed-app pages or the explicit push/sync meta contract; ordinary tabs remove the root-scope registration and VidVeil caches without reloading. Check for updates on load, visible, online, and hourly.

For complete details, see AI.md PART 16.
