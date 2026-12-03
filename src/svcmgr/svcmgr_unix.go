// SPDX-License-Identifier: MIT
//go:build !windows

package svcmgr

import "github.com/apimgr/vidveil/src/server/service/system"

func NewServiceManager(appName, binaryPath, configDir, dataDir string) *ServiceManager {
	return system.NewServiceManager(appName, binaryPath, configDir, dataDir)
}
