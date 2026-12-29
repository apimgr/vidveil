# Unfinished Work

- [ ] Validate native GUI resizing and operation on a supported desktop display, fix any failures, run the required gates, commit and push any resulting changes, and verify their provider workflows. This environment has no native display; prior Xvfb attempts crashed in `goffi` EGL initialization, and the Incus service lacks `qemu-system-x86_64`.
- [ ] Run `tests/database_compatibility.sh` against its disposable local database containers, fix any failures, verify the scheduled provider workflows, and commit the implementation only after the required checks pass.
