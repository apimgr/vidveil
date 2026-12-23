# Unfinished Work

- [ ] Complete the full current AI.md implementation and documentation audit across every applicable PART, including source, client, configuration, tests, server pages, operator docs, build, and provider workflows. Compare each requirement against the current AI.md and IDEA.md and fix every mismatch; keep AI.md unchanged and log only spec contradictions in /root/Projects/github/apimgr/TODO.API.md.
- [ ] Validate native GUI resizing and operation on a supported desktop display. Previous Xvfb attempts crashed in `goffi` EGL initialization; no native display was available, and the Incus service lacked `qemu-system-x86_64`.
- [ ] After the remaining PART-by-PART alignment and supported-display GUI verification, create a fresh commit from `main`, push, and verify every affected provider workflow.
