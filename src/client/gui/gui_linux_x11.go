// SPDX-License-Identifier: MIT
// AI.md PART 32: pure-Go X11 window and event backend.

//go:build linux

package gui

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math/bits"
	"os"
	"strings"

	"github.com/gogpu/gpucontext"
	"github.com/gogpu/ui/app"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/stubbedev/lys-lib/xkb"
)

func hasX11Display() bool { return os.Getenv("DISPLAY") != "" }

func launchX11GUI(cfg *GUIConfig) error {
	conn, err := xgb.NewConn()
	if err != nil {
		return fmt.Errorf("connect to X11: %w", err)
	}
	defer conn.Close()
	setup := xproto.Setup(conn)
	screen := setup.DefaultScreen(conn)
	window := newLinuxWindow(800, 600)
	events := &linuxEvents{}
	uiApp, session, _ := newLinuxUI(cfg, window, events)
	x11Window, err := createX11Window(conn, screen, cfg.BinaryName)
	if err != nil {
		return err
	}
	defer x11Window.close(conn)
	keyState, compose, err := newLinuxKeyState()
	if err != nil {
		return err
	}
	defer keyState.close()
	return runX11EventLoop(conn, setup, screen, x11Window, window, events, uiApp, session, keyState, compose)
}

type x11Window struct {
	id          xproto.Window
	gc          xproto.Gcontext
	wmProtocols xproto.Atom
	wmDelete    xproto.Atom
}

func createX11Window(conn *xgb.Conn, screen *xproto.ScreenInfo, binaryName string) (x11Window, error) {
	window := x11Window{}
	var err error
	if window.id, err = xproto.NewWindowId(conn); err != nil {
		return x11Window{}, fmt.Errorf("allocate X11 window: %w", err)
	}
	if window.gc, err = xproto.NewGcontextId(conn); err != nil {
		return x11Window{}, fmt.Errorf("allocate X11 graphics context: %w", err)
	}
	mask := xproto.EventMaskExposure | xproto.EventMaskStructureNotify | xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion | xproto.EventMaskFocusChange
	if err := xproto.CreateWindowChecked(conn, screen.RootDepth, window.id, screen.Root, 0, 0, 800, 600, 0, xproto.WindowClassInputOutput, screen.RootVisual, xproto.CwBackPixel|xproto.CwEventMask, []uint32{screen.WhitePixel, uint32(mask)}).Check(); err != nil {
		return x11Window{}, fmt.Errorf("create X11 window: %w", err)
	}
	if err := xproto.CreateGCChecked(conn, window.gc, xproto.Drawable(window.id), 0, nil).Check(); err != nil {
		return x11Window{}, fmt.Errorf("create X11 graphics context: %w", err)
	}
	title := binaryName
	if title == "" {
		title = "vidveil-cli"
	}
	if err := setX11Title(conn, window.id, title); err != nil {
		return x11Window{}, err
	}
	window.wmProtocols, err = internX11Atom(conn, "WM_PROTOCOLS")
	if err != nil {
		return x11Window{}, err
	}
	window.wmDelete, err = internX11Atom(conn, "WM_DELETE_WINDOW")
	if err != nil {
		return x11Window{}, err
	}
	if err := xproto.ChangePropertyChecked(conn, xproto.PropModeReplace, window.id, window.wmProtocols, xproto.AtomAtom, 32, 1, atomBytes(window.wmDelete)).Check(); err != nil {
		return x11Window{}, fmt.Errorf("set X11 close protocol: %w", err)
	}
	if err := xproto.MapWindowChecked(conn, window.id).Check(); err != nil {
		return x11Window{}, fmt.Errorf("map X11 window: %w", err)
	}
	return window, nil
}

func (window x11Window) close(conn *xgb.Conn) {
	_ = xproto.FreeGC(conn, window.gc)
	_ = xproto.DestroyWindow(conn, window.id)
}

func runX11EventLoop(conn *xgb.Conn, setup *xproto.SetupInfo, screen *xproto.ScreenInfo, x11Window x11Window, window *linuxWindow, events *linuxEvents, uiApp *app.App, session *guiSession, keyState *linuxKeyState, compose *xkb.ComposeState) error {

	xEvents := make(chan xgb.Event, 64)
	xErrors := make(chan error, 1)
	go func() {
		for {
			ev, err := conn.WaitForEvent()
			if err != nil {
				xErrors <- err
				return
			}
			if ev == nil {
				xErrors <- errors.New("X11 connection closed")
				return
			}
			xEvents <- ev
		}
	}()
	draw := func() error {
		width, height := window.Size()
		if session.updateResponsiveLayout(width, height, 96) {
			uiApp.SetRoot(session.buildCurrentScreen())
		}
		img, err := renderLinuxFrame(uiApp, width, height)
		if err != nil {
			return err
		}
		return putX11Image(conn, setup, screen, x11Window.id, x11Window.gc, img)
	}
	for {
		select {
		case err := <-xErrors:
			return fmt.Errorf("X11 event loop: %w", err)
		case ev := <-xEvents:
			redraw, quit := handleX11Event(ev, x11Window, window, events, keyState, compose)
			if quit {
				return nil
			}
			if redraw {
				if err := draw(); err != nil {
					return err
				}
			}
		case <-window.wake:
			if err := draw(); err != nil {
				return err
			}
		}
	}
}

func setX11Title(conn *xgb.Conn, window xproto.Window, title string) error {
	wmName, err := internX11Atom(conn, "WM_NAME")
	if err != nil {
		return err
	}
	stringAtom, err := internX11Atom(conn, "STRING")
	if err != nil {
		return err
	}
	if err := xproto.ChangePropertyChecked(conn, xproto.PropModeReplace, window, wmName, stringAtom, 8, uint32(len(title)), []byte(title)).Check(); err != nil {
		return fmt.Errorf("set X11 window title: %w", err)
	}
	return nil
}

func internX11Atom(conn *xgb.Conn, name string) (xproto.Atom, error) {
	reply, err := xproto.InternAtom(conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, fmt.Errorf("intern X11 atom %q: %w", name, err)
	}
	return reply.Atom, nil
}

func atomBytes(atom xproto.Atom) []byte {
	data := make([]byte, 4)
	binary.LittleEndian.PutUint32(data, uint32(atom))
	return data
}

func handleX11Event(ev xgb.Event, x11Window x11Window, window *linuxWindow, events *linuxEvents, keyState *linuxKeyState, compose *xkb.ComposeState) (bool, bool) {
	switch ev.(type) {
	case xproto.KeyPressEvent, xproto.KeyReleaseEvent:
		return handleX11KeyboardEvent(ev, events, keyState, compose)
	case xproto.ClientMessageEvent:
		return handleX11CloseEvent(ev, x11Window)
	default:
		return handleX11WindowEvent(ev, window, events)
	}
}

func handleX11WindowEvent(ev xgb.Event, window *linuxWindow, events *linuxEvents) (bool, bool) {
	switch e := ev.(type) {
	case xproto.ExposeEvent:
		return e.Count == 0, false
	case xproto.ConfigureNotifyEvent:
		width, height := int(e.Width), int(e.Height)
		window.resize(width, height)
		if events.resize != nil {
			events.resize(width, height)
		}
		return true, false
	case xproto.FocusInEvent:
		if events.focus != nil {
			events.focus(true)
		}
		return false, false
	case xproto.FocusOutEvent:
		if events.focus != nil {
			events.focus(false)
		}
		return false, false
	case xproto.MotionNotifyEvent:
		if events.mouseMove != nil {
			events.mouseMove(float64(e.EventX), float64(e.EventY))
		}
		return false, false
	case xproto.ButtonPressEvent:
		return handleX11ButtonPress(e, events)
	case xproto.ButtonReleaseEvent:
		if button, ok := linuxMouseButton(e.Detail); ok && events.mouseRelease != nil {
			events.mouseRelease(button, float64(e.EventX), float64(e.EventY))
			return false, false
		}
	}
	return false, false
}

func handleX11ButtonPress(event xproto.ButtonPressEvent, events *linuxEvents) (bool, bool) {
	if event.Detail >= 4 && event.Detail <= 7 {
		if events.scroll != nil {
			dx, dy := 0.0, 0.0
			switch event.Detail {
			case 4:
				dy = -1
			case 5:
				dy = 1
			case 6:
				dx = -1
			case 7:
				dx = 1
			}
			events.scroll(dx, dy)
		}
		return false, false
	}
	if button, ok := linuxMouseButton(event.Detail); ok && events.mousePress != nil {
		events.mousePress(button, float64(event.EventX), float64(event.EventY))
		return true, false
	}
	return false, false
}

func handleX11KeyboardEvent(ev xgb.Event, events *linuxEvents, keyState *linuxKeyState, compose *xkb.ComposeState) (bool, bool) {
	switch e := ev.(type) {
	case xproto.KeyPressEvent:
		keyState.update(uint32(e.Detail), true)
		key, mods, text, composing := keyState.input(uint32(e.Detail), compose)
		if events.keyPress != nil {
			events.keyPress(key, mods)
		}
		if composing {
			if !keyState.wasComposing && events.imeStart != nil {
				events.imeStart()
			}
			keyState.wasComposing = true
			if events.imeUpdate != nil {
				events.imeUpdate(gpucontext.IMEState{Composing: true, CompositionText: text, CursorPos: len(text)})
			}
		} else if text != "" {
			if keyState.wasComposing && events.imeEnd != nil {
				events.imeEnd(text)
			} else if events.textInput != nil {
				events.textInput(text)
			}
			keyState.wasComposing = false
		}
		return true, false
	case xproto.KeyReleaseEvent:
		key, mods, _, _ := keyState.input(uint32(e.Detail), nil)
		if events.keyRelease != nil {
			events.keyRelease(key, mods)
		}
		keyState.update(uint32(e.Detail), false)
		return false, false
	}
	return false, false
}

func handleX11CloseEvent(ev xgb.Event, window x11Window) (bool, bool) {
	message, ok := ev.(xproto.ClientMessageEvent)
	if ok && message.Window == window.id && message.Type == window.wmProtocols {
		if message.Data.Data32[0] == uint32(window.wmDelete) {
			return false, true
		}
	}
	return false, false
}

func linuxMouseButton(button xproto.Button) (gpucontext.MouseButton, bool) {
	switch button {
	case 1:
		return gpucontext.MouseButtonLeft, true
	case 2:
		return gpucontext.MouseButtonMiddle, true
	case 3:
		return gpucontext.MouseButtonRight, true
	case 8:
		return gpucontext.MouseButton4, true
	case 9:
		return gpucontext.MouseButton5, true
	default:
		return 0, false
	}
}

func putX11Image(conn *xgb.Conn, setup *xproto.SetupInfo, screen *xproto.ScreenInfo, window xproto.Window, gc xproto.Gcontext, img *image.RGBA) error {
	visual := findX11Visual(screen, screen.RootDepth, screen.RootVisual)
	if visual == nil {
		return errors.New("X11 root visual not found")
	}
	if setup.ImageByteOrder != xproto.ImageOrderLSBFirst && setup.ImageByteOrder != xproto.ImageOrderMSBFirst {
		return errors.New("X11 server has an unsupported image byte order")
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	if width <= 0 || height <= 0 || width > 65535 || height > 65535 {
		return fmt.Errorf("unsupported X11 image dimensions %dx%d", width, height)
	}
	data := make([]byte, width*height*4)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			offset := img.PixOffset(x, y)
			pixel := channelPixel(img.Pix[offset], visual.RedMask) | channelPixel(img.Pix[offset+1], visual.GreenMask) | channelPixel(img.Pix[offset+2], visual.BlueMask)
			index := (y*width + x) * 4
			if setup.ImageByteOrder == xproto.ImageOrderLSBFirst {
				binary.LittleEndian.PutUint32(data[index:index+4], pixel)
			} else {
				binary.BigEndian.PutUint32(data[index:index+4], pixel)
			}
		}
	}
	maxBytes := int(setup.MaximumRequestLength)*4 - 64
	rowBytes := width * 4
	if maxBytes < rowBytes {
		return fmt.Errorf("X11 maximum request size %d cannot fit an image row of %d bytes", maxBytes, rowBytes)
	}
	rowsPerRequest := maxBytes / rowBytes
	for y := 0; y < height; y += rowsPerRequest {
		rows := min(rowsPerRequest, height-y)
		start := y * rowBytes
		end := start + rows*rowBytes
		if err := xproto.PutImageChecked(conn, xproto.ImageFormatZPixmap, xproto.Drawable(window), gc, uint16(width), uint16(rows), 0, int16(y), 0, screen.RootDepth, data[start:end]).Check(); err != nil {
			return fmt.Errorf("draw X11 image rows %d-%d: %w", y, y+rows, err)
		}
	}
	return nil
}

func findX11Visual(screen *xproto.ScreenInfo, depth byte, visualID xproto.Visualid) *xproto.VisualInfo {
	for _, allowed := range screen.AllowedDepths {
		if allowed.Depth != depth {
			continue
		}
		for i := range allowed.Visuals {
			if allowed.Visuals[i].VisualId == visualID {
				return &allowed.Visuals[i]
			}
		}
	}
	return nil
}

func channelPixel(channel uint8, mask uint32) uint32 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	max := mask >> shift
	return ((uint32(channel)*max + 127) / 255 << shift) & mask
}

func keyFromXKBName(name string, text string) gpucontext.Key {
	if len(text) == 1 {
		r := rune(text[0])
		if r >= 'a' && r <= 'z' {
			return gpucontext.KeyA + gpucontext.Key(r-'a')
		}
		if r >= 'A' && r <= 'Z' {
			return gpucontext.KeyA + gpucontext.Key(r-'A')
		}
		if r >= '0' && r <= '9' {
			return gpucontext.Key0 + gpucontext.Key(r-'0')
		}
	}
	upper := strings.ToUpper(name)
	if len(upper) == 1 && upper[0] >= 'A' && upper[0] <= 'Z' {
		return gpucontext.KeyA + gpucontext.Key(upper[0]-'A')
	}
	keys := map[string]gpucontext.Key{
		"Escape": gpucontext.KeyEscape, "Tab": gpucontext.KeyTab, "ISO_Left_Tab": gpucontext.KeyTab,
		"BackSpace": gpucontext.KeyBackspace, "Return": gpucontext.KeyEnter, "KP_Enter": gpucontext.KeyEnter,
		"space": gpucontext.KeySpace, "Insert": gpucontext.KeyInsert, "Delete": gpucontext.KeyDelete,
		"Home": gpucontext.KeyHome, "End": gpucontext.KeyEnd, "Page_Up": gpucontext.KeyPageUp,
		"Page_Down": gpucontext.KeyPageDown, "Left": gpucontext.KeyLeft, "Right": gpucontext.KeyRight,
		"Up": gpucontext.KeyUp, "Down": gpucontext.KeyDown, "Shift_L": gpucontext.KeyLeftShift,
		"Shift_R": gpucontext.KeyRightShift, "Control_L": gpucontext.KeyLeftControl, "Control_R": gpucontext.KeyRightControl,
		"Alt_L": gpucontext.KeyLeftAlt, "Alt_R": gpucontext.KeyRightAlt, "Super_L": gpucontext.KeyLeftSuper,
		"Super_R": gpucontext.KeyRightSuper, "Caps_Lock": gpucontext.KeyCapsLock,
	}
	return keys[name]
}

func linuxKeyModifiers(state *xkb.State) gpucontext.Modifiers {
	var mods gpucontext.Modifiers
	if state.ModNameIsActive("Shift", xkb.StateModEffective) {
		mods |= gpucontext.ModShift
	}
	if state.ModNameIsActive("Control", xkb.StateModEffective) {
		mods |= gpucontext.ModControl
	}
	if state.ModNameIsActive("Mod1", xkb.StateModEffective) {
		mods |= gpucontext.ModAlt
	}
	if state.ModNameIsActive("Mod4", xkb.StateModEffective) {
		mods |= gpucontext.ModSuper
	}
	if state.ModNameIsActive("Lock", xkb.StateModEffective) {
		mods |= gpucontext.ModCapsLock
	}
	if state.ModNameIsActive("NumLock", xkb.StateModEffective) {
		mods |= gpucontext.ModNumLock
	}
	return mods
}
