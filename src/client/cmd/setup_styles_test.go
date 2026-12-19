// SPDX-License-Identifier: MIT
package cmd

import (
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/apimgr/vidveil/src/common/theme"
)

func TestSetupWizardStylesUseConfiguredTerminalPalette(t *testing.T) {
	originalConfig := cliConfig
	t.Cleanup(func() { cliConfig = originalConfig })
	cliConfig = defaultCLIConfig()
	cliConfig.TUI.Theme = "light"

	styles := newSetupWizardStyles()
	palette := theme.TerminalPaletteLight
	for _, test := range []struct {
		name  string
		style lipgloss.Style
		color string
	}{
		{name: "title", style: styles.title, color: palette.Primary},
		{name: "input", style: styles.input, color: palette.Foreground},
		{name: "label", style: styles.label, color: palette.Muted},
		{name: "error", style: styles.err, color: palette.Error},
		{name: "success", style: styles.success, color: palette.Success},
		{name: "help", style: styles.help, color: palette.Muted},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, want := test.style.GetForeground(), lipgloss.Color(test.color); got != want {
				t.Fatalf("foreground = %v, want terminal palette color %v", got, want)
			}
		})
	}
}
