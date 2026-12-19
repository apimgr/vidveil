// SPDX-License-Identifier: MIT
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerfileHealthcheckTimingMatchesAI(t *testing.T) {
	for _, path := range []string{
		filepath.Join("..", "docker", "Dockerfile"),
		filepath.Join("..", "docker", "Dockerfile.dev"),
		filepath.Join("..", "docker", "Dockerfile.debian"),
	} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read Dockerfile: %v", err)
			}

			var healthchecks [][]string
			for _, line := range strings.Split(string(content), "\n") {
				fields := strings.Fields(line)
				if len(fields) > 0 && fields[0] == "HEALTHCHECK" {
					healthchecks = append(healthchecks, fields)
				}
			}
			if len(healthchecks) != 1 {
				t.Fatalf("found %d HEALTHCHECK instructions, want exactly one", len(healthchecks))
			}

			for _, required := range []string{"--start-period=10m", "--interval=5m", "--timeout=15s"} {
				if !containsDockerfileToken(healthchecks[0], required) {
					t.Errorf("HEALTHCHECK is missing required timing %s", required)
				}
			}
		})
	}
}

func containsDockerfileToken(fields []string, required string) bool {
	for _, field := range fields {
		if field == required {
			return true
		}
	}
	return false
}
