// SPDX-License-Identifier: MIT
// AI.md PART 32: Linux GUI selection and CPU rendering.

//go:build linux

package gui

import (
	"errors"
	"image"
	"image/draw"
	"sync"

	"github.com/apimgr/vidveil/src/common/display"
	"github.com/gogpu/gg"
	"github.com/gogpu/gpucontext"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/render"
	"github.com/gogpu/ui/theme/material3"
)

type linuxWindow struct {
	mu     sync.RWMutex
	width  int
	height int
	wake   chan struct{}
}

func newLinuxWindow(width, height int) *linuxWindow {
	return &linuxWindow{width: width, height: height, wake: make(chan struct{}, 1)}
}

func (w *linuxWindow) Size() (int, int) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.width, w.height
}

func (w *linuxWindow) ScaleFactor() float64 { return 1 }

func (w *linuxWindow) RequestRedraw() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *linuxWindow) resize(width, height int) {
	if width < 1 || height < 1 {
		return
	}
	w.mu.Lock()
	w.width, w.height = width, height
	w.mu.Unlock()
	w.RequestRedraw()
}

type linuxEvents struct {
	keyPress     func(gpucontext.Key, gpucontext.Modifiers)
	keyRelease   func(gpucontext.Key, gpucontext.Modifiers)
	textInput    func(string)
	mouseMove    func(float64, float64)
	mousePress   func(gpucontext.MouseButton, float64, float64)
	mouseRelease func(gpucontext.MouseButton, float64, float64)
	scroll       func(float64, float64)
	resize       func(int, int)
	focus        func(bool)
	imeStart     func()
	imeUpdate    func(gpucontext.IMEState)
	imeEnd       func(string)
}

func (e *linuxEvents) OnKeyPress(fn func(gpucontext.Key, gpucontext.Modifiers)) { e.keyPress = fn }
func (e *linuxEvents) OnKeyRelease(fn func(gpucontext.Key, gpucontext.Modifiers)) {
	e.keyRelease = fn
}
func (e *linuxEvents) OnTextInput(fn func(string))           { e.textInput = fn }
func (e *linuxEvents) OnMouseMove(fn func(float64, float64)) { e.mouseMove = fn }
func (e *linuxEvents) OnMousePress(fn func(gpucontext.MouseButton, float64, float64)) {
	e.mousePress = fn
}
func (e *linuxEvents) OnMouseRelease(fn func(gpucontext.MouseButton, float64, float64)) {
	e.mouseRelease = fn
}
func (e *linuxEvents) OnScroll(fn func(float64, float64))                  { e.scroll = fn }
func (e *linuxEvents) OnResize(fn func(int, int))                          { e.resize = fn }
func (e *linuxEvents) OnFocus(fn func(bool))                               { e.focus = fn }
func (e *linuxEvents) OnIMECompositionStart(fn func())                     { e.imeStart = fn }
func (e *linuxEvents) OnIMECompositionUpdate(fn func(gpucontext.IMEState)) { e.imeUpdate = fn }
func (e *linuxEvents) OnIMECompositionEnd(fn func(string))                 { e.imeEnd = fn }

func newLinuxUI(cfg *GUIConfig, window *linuxWindow, events *linuxEvents) (*app.App, *guiSession, *material3.Theme) {
	m3 := buildMaterial3Theme()
	uiApp := app.New(
		app.WithTheme(m3.AsTheme()),
		app.WithWindowProvider(window),
		app.WithEventSource(events),
	)
	session := configureGUISession(cfg, uiApp, m3)
	return uiApp, session, m3
}

func renderLinuxFrame(uiApp *app.App, width, height int) (*image.RGBA, error) {
	if width < 1 || height < 1 {
		return nil, errors.New("GUI window has invalid dimensions")
	}
	ctx := gg.NewContext(width, height)
	defer ctx.Close()
	background := uiApp.Theme().Colors.Background
	r, g, b, a := background.RGBA8()
	ctx.SetRGBA(float64(r)/255, float64(g)/255, float64(b)/255, float64(a)/255)
	ctx.DrawRectangle(0, 0, float64(width), float64(height))
	ctx.Fill()
	uiApp.Frame()
	uiApp.Window().DrawTo(render.NewCanvas(ctx, width, height))
	img := ctx.Image()
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba, nil
	}
	rgba := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
	return rgba, nil
}

// IsGUIAvailable reports whether a local Linux display is available.
func IsGUIAvailable() bool {
	env := display.DetectDisplayEnv()
	return env.HasDisplay && !env.IsSSH && !env.IsMosh
}

// Launch opens the Linux GUI through Wayland or X11 using CPU rendering.
func Launch(cfg *GUIConfig) error {
	if cfg == nil {
		cfg = &GUIConfig{}
	}
	if !IsGUIAvailable() {
		return errors.New("GUI is unavailable without a local X11 or Wayland display")
	}
	var waylandErr error
	if hasWaylandDisplay() {
		waylandErr = launchWaylandGUI(cfg)
		if waylandErr == nil {
			return nil
		}
	}
	if hasX11Display() {
		if err := launchX11GUI(cfg); err == nil {
			return nil
		} else if waylandErr != nil {
			return errors.Join(waylandErr, err)
		} else {
			return err
		}
	}
	if waylandErr != nil {
		return waylandErr
	}
	return errors.New("GUI is unavailable without a local X11 or Wayland display")
}
