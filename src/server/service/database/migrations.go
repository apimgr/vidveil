// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"fmt"
)

type migrationStep struct {
	specVersion string
	apply       func(context.Context, *AppDatabase) error
}

var migrationSteps = []migrationStep{}

func (sm *SchemaManager) RunMigrations(ctx context.Context, installedVersion string) error {
	if len(migrationSteps) == 0 {
		return nil
	}
	if sm == nil || sm.appDB == nil {
		return fmt.Errorf("database manager is unavailable")
	}
	return applyMigrationSteps(ctx, sm, installedVersion, migrationSteps)
}

func applyMigrationSteps(ctx context.Context, sm *SchemaManager, installedVersion string, steps []migrationStep) error {
	if sm == nil || sm.appDB == nil {
		return fmt.Errorf("database manager is unavailable")
	}
	for index, step := range steps {
		if step.specVersion == "" || step.apply == nil {
			return fmt.Errorf("migration step %d is incomplete", index+1)
		}
		if index > 0 && steps[index-1].specVersion >= step.specVersion {
			return fmt.Errorf("migration steps are not ordered by specification version")
		}
		if step.specVersion <= installedVersion {
			continue
		}
		if err := step.apply(ctx, sm.appDB); err != nil {
			return fmt.Errorf("apply migration for specification version %s: %w", step.specVersion, err)
		}
		if err := sm.RecordSpecVersion(ctx, step.specVersion); err != nil {
			return fmt.Errorf("record migration version %s: %w", step.specVersion, err)
		}
	}
	return nil
}
