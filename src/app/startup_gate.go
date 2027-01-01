// SPDX-License-Identifier: MIT
package app

import (
	"path/filepath"
	"sync"
)

var startupGateMutexes sync.Map

func startupGateMutex(path string) *sync.Mutex {
	key, err := filepath.Abs(path)
	if err != nil {
		key = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	value, _ := startupGateMutexes.LoadOrStore(key, &sync.Mutex{})
	return value.(*sync.Mutex)
}
