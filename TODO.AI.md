# Unfinished Work

- [ ] Validate native GUI resizing and operation on a supported desktop display, fix any failures, run the required gates, commit and push any resulting changes, and verify their provider workflows. This environment has no native display; prior Xvfb attempts crashed in `goffi` EGL initialization, and the Incus service lacks `qemu-system-x86_64`.
- [ ] Replace the secret-backed remote database setup in `tests/database_compatibility.sh` and the scheduled provider workflows with disposable local database services that require no user, project, or service credentials; then validate the quarterly compatibility checks.
