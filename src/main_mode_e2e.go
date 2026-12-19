//go:build e2e

// SPDX-License-Identifier: MIT

package main

import "github.com/apimgr/vidveil/src/config"

// The E2E build uses runtime test safeguards to avoid host changes and external startup requests.
func applyBuildMode(cfg *config.ServerConfig) {
	cfg.Runtime.TestMode = true
}
