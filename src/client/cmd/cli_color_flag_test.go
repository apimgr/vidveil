// SPDX-License-Identifier: MIT
package cmd

import "testing"

func TestParseCLIGlobalFlagsColorAcceptsCanonicalAndCompatibleValues(t *testing.T) {
	originalColor := colorFlag
	originalParseError := cliFlagParseError
	t.Cleanup(func() {
		colorFlag = originalColor
		cliFlagParseError = originalParseError
	})
	for _, testCase := range []struct{ input, want string }{
		{input: "auto", want: "auto"}, {input: "AUTO", want: "auto"},
		{input: "on", want: "on"}, {input: "off", want: "off"},
		{input: "yes", want: "yes"}, {input: "no", want: "no"},
		{input: "true", want: "on"}, {input: "false", want: "off"},
		{input: "enable", want: "on"}, {input: "enabled", want: "on"},
		{input: "disable", want: "off"}, {input: "disabled", want: "off"},
		{input: "1", want: "on"}, {input: "0", want: "off"},
	} {
		t.Run(testCase.input, func(t *testing.T) {
			colorFlag = ""
			cliFlagParseError = nil
			ParseCLIGlobalFlags([]string{"--color=" + testCase.input})
			if cliFlagParseError != nil {
				t.Fatalf("--color=%s was rejected: %v", testCase.input, cliFlagParseError)
			}
			if colorFlag != testCase.want {
				t.Errorf("color flag = %q, want %q", colorFlag, testCase.want)
			}
		})
	}
}

func TestParseCLIGlobalFlagsColorRejectsUnknownValue(t *testing.T) {
	originalColor := colorFlag
	originalParseError := cliFlagParseError
	t.Cleanup(func() {
		colorFlag = originalColor
		cliFlagParseError = originalParseError
	})
	colorFlag = ""
	cliFlagParseError = nil
	ParseCLIGlobalFlags([]string{"--color=maybe"})
	if cliFlagParseError == nil {
		t.Fatal("--color=maybe was accepted")
	}
}
