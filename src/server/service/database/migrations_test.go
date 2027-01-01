// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"fmt"
	"reflect"
	"testing"
)

func TestMigrationListIsEmptyAndRunnerDoesNothing(t *testing.T) {
	if len(migrationSteps) != 0 {
		t.Fatalf("migration list has %d steps, want none", len(migrationSteps))
	}
	var manager *SchemaManager
	if err := manager.RunMigrations(context.Background(), "0"); err != nil {
		t.Fatalf("empty migration runner: %v", err)
	}
}

func TestMigrationRunnerAppliesNewerFixtureStepsInOrder(t *testing.T) {
	manager, err := NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	if err := manager.RecordSpecVersion(context.Background(), "202601010000"); err != nil {
		t.Fatal(err)
	}
	var applied []string
	steps := []migrationStep{
		{specVersion: "202601010000", apply: func(context.Context, *AppDatabase) error {
			applied = append(applied, "old")
			return nil
		}},
		{specVersion: "202602010000", apply: func(context.Context, *AppDatabase) error {
			applied = append(applied, "first")
			return nil
		}},
		{specVersion: "202603010000", apply: func(ctx context.Context, _ *AppDatabase) error {
			version, _, err := manager.SpecVersionState(ctx)
			if err != nil {
				return err
			}
			if version != "202602010000" {
				return fmt.Errorf("version before second fixture step = %q", version)
			}
			applied = append(applied, "second")
			return nil
		}},
	}
	if err := applyMigrationSteps(context.Background(), manager, "202601010000", steps); err != nil {
		t.Fatalf("apply fixture migration steps: %v", err)
	}
	if want := []string{"first", "second"}; !reflect.DeepEqual(applied, want) {
		t.Fatalf("applied steps = %v, want %v", applied, want)
	}
	version, _, err := manager.SpecVersionState(context.Background())
	if err != nil || version != "202603010000" {
		t.Fatalf("recorded version = %q, err=%v; want final fixture step", version, err)
	}
}
