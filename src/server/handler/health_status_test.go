// SPDX-License-Identifier: MIT
package handler

import "testing"

func TestCurrentHealthStatus(t *testing.T) {
	for _, test := range []struct{ status, want string }{
		{status: "healthy", want: "healthy"},
		{status: "degraded", want: "degraded"},
		{status: "unhealthy", want: "degraded"},
		{status: "", want: "degraded"},
	} {
		t.Run(test.status, func(t *testing.T) {
			h := &SearchHandler{healthSnapshot: &healthResponseSnapshot{response: HealthResponse{Status: test.status}}}
			if got := h.CurrentHealthStatus(); got != test.want {
				t.Fatalf("CurrentHealthStatus() = %q, want %q", got, test.want)
			}
		})
	}
	if got := (*SearchHandler)(nil).CurrentHealthStatus(); got != "degraded" {
		t.Fatalf("nil CurrentHealthStatus() = %q, want degraded", got)
	}
}
