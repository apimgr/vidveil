//go:build windows

// SPDX-License-Identifier: MIT
package api

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func privateOutputPath(path string, info os.FileInfo) bool {
	return privateOutputSecurityDescriptor(path, info)
}

func privateOutputDirectory(path string, info os.FileInfo) bool {
	return privateOutputSecurityDescriptor(path, info)
}

func privateOutputSecurityDescriptor(path string, info os.FileInfo) bool {
	if info == nil {
		return false
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil {
		return false
	}
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		return false
	}
	processUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !owner.Equals(processUser.User.Sid) {
		return false
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return false
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return false
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false
	}
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &ace); err != nil || ace == nil {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			if !sid.Equals(processUser.User.Sid) && !sid.Equals(system) && !sid.Equals(admins) {
				return false
			}
		case windows.ACCESS_DENIED_ACE_TYPE:
		default:
			return false
		}
	}
	return true
}
