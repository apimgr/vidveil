// SPDX-License-Identifier: MIT
package httputil

import "testing"

func TestClearSiteDataHeader(t *testing.T) {
	tests := []struct {
		name                     string
		includeExecutionContexts bool
		want                     string
	}{
		{name: "default", want: `"cache", "storage"`},
		{name: "execution contexts", includeExecutionContexts: true, want: `"cache", "storage", "executionContexts"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ClearSiteDataHeader(test.includeExecutionContexts); got != test.want {
				t.Fatalf("ClearSiteDataHeader() = %q, want %q", got, test.want)
			}
		})
	}
}
