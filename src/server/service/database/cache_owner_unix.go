//go:build !windows

// SPDX-License-Identifier: MIT
package database

import (
	"fmt"
	"os"
	"os/user"
	"reflect"
)

func cachePathPrivate(_ string, info os.FileInfo) bool {
	if info == nil || info.Mode().Perm()&0077 != 0 {
		return false
	}
	current, err := user.Current()
	if err != nil {
		return false
	}
	stat := reflect.ValueOf(info.Sys())
	if stat.IsValid() && stat.Kind() == reflect.Pointer && !stat.IsNil() {
		stat = stat.Elem()
	}
	if !stat.IsValid() || stat.Kind() != reflect.Struct {
		return false
	}
	uid := stat.FieldByName("Uid")
	return uid.IsValid() && uid.CanInterface() && fmt.Sprint(uid.Interface()) == current.Uid
}
