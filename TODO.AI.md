# Unfinished Work

- [ ] Validate native GUI resizing and operation on a supported desktop display, fix any failures, run the required gates, commit and push any resulting changes, and verify their provider workflows. This environment has no native display; prior Xvfb attempts crashed in `goffi` EGL initialization, and the Incus service lacks `qemu-system-x86_64`.
