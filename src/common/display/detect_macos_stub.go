// SPDX-License-Identifier: MIT
//go:build !darwin

package display

func macOSUserGUIAvailable() bool { return false }
