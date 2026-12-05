// SPDX-License-Identifier: MIT
// AI.md Third-Party Services: permanent source failures.
package sourcehealth

import (
	"fmt"
	"sync"
	"time"
)

const warningInterval = 24 * time.Hour

// HTTPStatusError preserves an upstream HTTP status for health and logging.
type HTTPStatusError struct {
	StatusCode int
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("upstream returned HTTP %d", e.StatusCode)
}

// Reporter suppresses repeated permanent-gone warnings for each source.
type Reporter struct {
	mu       sync.Mutex
	lastWarn map[string]time.Time
}

var defaultReporter Reporter

// ReportGone uses the process-wide reporter shared by all source services.
func ReportGone(sourceID, sourceURL string, statusCode int, now time.Time, warn func(string, map[string]interface{})) bool {
	return defaultReporter.ReportGone(sourceID, sourceURL, statusCode, now, warn)
}

// ReportGone logs permanent source failures no more than once per source daily.
func (r *Reporter) ReportGone(sourceID, sourceURL string, statusCode int, now time.Time, warn func(string, map[string]interface{})) bool {
	if (statusCode != 404 && statusCode != 410) || sourceID == "" || warn == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastWarn == nil {
		r.lastWarn = make(map[string]time.Time)
	}
	if last := r.lastWarn[sourceID]; !last.IsZero() && now.Sub(last) < warningInterval {
		return false
	}
	r.lastWarn[sourceID] = now
	warn(fmt.Sprintf("Data source %s is gone: HTTP %d for %s", sourceID, statusCode, sourceURL), nil)
	return true
}
