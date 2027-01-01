// SPDX-License-Identifier: MIT
// AI.md PART 32: pure-Go Wayland window and event backend.

//go:build linux

package gui

import (
	"errors"
	"fmt"
	"image"
	"os"
	"strings"

	"github.com/gogpu/gpucontext"
	"github.com/gogpu/ui/app"
	"github.com/rajveermalviya/go-wayland/wayland/client"
	xdgShell "github.com/rajveermalviya/go-wayland/wayland/stable/xdg-shell"
	"github.com/stubbedev/lys-lib/xkb"
	"golang.org/x/sys/unix"
)

func hasWaylandDisplay() bool {
	return os.Getenv("WAYLAND_DISPLAY") != "" && os.Getenv("XDG_RUNTIME_DIR") != ""
}

type linuxWayland struct {
	window       *linuxWindow
	events       *linuxEvents
	uiApp        *app.App
	session      *guiSession
	display      *client.Display
	registry     *client.Registry
	shm          *client.Shm
	compositor   *client.Compositor
	wmBase       *xdgShell.WmBase
	seat         *client.Seat
	surface      *client.Surface
	xdgSurface   *xdgShell.Surface
	toplevel     *xdgShell.Toplevel
	keyboard     *client.Keyboard
	pointer      *client.Pointer
	keyState     *linuxKeyState
	compose      *xkb.ComposeState
	pointerX     float64
	pointerY     float64
	configured   bool
	closed       bool
	lastIMEText  string
	wasComposing bool
}

func launchWaylandGUI(cfg *GUIConfig) error {
	display, err := client.Connect("")
	if err != nil {
		return fmt.Errorf("connect to Wayland: %w", err)
	}
	window := newLinuxWindow(800, 600)
	events := &linuxEvents{}
	uiApp, session, _ := newLinuxUI(cfg, window, events)
	app := &linuxWayland{display: display, window: window, events: events, uiApp: uiApp, session: session}
	defer app.cleanup()
	display.SetErrorHandler(func(e client.DisplayErrorEvent) {
		app.closed = true
		_ = e
	})
	registry, err := display.GetRegistry()
	if err != nil {
		return fmt.Errorf("get Wayland registry: %w", err)
	}
	app.registry = registry
	registry.SetGlobalHandler(app.handleGlobal)
	if err := app.roundTrip(); err != nil {
		return err
	}
	if err := app.roundTrip(); err != nil {
		return err
	}
	if app.compositor == nil || app.shm == nil || app.wmBase == nil {
		return errors.New("wayland compositor is missing compositor, shared memory, or xdg-shell support")
	}
	if err := app.createWindow(cfg); err != nil {
		return err
	}
	for !app.closed {
		if err := display.Context().Dispatch(); err != nil {
			return fmt.Errorf("wayland event loop: %w", err)
		}
	}
	return nil
}

func (w *linuxWayland) handleGlobal(e client.RegistryGlobalEvent) {
	switch e.Interface {
	case "wl_compositor":
		proxy := client.NewCompositor(w.display.Context())
		if err := w.registry.Bind(e.Name, e.Interface, e.Version, proxy); err == nil {
			w.compositor = proxy
		}
	case "wl_shm":
		proxy := client.NewShm(w.display.Context())
		if err := w.registry.Bind(e.Name, e.Interface, e.Version, proxy); err == nil {
			w.shm = proxy
		}
	case "xdg_wm_base":
		proxy := xdgShell.NewWmBase(w.display.Context())
		if err := w.registry.Bind(e.Name, e.Interface, e.Version, proxy); err == nil {
			w.wmBase = proxy
			proxy.SetPingHandler(func(event xdgShell.WmBasePingEvent) { _ = proxy.Pong(event.Serial) })
		}
	case "wl_seat":
		proxy := client.NewSeat(w.display.Context())
		if err := w.registry.Bind(e.Name, e.Interface, e.Version, proxy); err == nil {
			w.seat = proxy
			proxy.SetCapabilitiesHandler(w.handleSeatCapabilities)
		}
	}
}

func (w *linuxWayland) createWindow(cfg *GUIConfig) error {
	surface, err := w.compositor.CreateSurface()
	if err != nil {
		return fmt.Errorf("create Wayland surface: %w", err)
	}
	w.surface = surface
	xdgSurface, err := w.wmBase.GetXdgSurface(surface)
	if err != nil {
		return fmt.Errorf("create xdg surface: %w", err)
	}
	w.xdgSurface = xdgSurface
	xdgSurface.SetConfigureHandler(w.handleSurfaceConfigure)
	toplevel, err := xdgSurface.GetToplevel()
	if err != nil {
		return fmt.Errorf("create Wayland toplevel: %w", err)
	}
	w.toplevel = toplevel
	toplevel.SetConfigureHandler(w.handleToplevelConfigure)
	toplevel.SetCloseHandler(func(xdgShell.ToplevelCloseEvent) { w.closed = true })
	title := cfg.BinaryName
	if title == "" {
		title = "vidveil-cli"
	}
	if err := toplevel.SetTitle(title); err != nil {
		return fmt.Errorf("set Wayland title: %w", err)
	}
	if err := toplevel.SetAppId("vidveil-cli"); err != nil {
		return fmt.Errorf("set Wayland app id: %w", err)
	}
	if err := surface.Commit(); err != nil {
		return fmt.Errorf("commit initial Wayland surface: %w", err)
	}
	return nil
}

func (w *linuxWayland) handleSurfaceConfigure(e xdgShell.SurfaceConfigureEvent) {
	if err := w.xdgSurface.AckConfigure(e.Serial); err != nil {
		w.closed = true
		return
	}
	w.configured = true
	if err := w.drawFrame(); err != nil {
		w.closed = true
	}
}

func (w *linuxWayland) handleToplevelConfigure(e xdgShell.ToplevelConfigureEvent) {
	if e.Width > 0 && e.Height > 0 {
		width, height := int(e.Width), int(e.Height)
		w.window.resize(width, height)
		if w.events.resize != nil {
			w.events.resize(width, height)
		}
	}
}

func (w *linuxWayland) drawFrame() error {
	if !w.configured || w.closed {
		return nil
	}
	width, height := w.window.Size()
	if w.session.updateResponsiveLayout(width, height, 96) {
		w.uiApp.SetRoot(w.session.buildCurrentScreen())
	}
	img, err := renderLinuxFrame(w.uiApp, width, height)
	if err != nil {
		return err
	}
	buffer, release, err := w.makeBuffer(img)
	if err != nil {
		return err
	}
	buffer.SetReleaseHandler(func(client.BufferReleaseEvent) {
		_ = buffer.Destroy()
		_ = release()
	})
	frame, err := w.surface.Frame()
	if err != nil {
		_ = buffer.Destroy()
		_ = release()
		return fmt.Errorf("request Wayland frame callback: %w", err)
	}
	frame.SetDoneHandler(func(event client.CallbackDoneEvent) {
		_ = frame.Destroy()
		if err := w.drawFrame(); err != nil {
			w.closed = true
		}
		_ = event
	})
	if err := w.surface.Attach(buffer, 0, 0); err != nil {
		return fmt.Errorf("attach Wayland buffer: %w", err)
	}
	if err := w.surface.Damage(0, 0, int32(width), int32(height)); err != nil {
		return fmt.Errorf("damage Wayland surface: %w", err)
	}
	if err := w.surface.Commit(); err != nil {
		return fmt.Errorf("commit Wayland surface: %w", err)
	}
	return nil
}

func (w *linuxWayland) makeBuffer(img *image.RGBA) (*client.Buffer, func() error, error) {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	stride := width * 4
	size := stride * height
	fd, err := unix.MemfdCreate("vidveil-gui", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, nil, fmt.Errorf("create Wayland shared-memory file descriptor: %w", err)
	}
	file := os.NewFile(uintptr(fd), "vidveil-gui")
	if err := file.Truncate(int64(size)); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("size Wayland shared-memory file: %w", err)
	}
	mapped, err := unix.Mmap(int(file.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("map Wayland shared memory: %w", err)
	}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			source := img.PixOffset(x, y)
			dest := (y*width + x) * 4
			mapped[dest] = img.Pix[source+2]
			mapped[dest+1] = img.Pix[source+1]
			mapped[dest+2] = img.Pix[source]
			mapped[dest+3] = img.Pix[source+3]
		}
	}
	pool, err := w.shm.CreatePool(int(file.Fd()), int32(size))
	_ = file.Close()
	if err != nil {
		_ = unix.Munmap(mapped)
		return nil, nil, fmt.Errorf("create Wayland shared-memory pool: %w", err)
	}
	buffer, err := pool.CreateBuffer(0, int32(width), int32(height), int32(stride), uint32(client.ShmFormatArgb8888))
	_ = pool.Destroy()
	if err != nil {
		_ = unix.Munmap(mapped)
		return nil, nil, fmt.Errorf("create Wayland shared-memory buffer: %w", err)
	}
	return buffer, func() error { return unix.Munmap(mapped) }, nil
}

func (w *linuxWayland) handleSeatCapabilities(e client.SeatCapabilitiesEvent) {
	capabilities := client.SeatCapability(e.Capabilities)
	if capabilities&client.SeatCapabilityKeyboard != 0 && w.keyboard == nil {
		keyboard, err := w.seat.GetKeyboard()
		if err == nil {
			w.keyboard = keyboard
			keyboard.SetKeymapHandler(w.handleKeymap)
			keyboard.SetKeyHandler(w.handleKey)
			keyboard.SetModifiersHandler(w.handleModifiers)
			keyboard.SetLeaveHandler(func(client.KeyboardLeaveEvent) {
				if w.events.focus != nil {
					w.events.focus(false)
				}
			})
			keyboard.SetEnterHandler(func(client.KeyboardEnterEvent) {
				if w.events.focus != nil {
					w.events.focus(true)
				}
			})
		}
	} else if capabilities&client.SeatCapabilityKeyboard == 0 && w.keyboard != nil {
		_ = w.keyboard.Release()
		w.keyboard = nil
	}
	if capabilities&client.SeatCapabilityPointer != 0 && w.pointer == nil {
		pointer, err := w.seat.GetPointer()
		if err == nil {
			w.pointer = pointer
			pointer.SetEnterHandler(w.handlePointerEnter)
			pointer.SetMotionHandler(w.handlePointerMotion)
			pointer.SetButtonHandler(w.handlePointerButton)
			pointer.SetAxisHandler(w.handlePointerAxis)
			pointer.SetLeaveHandler(func(client.PointerLeaveEvent) {
				if w.events.focus != nil {
					w.events.focus(false)
				}
			})
		}
	} else if capabilities&client.SeatCapabilityPointer == 0 && w.pointer != nil {
		_ = w.pointer.Release()
		w.pointer = nil
	}
}

func (w *linuxWayland) handleKeymap(e client.KeyboardKeymapEvent) {
	defer unix.Close(e.Fd)
	if client.KeyboardKeymapFormat(e.Format) != client.KeyboardKeymapFormatXkbV1 || e.Size == 0 {
		w.keyState = nil
		return
	}
	data, err := unix.Mmap(e.Fd, 0, int(e.Size), unix.PROT_READ, unix.MAP_PRIVATE)
	if err != nil {
		w.keyState = nil
		return
	}
	keymapText := append([]byte(nil), data...)
	_ = unix.Munmap(data)
	if nul := strings.IndexByte(string(keymapText), 0); nul >= 0 {
		keymapText = keymapText[:nul]
	}
	ctx := xkb.NewContext(os.Getenv)
	keymap, err := ctx.NewKeymapFromString(keymapText)
	if err != nil {
		w.keyState = nil
		return
	}
	w.keyState = &linuxKeyState{state: keymap.NewState()}
	locale := os.Getenv("LC_ALL")
	if locale == "" {
		locale = os.Getenv("LC_CTYPE")
	}
	if locale == "" {
		locale = os.Getenv("LANG")
	}
	if table, err := ctx.NewComposeTableFromLocale(locale); err == nil {
		w.compose = table.NewState()
	}
}

func (w *linuxWayland) handleModifiers(e client.KeyboardModifiersEvent) {
	if w.keyState == nil {
		return
	}
	w.keyState.state.UpdateMask(xkb.ModMask(e.ModsDepressed), xkb.ModMask(e.ModsLatched), xkb.ModMask(e.ModsLocked), e.Group, 0, 0)
}

func (w *linuxWayland) handleKey(e client.KeyboardKeyEvent) {
	if w.keyState == nil {
		return
	}
	pressed := client.KeyboardKeyState(e.State) == client.KeyboardKeyStatePressed
	code := e.Key + 8
	if pressed {
		w.keyState.update(code, true)
	}
	compose := w.compose
	if !pressed {
		compose = nil
	}
	key, mods, text, composing := w.keyState.input(code, compose)
	if pressed {
		if w.events.keyPress != nil {
			w.events.keyPress(key, mods)
		}
		if composing {
			if !w.wasComposing && w.events.imeStart != nil {
				w.events.imeStart()
			}
			w.wasComposing = true
			w.lastIMEText = text
			if w.events.imeUpdate != nil {
				w.events.imeUpdate(gpucontext.IMEState{Composing: true, CompositionText: text, CursorPos: len(text)})
			}
		} else if text != "" {
			if w.wasComposing && w.events.imeEnd != nil {
				w.events.imeEnd(text)
			} else if w.events.textInput != nil {
				w.events.textInput(text)
			}
			w.lastIMEText = ""
			w.wasComposing = false
		}
	} else {
		if w.events.keyRelease != nil {
			w.events.keyRelease(key, mods)
		}
		w.keyState.update(code, false)
	}
}

func (w *linuxWayland) handlePointerEnter(e client.PointerEnterEvent) {
	w.pointerX, w.pointerY = e.SurfaceX, e.SurfaceY
	if w.events.focus != nil {
		w.events.focus(true)
	}
}

func (w *linuxWayland) handlePointerMotion(e client.PointerMotionEvent) {
	w.pointerX, w.pointerY = e.SurfaceX, e.SurfaceY
	if w.events.mouseMove != nil {
		w.events.mouseMove(w.pointerX, w.pointerY)
	}
}

func (w *linuxWayland) handlePointerButton(e client.PointerButtonEvent) {
	var button gpucontext.MouseButton
	var ok bool
	switch e.Button {
	case 0x110:
		button, ok = gpucontext.MouseButtonLeft, true
	case 0x111:
		button, ok = gpucontext.MouseButtonRight, true
	case 0x112:
		button, ok = gpucontext.MouseButtonMiddle, true
	case 0x113:
		button, ok = gpucontext.MouseButton4, true
	case 0x114:
		button, ok = gpucontext.MouseButton5, true
	}
	if !ok {
		return
	}
	if client.PointerButtonState(e.State) == client.PointerButtonStatePressed {
		if w.events.mousePress != nil {
			w.events.mousePress(button, w.pointerX, w.pointerY)
		}
	} else if w.events.mouseRelease != nil {
		w.events.mouseRelease(button, w.pointerX, w.pointerY)
	}
}

func (w *linuxWayland) handlePointerAxis(e client.PointerAxisEvent) {
	if w.events.scroll == nil {
		return
	}
	dx, dy := 0.0, 0.0
	if client.PointerAxis(e.Axis) == client.PointerAxisVerticalScroll {
		dy = e.Value / 10
	} else {
		dx = e.Value / 10
	}
	w.events.scroll(dx, dy)
}

func (w *linuxWayland) roundTrip() error {
	callback, err := w.display.Sync()
	if err != nil {
		return fmt.Errorf("sync Wayland display: %w", err)
	}
	done := false
	callback.SetDoneHandler(func(client.CallbackDoneEvent) { done = true })
	for !done {
		if err := w.display.Context().Dispatch(); err != nil {
			return fmt.Errorf("dispatch Wayland setup event: %w", err)
		}
	}
	return callback.Destroy()
}

func (w *linuxWayland) cleanup() {
	if w.pointer != nil {
		_ = w.pointer.Release()
	}
	if w.keyboard != nil {
		_ = w.keyboard.Release()
	}
	if w.toplevel != nil {
		_ = w.toplevel.Destroy()
	}
	if w.xdgSurface != nil {
		_ = w.xdgSurface.Destroy()
	}
	if w.surface != nil {
		_ = w.surface.Destroy()
	}
	if w.seat != nil {
		_ = w.seat.Release()
	}
	if w.wmBase != nil {
		_ = w.wmBase.Destroy()
	}
	if w.shm != nil {
		_ = w.shm.Destroy()
	}
	if w.compositor != nil {
		_ = w.compositor.Destroy()
	}
	if w.registry != nil {
		_ = w.registry.Destroy()
	}
	if w.display != nil {
		_ = w.display.Destroy()
		_ = w.display.Context().Close()
	}
}
