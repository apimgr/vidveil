// SPDX-License-Identifier: MIT
// AI.md PART 32: Windows and macOS GUI backend.

//go:build windows || darwin

package gui

import (
	"log"

	"github.com/gogpu/gg"
	_ "github.com/gogpu/gg/gpu"
	"github.com/gogpu/gg/integration/ggcanvas"
	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/render"

	"github.com/apimgr/vidveil/src/common/display"
)

// IsGUIAvailable reports whether a native GUI can be launched in the current environment.
// Remote sessions (SSH/Mosh) never have GUI even when DISPLAY is set.
func IsGUIAvailable() bool {
	env := display.DetectDisplayEnv()
	return env.HasDisplay && !env.IsSSH && !env.IsMosh
}

// Launch opens the gogpu/ui window. gogpu/ui is pure Go, zero CGO (via
// goffi's runtime dlopen) and cross-platform — the same code runs unmodified
// on Linux (X11/Wayland), macOS, and Windows. BSD has no backend yet, so
// IsGUIAvailable/caps.GUISupported must already be false there and this
// function must never be reached on freebsd/netbsd/openbsd.
func Launch(cfg *GUIConfig) error {
	title := cfg.BinaryName
	if title == "" {
		title = "vidveil-cli"
	}

	gogpuApp := gogpu.NewApp(gogpu.DefaultConfig().
		WithTitle(title).
		WithSize(800, 600))
	dpi := 96 * gogpuApp.ScaleFactor()
	initialLayout := calculateGUILayout(800, 600, dpi)
	gogpuApp.SetMinSize(initialLayout.MinWidth, initialLayout.MinHeight)

	m3 := buildMaterial3Theme()

	uiApp := app.New(
		app.WithTheme(m3.AsTheme()),
		app.WithWindowProvider(gogpuApp),
		app.WithPlatformProvider(gogpuApp),
		app.WithEventSource(gogpuApp.EventSource()),
	)
	session := configureGUISession(cfg, uiApp, m3)
	var canvas *ggcanvas.Canvas
	gogpuApp.OnDraw(func(dc *gogpu.Context) {
		if session.updateResponsiveLayout(dc.FramebufferWidth(), dc.FramebufferHeight(), 96*gogpuApp.ScaleFactor()) {
			uiApp.SetRoot(session.buildCurrentScreen())
		}
		drawGUIFrame(dc, &canvas, gogpuApp, uiApp)
	})
	return gogpuApp.Run()
}

func drawGUIFrame(dc *gogpu.Context, canvas **ggcanvas.Canvas, gogpuApp *gogpu.App, uiApp *app.App) {
	width, height := dc.Width(), dc.Height()
	if width <= 0 || height <= 0 || !ensureGUICanvas(canvas, gogpuApp, width, height) {
		return
	}
	uiApp.Frame()
	canvasWidth, canvasHeight := resizeGUICanvas(*canvas, width, height)
	// dc.SurfaceView() returns the concrete *wgpu.TextureView; ggcanvas
	// wants the gpucontext-opaque handle, which the RenderTarget adapter
	// provides directly (see gogpu.ContextRenderTarget.SurfaceView).
	surfaceView := dc.RenderTarget().SurfaceView()
	surfaceWidth, surfaceHeight := dc.SurfaceSize()
	(*canvas).Draw(func(cc *gg.Context) {
		background := uiApp.Theme().Colors.Background
		red, green, blue, alpha := background.RGBA8()
		cc.SetRGBA(float64(red)/255, float64(green)/255, float64(blue)/255, float64(alpha)/255)
		cc.DrawRectangle(0, 0, float64(canvasWidth), float64(canvasHeight))
		cc.Fill()
		uiApp.Window().DrawTo(render.NewCanvas(cc, canvasWidth, canvasHeight))
	})
	if err := (*canvas).RenderDirect(surfaceView, surfaceWidth, surfaceHeight); err != nil {
		log.Printf("render: %v", err)
	}
}

func ensureGUICanvas(canvas **ggcanvas.Canvas, gogpuApp *gogpu.App, width, height int) bool {
	if *canvas != nil {
		return true
	}
	provider := gogpuApp.GPUContextProvider()
	if provider == nil {
		return false
	}
	var err error
	*canvas, err = ggcanvas.New(provider, width, height)
	if err != nil {
		log.Printf("ggcanvas: %v", err)
		return false
	}
	return true
}

func resizeGUICanvas(canvas *ggcanvas.Canvas, width, height int) (int, int) {
	canvasWidth, canvasHeight := canvas.Size()
	if canvasWidth == width && canvasHeight == height {
		return canvasWidth, canvasHeight
	}
	if err := canvas.Resize(width, height); err != nil {
		log.Printf("resize: %v", err)
	}
	return width, height
}
