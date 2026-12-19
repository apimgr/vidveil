// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI mode — compiled only when -tags gui is provided.
// GUI uses github.com/gogpu/ui (+ github.com/gogpu/gogpu for windowing), a
// pure-Go, zero-CGO GPU-accelerated widget toolkit (goffi dlopens the native
// windowing libs at runtime, no link-time C dependency). One implementation
// covers Linux (X11/Wayland), macOS, and Windows unmodified — there is no
// per-OS launcher file and no runtime.GOOS dispatch. gogpu/gogpu's windowing
// layer does not implement BSD yet, so this file is excluded there in favor
// of gui_unsupported.go (build-tag gated), which falls back to TUI/CLI.

//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import (
	"log"
	"time"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/gogpu/gg"
	_ "github.com/gogpu/gg/gpu"
	"github.com/gogpu/gg/integration/ggcanvas"
	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/render"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"

	"github.com/apimgr/vidveil/src/common/display"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/theme"
)

// GUIConfig holds the configuration passed to the GUI launcher.
type GUIConfig struct {
	ServerURL        string
	Token            string
	APIVersion       string
	Timeout          int
	Retry            int
	RetryDelay       time.Duration
	Version          string
	BinaryName       string
	Language         string
	FirstRun         bool
	CacheDirectory   string
	CacheEnabled     bool
	CacheTTL         time.Duration
	CacheMaxBytes    int64
	SaveLogin        func(serverURL, token string) error
	SaveServer       func(serverURL, token string) error
	SaveOwnerToken   func(token string) error
	SaveSetup        func(serverURL, token string, save, setAsDefault bool) error
	AutostartEnabled func() bool
	SetAutostart     func(bool) error
	CheckUpdate      func() (string, error)
	ApplyUpdate      func() error
}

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

func configureGUISession(cfg *GUIConfig, uiApp *app.App, m3 *material3.Theme) *guiSession {
	if cfg.Language == "" {
		cfg.Language = i18n.DefaultLocale
	}
	session := &guiSession{
		cfg:                    cfg,
		app:                    uiApp,
		theme:                  m3,
		api:                    api.NewAPIClient(cfg.ServerURL, cfg.Token, cfg.Timeout, cfg.APIVersion),
		layout:                 calculateGUILayout(800, 600, 96),
		responsiveLayoutLoaded: true,
	}
	session.api.SetRetryPolicy(cfg.Retry, cfg.RetryDelay)
	session.api.SetLanguage(cfg.Language)
	if cfg.CacheEnabled {
		session.api.SetResponseCache(cfg.CacheDirectory, cfg.CacheTTL, cfg.CacheMaxBytes)
	}
	session.api.SetOwnerTokenSaver(cfg.SaveOwnerToken)
	if cfg.FirstRun {
		session.screen = "setup"
		session.values = make(map[string]string)
		uiApp.SetRoot(session.buildCommandScreen())
	} else {
		uiApp.SetRoot(session.buildMainWindow())
	}
	return session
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

// buildMaterial3Theme selects the toolkit's standard Material 3 seed using the
// system light/dark preference; native GUI colors do not use the app palette.
func buildMaterial3Theme() *material3.Theme {
	const material3DefaultSeed uint32 = 0x6750A4
	seed := widget.Hex(material3DefaultSeed)
	if theme.DetectSystemDark() {
		return material3.NewDark(seed)
	}
	return material3.New(seed)
}
