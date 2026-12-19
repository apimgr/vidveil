// SPDX-License-Identifier: MIT
package httputil

import "strings"

// ClearSiteDataHeader returns the cache and noncredential storage directives
// used when browser data is invalidated. Cookies are never cleared.
func ClearSiteDataHeader(includeExecutionContexts bool) string {
	directives := []string{`"cache"`, `"storage"`}
	if includeExecutionContexts {
		directives = append(directives, `"executionContexts"`)
	}
	return strings.Join(directives, ", ")
}
