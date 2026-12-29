// SPDX-License-Identifier: MIT
package config

import "testing"

func TestValidateCustomDomainMaximumRejectsNegativeValue(t *testing.T) {
	defaults := DefaultAppConfig()
	appConfig := DefaultAppConfig()
	appConfig.Web.CustomDomains.Max = -1
	validatePrivacyAndWebConfig(appConfig, defaults)
	if appConfig.Web.CustomDomains.Max != defaults.Web.CustomDomains.Max {
		t.Fatalf("custom domain maximum = %d, want default %d", appConfig.Web.CustomDomains.Max, defaults.Web.CustomDomains.Max)
	}
}
