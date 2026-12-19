// SPDX-License-Identifier: MIT
package system

import (
	"strings"
	"testing"
)

func TestServiceManagerTemplatesMatchAIContracts(t *testing.T) {
	sm := NewServiceManager("vidveil", "/usr/local/bin/vidveil", "/etc/apimgr/vidveil", "/var/lib/apimgr/vidveil")
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"OpenRC", sm.openRCServiceScript(), []string{"#!/sbin/openrc-run", `name="vidveil"`, `command="/usr/local/bin/vidveil"`, "command_background=true", "pidfile=\"/var/run/apimgr-vidveil.pid\"", "need net", "after firewall", "use dns logger", "checkpath -d -m 0755 -o vidveil:vidveil /var/log/apimgr/vidveil"}},
		{"SysV", sm.sysVInitScript(), []string{"#!/bin/sh", "### BEGIN INIT INFO", "DAEMON=/usr/local/bin/vidveil", "DAEMON_USER=vidveil", "PIDFILE=/var/run/apimgr-vidveil.pid", "start-stop-daemon --start", "exit 3", "Usage: $0 {start|stop|restart|status}"}},
		{"runit run", sm.runitRunScript(), []string{"#!/bin/sh", "exec /usr/local/bin/vidveil 2>&1"}},
		{"runit log", sm.runitLogScript(), []string{"#!/bin/sh", "exec svlogd -tt /var/log/apimgr/vidveil"}},
		{"s6 run", sm.s6RunScript(), []string{"#!/bin/sh", "exec /usr/local/bin/vidveil 2>&1"}},
		{"s6 log", sm.s6LogScript(), []string{"#!/bin/sh", "exec s6-log n10 s1000000 /var/log/apimgr/vidveil"}},
		{"launchd", sm.launchdSystemPlist(), []string{"<?xml version=\"1.0\"", "<key>Label</key>", "<string>io.github.apimgr.vidveil</string>", "<key>KeepAlive</key>", "<true/>", "<key>StandardOutPath</key>"}},
		{"BSD rc.d", sm.bsdServiceScript(), []string{"#!/bin/sh", "# PROVIDE: vidveil", ". /etc/rc.subr", `command="/usr/sbin/daemon"`, `command_args="-P ${pidfile} -r -f /usr/local/bin/vidveil"`, "load_rc_config $name", "run_rc_command \"$1\""}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, want := range test.want {
				if !strings.Contains(test.text, want) {
					t.Errorf("generated service definition is missing %q", want)
				}
			}
		})
	}
}
