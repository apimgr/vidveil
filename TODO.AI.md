# Unfinished Work

- [ ] Complete the full current AI.md implementation and documentation audit across every applicable PART, including source, client, configuration, tests, server pages, operator docs, build, and provider workflows. Compare each requirement against the current AI.md and IDEA.md and fix every mismatch; keep AI.md unchanged and log only spec contradictions in /root/Projects/github/apimgr/TODO.API.md.
- [ ] PART 16: use a labeled `type="search"` control on the results page, as AI.md requires at lines 25408–25410 and 25709–25712.
- [ ] PART 16: use the documented result-list grid class and base/sm/md/lg/xl column breakpoints, as AI.md requires at lines 25371–25376.
- [ ] PART 16: use the canonical `.btn-secondary` pagination variant from AI.md lines 25288–25291.
- [ ] PART 17: build Message-ID domains from the application FQDN, as AI.md requires at line 33023.
- [ ] PART 17: render unknown template variables as `n/a` and verify dry runs without event variables, as AI.md requires at line 33448.
- [ ] PART 18: send scheduler activity and history-load warnings only to log files, as AI.md requires at line 34002.
- [ ] Validate native GUI resizing and operation on a supported desktop display. Previous Xvfb attempts crashed in `goffi` EGL initialization; no native display was available, and the Incus service lacked `qemu-system-x86_64`.
- [ ] Commit and push each verified alignment batch, then verify every affected provider workflow; keep the final alignment work open until the full PART-by-PART audit and supported-display GUI verification are complete.
