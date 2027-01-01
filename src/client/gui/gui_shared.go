// SPDX-License-Identifier: MIT
// AI.md PART 32: shared native GUI session and theme.

package gui

import (
	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"
)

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

// buildMaterial3Theme follows the system appearance using the toolkit seed.
func buildMaterial3Theme() *material3.Theme {
	const material3DefaultSeed uint32 = 0x6750A4
	seed := widget.Hex(material3DefaultSeed)
	if theme.DetectSystemDark() {
		return material3.NewDark(seed)
	}
	return material3.New(seed)
}
