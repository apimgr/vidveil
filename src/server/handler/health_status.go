// SPDX-License-Identifier: MIT
package handler

// CurrentHealthStatus returns the latest public health status for notification
// templates that need to describe the service after a maintenance transition.
func (h *SearchHandler) CurrentHealthStatus() string {
	if h == nil {
		return "degraded"
	}
	snapshot := h.currentHealthSnapshot()
	if snapshot == nil {
		return "degraded"
	}
	switch snapshot.response.Status {
	case "healthy", "degraded":
		return snapshot.response.Status
	default:
		return "degraded"
	}
}
