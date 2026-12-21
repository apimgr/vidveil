// SPDX-License-Identifier: MIT

package system

import (
	"errors"
	"fmt"
)

var errEscalationDenied = errors.New("privilege escalation denied")

func escalationDeniedError(reason string) error {
	return fmt.Errorf("%w: %s", errEscalationDenied, reason)
}

// NewEscalationDeniedError marks an unavailable or declined privilege request.
func NewEscalationDeniedError(reason string) error {
	return escalationDeniedError(reason)
}

// IsEscalationDenied reports whether privilege escalation was unavailable or declined.
func IsEscalationDenied(err error) bool {
	return errors.Is(err, errEscalationDenied)
}
