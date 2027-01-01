// SPDX-License-Identifier: MIT
// Package main regenerates embedded API specifications from package annotations.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/apimgr/vidveil/src/graphql"
	"github.com/apimgr/vidveil/src/swagger"
)

type generatedSpec struct {
	relativePath string
	content      string
}

func main() {
	flags := flag.NewFlagSet("specgen", flag.ExitOnError)
	outputDir := flags.String("output-dir", "", "directory for generated candidates")
	check := flags.Bool("check", false, "compare generated candidates with committed snapshots")
	graphqlOnly := flags.Bool("graphql-only", false, "generate only the GraphQL candidate")
	if err := flags.Parse(os.Args[1:]); err != nil {
		panic(err)
	}
	if *outputDir == "" {
		fmt.Fprintln(os.Stderr, "specgen: --output-dir is required")
		os.Exit(2)
	}
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		panic("cannot locate spec generator source")
	}
	sourceDir := filepath.Dir(sourceFile)
	snapshotDir := filepath.Join(sourceDir, "..")
	specs := []generatedSpec{
		{relativePath: filepath.Join("graphql", "schema.graphql"), content: graphql.SchemaSource()},
	}
	if !*graphqlOnly {
		specs = append(specs, generatedSpec{relativePath: filepath.Join("swagger", "openapi.json"), content: swagger.GenerateSourceSpec()})
	}
	if err := writeGeneratedSpecs(*outputDir, snapshotDir, specs, *check); err != nil {
		fmt.Fprintln(os.Stderr, "specgen:", err)
		os.Exit(1)
	}
}

func writeGeneratedSpecs(outputDir, snapshotDir string, specs []generatedSpec, check bool) error {
	var staleCandidates []string
	for _, spec := range specs {
		candidatePath := filepath.Join(outputDir, spec.relativePath)
		if err := os.MkdirAll(filepath.Dir(candidatePath), 0o755); err != nil {
			panic(err)
		}
		candidate := []byte(spec.content + "\n")
		if err := os.WriteFile(candidatePath, candidate, 0o644); err != nil {
			panic(err)
		}
		if check {
			snapshot, err := os.ReadFile(filepath.Join(snapshotDir, spec.relativePath))
			if err != nil {
				return fmt.Errorf("read snapshot %s: %w", spec.relativePath, err)
			}
			if !bytes.Equal(candidate, snapshot) {
				staleCandidates = append(staleCandidates, candidatePath)
			}
		}
	}
	if len(staleCandidates) == 0 {
		return nil
	}
	markerPath := filepath.Join(filepath.Dir(outputDir), "KEEP_FOR_REVIEW")
	if err := os.WriteFile(markerPath, []byte("generated API snapshots differ\n"), 0o600); err != nil {
		return fmt.Errorf("preserve stale snapshot candidates: %w", err)
	}
	return fmt.Errorf("generated API snapshots are stale; candidate files kept for review:\n%s", strings.Join(staleCandidates, "\n"))
}
