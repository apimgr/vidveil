// SPDX-License-Identifier: MIT
package cmd

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func captureStdoutForTest(t *testing.T, outputFunc func() error) string {
	t.Helper()

	originalStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("creating stdout pipe: %v", err)
	}

	os.Stdout = writePipe
	runErr := outputFunc()
	if err := writePipe.Close(); err != nil {
		t.Fatalf("closing stdout pipe: %v", err)
	}
	os.Stdout = originalStdout

	if runErr != nil {
		t.Fatalf("running output func: %v", runErr)
	}

	var outputBuffer bytes.Buffer
	if _, err := outputBuffer.ReadFrom(readPipe); err != nil {
		t.Fatalf("reading output: %v", err)
	}

	return outputBuffer.String()
}

func TestOutputBashCompletionScriptQueriesServerCandidates(t *testing.T) {
	outputText := captureStdoutForTest(t, func() error {
		return outputBashCompletionScript()
	})

	if !strings.Contains(outputText, "--shell complete") {
		t.Fatal("bash completion output does not query server candidates")
	}
}
