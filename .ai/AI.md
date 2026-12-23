# VidVeil Project Memory (Generic AI tools)

## Source of truth

- `AI.md` is the read-only implementation specification. Never edit it.
- `IDEA.md` defines product intent; code and documentation are not authorities over either file.
- Read the complete relevant AI.md PART and its rule summary before implementation.
- Keep server behavior and pages server-rendered; core actions work without JavaScript.
- Validate every input server-side, protect cookie-authenticated mutations with the specified CSRF rules, and keep backend APIs outside frontend CSRF scope.
- Keep config file-based and hot-reloaded; there is no runtime settings API or admin UI.
- Keep temporary data and build outputs under the project-scoped OS temp directory, never in the checkout.
- Build Go projects in the maintained toolchain container with `CGO_ENABLED=0`.
- Follow the applicable rules under the tool-specific rules directory and re-check AI.md after any spec update.
- Update project documentation and tracked task files with the same change; do not leave stubs or untracked findings.
- Run the full test and lint gates before committing. Commit and push only through the prescribed `gitcommit` workflow.
