# Unfinished Work

- [ ] Complete the PARTS 8–22 implementation and documentation audit, including startup, configuration, database/mirror behavior, security, scheduled services, backup/restore, and release/update paths. Read and verify the current AI.md sections against source, tests, config, server pages, and operator docs; fix every mismatch.
- [ ] Complete the PARTS 24–29 audit across service templates, Makefile, Docker, testing, ReadTheDocs, and all five CI/CD providers. Verify each provider's triggers, build targets, staged artifacts, release links, attestations, and security gates against current AI.md.
- [ ] Complete the PARTS 30–33 and FINAL CHECKPOINT comparison across translations, accessibility, IDEA.md, server pages, docs, generated API references, and implementation. Correct every mismatch found.
- [ ] Validate native GUI resizing and operation on a supported desktop display. Previous Xvfb attempts crashed in `goffi` EGL initialization; no native display was available, and the Incus service lacked `qemu-system-x86_64`.
- [ ] After the remaining alignment work, run every current AI.md test, lint, build, documentation, workflow, image, browser, and applicable service-lifecycle check; fix failures, commit all changes from `main`, push, and verify all provider CI/CD runs pass.
