// SPDX-License-Identifier: MIT
// AI.md PART 32: pure-Go XKB and compose input for Linux.

//go:build linux

package gui

import (
	"fmt"
	"os"

	"github.com/gogpu/gpucontext"
	"github.com/stubbedev/lys-lib/xkb"
	xkbX11 "github.com/stubbedev/lys-lib/xkb/x11"
)

type linuxKeyState struct {
	state        *xkb.State
	closeFn      func()
	wasComposing bool
}

func newLinuxKeyState() (*linuxKeyState, *xkb.ComposeState, error) {
	ctx := xkb.NewContext(os.Getenv)
	conn, err := xkbX11.Dial(os.Getenv("DISPLAY"), os.Getenv)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the X11 keyboard map: %w", err)
	}
	server, err := xkb.SetupX11(conn, xkb.X11MinMajorVersion, xkb.X11MinMinorVersion)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("enable XKB on X11: %w", err)
	}
	deviceID, err := server.CoreKeyboardDeviceID()
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("find the X11 core keyboard: %w", err)
	}
	keymap, err := server.NewKeymapFromDevice(ctx, deviceID)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("load the X11 server keymap: %w", err)
	}
	state, err := server.NewStateFromDevice(keymap, deviceID)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("load the X11 keyboard state: %w", err)
	}
	keyState := &linuxKeyState{state: state, closeFn: func() { _ = conn.Close() }}
	var compose *xkb.ComposeState
	locale := os.Getenv("LC_ALL")
	if locale == "" {
		locale = os.Getenv("LC_CTYPE")
	}
	if locale == "" {
		locale = os.Getenv("LANG")
	}
	if table, err := ctx.NewComposeTableFromLocale(locale); err == nil {
		compose = table.NewState()
	}
	return keyState, compose, nil
}

func (s *linuxKeyState) update(code uint32, pressed bool) {
	keyState := xkb.KeyReleased
	if pressed {
		keyState = xkb.KeyPressed
	}
	s.state.UpdateKey(xkb.Keycode(code), keyState)
}

func (s *linuxKeyState) input(code uint32, compose *xkb.ComposeState) (gpucontext.Key, gpucontext.Modifiers, string, bool) {
	keycode := xkb.Keycode(code)
	sym := s.state.KeyGetOneSym(keycode)
	text := s.state.KeyGetUTF8(keycode)
	composing := false
	if compose != nil && sym != xkb.KeyNoSymbol {
		compose.Feed(sym)
		switch compose.Status() {
		case xkb.ComposeComposing:
			text = ""
			composing = true
		case xkb.ComposeComposed:
			text = compose.UTF8()
			compose.Reset()
		case xkb.ComposeCancelled:
			compose.Reset()
		}
	}
	return keyFromXKBName(xkb.KeysymGetName(sym), text), linuxKeyModifiers(s.state), text, composing
}

func (s *linuxKeyState) close() {
	if s.closeFn != nil {
		s.closeFn()
	}
}
