//go:build !e2e

// SPDX-License-Identifier: MIT

package main

import "github.com/apimgr/vidveil/src/config"

func applyBuildMode(*config.ServerConfig) {}
