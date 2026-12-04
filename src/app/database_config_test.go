// SPDX-License-Identifier: MIT
package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func TestSQLiteDirectoryFailureKeepsStartupDatabaseRetryable(t *testing.T) {
	dataDir := t.TempDir()
	blockedDir := filepath.Join(dataDir, "blocked")
	if err := os.WriteFile(blockedDir, []byte("file"), 0600); err != nil {
		t.Fatalf("create blocking file: %v", err)
	}

	appConfig := config.DefaultAppConfig()
	appConfig.Server.Database.Driver = "sqlite"
	appConfig.Server.Database.URL = filepath.Join(blockedDir, "server.db")
	databaseConfig, err := configuredDatabaseConfig(appConfig, filepath.Join(dataDir, "config"), dataDir)
	if err != nil {
		t.Fatalf("prepare database config: %v", err)
	}

	manager := database.NewStartupSchemaManagerWithConfig(databaseConfig)
	if manager == nil || manager.GetAppDatabase() == nil {
		t.Fatal("unavailable SQLite database did not produce a retryable startup handle")
	}
	if err := manager.GetAppDatabase().Ping(); err == nil {
		t.Fatal("database ping succeeded despite an unusable parent path")
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close startup database manager: %v", err)
	}
}
