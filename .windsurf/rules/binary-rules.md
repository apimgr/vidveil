---
trigger: always_on
description: "Binary Rules (PART 7, 8, 32)"
---

# Binary Rules (PART 7, 8, 32)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Enable CGO or ship a dynamically linked application binary.
- Drop required server CLI flags/subcommands, change their names, or add short flags other than `-h` and `-v`.
- Embed mutable external databases or platform data that AI.md requires to be downloaded/managed at runtime.
- Make the companion CLI a thin alias when PART 32 requires full CLI/TUI/GUI behavior.

## CRITICAL - ALWAYS DO
- Build static server and companion client binaries for all eight required OS/architecture combinations.
- Embed application assets and follow PART 7’s display, theme, terminal, and banner package requirements.
- Follow server startup order, graceful shutdown, PID handling, directory validation, output-stream, and exit-code contracts.
- Support NO_COLOR and the specified CLI display/mode selection (`production`, `development`, or `debug`) and resize behavior.
- Detect remote sessions from `SSH_CLIENT`, `SSH_TTY`, or `SSH_CONNECTION`; compile the GUI into the standard client artifact on supported Linux, macOS, and Windows targets, with no GUI build tag or separate GUI artifact.
- User-selected `--config` and `logging.file` paths may be external; never escalate, change their ownership/mode, or create external parent directories. External config paths must already exist and are read-only.
- The companion CLI always accepts `--server` for the server URL; an embedded official site supplies only the default.
- Send CLI errors to stderr, preserving stdout for normal output and machine-readable responses.
- Write CLI audit events to the configured `log.file` (default `{log_dir}/cli.log`) and stderr; never send them to the server audit log.
- Keep runtime update sources, checksum verification, and replacement behavior aligned with AI.md.
- Encode every user-controlled CLI URL component by path segment or query-value rules; do not interpolate raw input into request URLs.
- Keep the canonical client `--output` formats to `json`, `table`, and `plain`.
- Generate shell completion from the same command/flag definitions as help; support arbitrary argument order, scoped non-repeating flags, dynamic values, file-path flags, and all five specified shells.
- Server release selection follows PART 22: strict SemVer for stable tags, 14-digit UTC timestamps for beta tags, publication-time comparison across formats, and no update when current-release metadata is missing unless `BUILD_EPOCH` provides the specified baseline.
- Parse NVD timestamps without a zone suffix as UTC; accept `Z` and offsets too. Skip and count malformed records with one warning per run that includes the count and first CVE ID; fail only when a non-empty page has no valid record.
- Keep the server startup banner responsive on TTY output; for non-TTY stdout, emit its Plain form, and never write a startup banner to logs.
- For per-user updates, keep the full readiness/finalize/rollback flow under the installing UID and never escalate.
- `--status` exits `0` only for healthy and `1` for degraded or unhealthy; the client warns only when server/client major versions differ.
- Each binary and command help text ends with an `Exit Codes` block listing every code above `2` that it can return; top-level help lists the whole binary, and scoped help lists that command.
- A command that writes requested output returns `74` and reports the stdout write failure on stderr; the final help block follows all help text and includes `74` where output can fail.

## KEY RULES
- Server is `{project_name}`; the required client is `{project_name}-cli`.
- Local Go binaries and release outputs belong under `$PROJECT_TMP_DIR/go/bin/` and `$PROJECT_TMP_DIR/go/release/`, outside the source checkout.
- See PART 8 for the non-negotiable server command interface and PART 32 for client/TUI/GUI behavior.
- For clients with bare search terms, recognized commands take precedence; unmatched first words remain search input and `-- <term>` forces a command-like term to be searched.
- Client help documents `0`, `1`, `2`, and the binary's applicable codes above `2` in its final `Exit Codes` block.

For complete details, see AI.md PART 7, 8, 32.
