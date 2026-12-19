// SPDX-License-Identifier: MIT
// AI.md PART 12: Pushover notification adapter.
// Format: standard Pushover API params via form-encoded POST.
package notify

import (
	"fmt"
	"net/url"
	"strconv"
)

// formatPushover adapts payload to the Pushover API format.
// The URL must contain "token" and "user" query params, e.g.:
// https://api.pushover.net/1/messages.json?token={TOKEN}&user={USER}
// The credentials are moved into the form body and stripped from the target
// URL so they travel only in the request body.
func formatPushover(rawURL string, p Payload) (body []byte, contentType, targetURL string, err error) {
	parsed, parseErr := url.Parse(rawURL)
	if parseErr != nil {
		return nil, "", "", fmt.Errorf("pushover: invalid URL: %w", parseErr)
	}
	q := parsed.Query()
	token := q.Get("token")
	user := q.Get("user")
	if token == "" || user == "" {
		return nil, "", "", fmt.Errorf("pushover: URL must contain token and user query params")
	}

	priority := 0
	if p.Severity == SeverityCritical {
		priority = 1
	}

	form := url.Values{
		"token":    {token},
		"user":     {user},
		"title":    {p.Subject},
		"message":  {p.Body},
		"priority": {strconv.Itoa(priority)},
	}

	parsed.RawQuery = ""
	return []byte(form.Encode()), "application/x-www-form-urlencoded", parsed.String(), nil
}
