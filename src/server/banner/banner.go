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
	RunningAs       string
	ListeningOn     string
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
	banner := common.Banner{Micro: info.AppName, SmallToken: info.AdminToken}
	lines := []common.Line{
		{Plain: info.AppName + ": " + info.Version, Fancy: "🚀 " + info.AppName + ": 📦 " + info.Version},
		{Icon: modeIcon, Plain: translate("cli.running_in_mode_label") + ": " + info.AppMode},
		{Icon: "👤", Plain: translate("cli.banner_running_as_label") + ": " + info.RunningAs},
	}
	if info.ListeningOn != "" {
		lines = append(lines, common.Line{Icon: "📡", Plain: translate("cli.banner_listening_label") + ": " + info.ListeningOn})
	}
	for _, overlay := range []struct {
		icon  string
		value string
	}{
		{icon: "🧅", value: info.OnionURL},
		{icon: "🔗", value: info.I2PURL},
	} {
		if overlay.value != "" {
			lines = append(lines, common.Line{Icon: overlay.icon, Plain: overlay.value})
		}
	}
	if info.SMTPAddress != "" {
		lines = append(lines, common.Line{Icon: "📧", Plain: translate("cli.banner_smtp_label") + ": " + info.SMTPAddress})
	}
	for _, url := range info.URLs {
		lines = append(lines, common.Line{Icon: "🌐", Plain: url})
	}
	if info.AdminToken != "" {
		lines = append(lines, common.Line{Icon: "🔑", Plain: translate("cli.banner_admin_token_label") + ": " + info.AdminToken + " (" + translate("cli.banner_shown_once") + ")"})
	}
	lines = append(lines, common.Line{Icon: "✅", Plain: translate("cli.banner_started_label") + " " + info.StartupDatetime})
	banner.Groups = [][]common.Line{lines}
	if len(info.URLs) > 0 {
		banner.Micro += " " + info.URLs[0]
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
