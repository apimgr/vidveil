# Unfinished Work

- [ ] Complete the PARTS 8–22 implementation and documentation audit, including startup, configuration, database/mirror behavior, security, scheduled services, backup/restore, and release/update paths. Read and verify the current AI.md sections against source, tests, config, server pages, and operator docs; fix every mismatch.
- [ ] Validate native GUI resizing and operation on a supported desktop display. Previous Xvfb attempts crashed in `goffi` EGL initialization; no native display was available, and the Incus service lacked `qemu-system-x86_64`.
- [ ] After the remaining PART-by-PART alignment and supported-display GUI verification, commit the completed changes from `main`, push, and verify all provider CI/CD runs pass.
