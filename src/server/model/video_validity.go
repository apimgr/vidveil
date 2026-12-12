// SPDX-License-Identifier: MIT
package model

import "regexp"

var unavailableVideoMetadata = regexp.MustCompile(`(?i)\b(?:(?:video|clip|content)\s+(?:(?:is|was|has been|has now been)\s+)?(?:disable(?:d)?|deactivat(?:ed|e)|inactive|delet(?:ed|e)|remov(?:ed|e)|unavailable|private|blocked|expired|not\s+(?:available|found)|offline|taken\s+down|no\s+longer\s+(?:available|exists?))|(?:disabled|deactivated|inactive|deleted|removed|unavailable|private|blocked|expired)\s+(?:video|clip|content)|(?:this|the)\s+(?:video|clip|content)\s+(?:(?:is|was|has been)\s+)?(?:disable(?:d)?|deactivat(?:ed|e)|inactive|delet(?:ed|e)|remov(?:ed|e)|unavailable|private|blocked|expired|not\s+(?:available|found)|offline|taken\s+down|gone))\b`)

// IsValidVideoMetadata rejects source status pages that masquerade as video
// entries in search results or exported favorite lists.
func IsValidVideoMetadata(title, description string) bool {
	return !unavailableVideoMetadata.MatchString(title) && !unavailableVideoMetadata.MatchString(description)
}
