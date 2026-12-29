# Unfinished Work

- [ ] Validate native GUI resizing and operation on a supported local desktop display, then fix and verify any failures. The available `DISPLAY=localhost:10.0` is SSH-forwarded, and PART 32 requires remote sessions to use TUI; prior Xvfb attempts crashed in `goffi` EGL initialization, and the Incus service lacks `qemu-system-x86_64`.
