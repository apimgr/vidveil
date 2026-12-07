// SPDX-License-Identifier: MIT
// Package banner maps server startup details onto the shared banner renderer.
package banner

import (
	"strings"

	common "github.com/apimgr/vidveil/src/common/banner"
	"github.com/apimgr/vidveil/src/common/i18n"
)

// ServerBannerInfo contains the resolved values shown in the server startup banner.
type ServerBannerInfo struct {
	AppName         string
	Version         string
	AppMode         string
	StartupDatetime string
	URLs            []string
	OnionURL        string
	I2PURL          string
	SMTPAddress     string
	AdminToken      string
	Lang            string
}

func serverBanner(info ServerBannerInfo) common.Banner {
	translate := func(key string) string { return i18n.Translate(info.Lang, key) }
	modeIcon := "🔒"
	if strings.HasPrefix(info.AppMode, "development") || strings.HasPrefix(info.AppMode, "debug") {
		modeIcon = "🔧"
	}
	banner := common.Banner{Micro: info.AppName}
	banner.Groups = append(banner.Groups,
		[]common.Line{{Plain: info.AppName + " · " + info.Version, Fancy: "🚀 " + info.AppName + " · 📦 " + info.Version}},
		[]common.Line{{Icon: modeIcon, Plain: translate("cli.running_in_mode_label") + ": " + info.AppMode}},
	)
	var overlays []common.Line
	for _, overlay := range []struct {
		icon  string
		key   string
		value string
	}{
		{icon: "🧅", key: "cli.banner_onion_label", value: info.OnionURL},
		{icon: "🔗", key: "cli.banner_i2p_label", value: info.I2PURL},
		{icon: "📧", key: "cli.banner_smtp_label", value: info.SMTPAddress},
	} {
		if overlay.value != "" {
			overlays = append(overlays, common.Line{Icon: overlay.icon, Plain: translate(overlay.key) + ": " + overlay.value})
		}
	}
	if len(overlays) > 0 {
		banner.Groups = append(banner.Groups, overlays)
	}
	var listening []common.Line
	for _, url := range info.URLs {
		listening = append(listening, common.Line{Icon: "📡", Plain: translate("cli.banner_listening_label") + " " + url})
	}
	listening = append(listening, common.Line{Icon: "✅", Plain: translate("cli.banner_started_label") + " " + info.StartupDatetime})
	banner.Groups = append(banner.Groups, listening)
	if len(info.URLs) > 0 {
		banner.Micro += " " + info.URLs[0]
	}
	if info.AdminToken != "" {
		banner.After = append(banner.After, translate("cli.banner_admin_token_label")+": "+info.AdminToken)
	}
	return banner
}

// RenderServerStartupBanner renders through the shared banner package.
func RenderServerStartupBanner(info ServerBannerInfo) string {
	return common.Render(serverBanner(info))
}

func renderBanner(info ServerBannerInfo, width int, plain, color bool) string {
	return common.RenderAt(serverBanner(info), width, plain, color)
}

// PrintServerStartupBanner prints the server banner with one locked write.
func PrintServerStartupBanner(info ServerBannerInfo) {
	common.Print(serverBanner(info))
}
