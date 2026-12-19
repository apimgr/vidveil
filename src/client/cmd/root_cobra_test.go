// SPDX-License-Identifier: MIT
package cmd

import (
	"reflect"
	"testing"
)

func TestCLICommandTreeResolvesCommandsAndPreservesArguments(t *testing.T) {
	testCases := []struct {
		name     string
		args     []string
		wantCmd  string
		wantRoot bool
		wantArgs []string
	}{
		{name: "search command", args: []string{"search", "--limit", "10", "query"}, wantCmd: "search", wantArgs: []string{"--limit", "10", "query"}},
		{name: "engines command", args: []string{"engines", "--enabled"}, wantCmd: "engines", wantArgs: []string{"--enabled"}},
		{name: "unknown text falls back to search", args: []string{"golang", "tutorials"}, wantRoot: true, wantArgs: []string{"golang", "tutorials"}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			root := newCLICommandTree(testCase.args)
			command, args, err := root.Find(testCase.args)
			if err != nil {
				t.Fatalf("Find(%q) error = %v", testCase.args, err)
			}
			if testCase.wantRoot && command != root {
				t.Fatalf("Find(%q) command = %q, want root command", testCase.args, command.Name())
			}
			if !testCase.wantRoot && command.Name() != testCase.wantCmd {
				t.Fatalf("Find(%q) command = %q, want %q", testCase.args, command.Name(), testCase.wantCmd)
			}
			if !reflect.DeepEqual(args, testCase.wantArgs) {
				t.Fatalf("Find(%q) args = %q, want %q", testCase.args, args, testCase.wantArgs)
			}
		})
	}
}

func TestCLICommandTreeUsesPFlagForGlobalAndCommandFlags(t *testing.T) {
	args := []string{"search", "--limit", "10", "query", "--format", "json"}
	root := newCLICommandTree(args)
	command, commandArgs, err := root.Find(args)
	if err != nil {
		t.Fatalf("Find(%q) error = %v", args, err)
	}
	if command.Name() != "search" {
		t.Fatalf("Find(%q) command = %q, want search", args, command.Name())
	}
	if err := command.ParseFlags(commandArgs); err != nil {
		t.Fatalf("ParseFlags(%q) error = %v", commandArgs, err)
	}
	limit, err := command.Flags().GetString("limit")
	if err != nil {
		t.Fatalf("GetString(limit) error = %v", err)
	}
	if limit != "10" {
		t.Fatalf("limit = %q, want 10", limit)
	}
	format, err := command.Flags().GetString("format")
	if err != nil {
		t.Fatalf("GetString(format) error = %v", err)
	}
	if format != "json" {
		t.Fatalf("format = %q, want json", format)
	}
}
