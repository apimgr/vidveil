// SPDX-License-Identifier: MIT
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteGeneratedSpecsKeepsStaleCandidatesForReview(t *testing.T) {
	root := t.TempDir()
	outputDir := filepath.Join(root, "run", "generated-api")
	snapshotDir := filepath.Join(root, "snapshots")
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapshotPath := filepath.Join(snapshotDir, "graphql", "schema.graphql")
	if err := os.MkdirAll(filepath.Dir(snapshotPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshotPath, []byte("old schema\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := writeGeneratedSpecs(outputDir, snapshotDir, []generatedSpec{{
		relativePath: filepath.Join("graphql", "schema.graphql"),
		content:      "new schema",
	}}, true)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(outputDir, "graphql", "schema.graphql")) {
		t.Fatalf("writeGeneratedSpecs error = %v, want stale candidate path", err)
	}
	markerPath := filepath.Join(root, "run", "KEEP_FOR_REVIEW")
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("review marker: %v", err)
	}
	candidate, err := os.ReadFile(filepath.Join(outputDir, "graphql", "schema.graphql"))
	if err != nil {
		t.Fatalf("candidate file: %v", err)
	}
	if string(candidate) != "new schema\n" {
		t.Fatalf("candidate = %q, want new schema", candidate)
	}
}

func TestWriteGeneratedSpecsDoesNotMarkMatchingSnapshots(t *testing.T) {
	root := t.TempDir()
	outputDir := filepath.Join(root, "run", "generated-api")
	snapshotDir := filepath.Join(root, "snapshots")
	snapshotPath := filepath.Join(snapshotDir, "graphql", "schema.graphql")
	if err := os.MkdirAll(filepath.Dir(snapshotPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshotPath, []byte("schema\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeGeneratedSpecs(outputDir, snapshotDir, []generatedSpec{{
		relativePath: filepath.Join("graphql", "schema.graphql"),
		content:      "schema",
	}}, true); err != nil {
		t.Fatalf("writeGeneratedSpecs: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "run", "KEEP_FOR_REVIEW")); !os.IsNotExist(err) {
		t.Fatalf("review marker exists for matching snapshot: %v", err)
	}
}
