// SPDX-License-Identifier: MIT
package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func openConfiguredSchemaManager(appConfig *config.AppConfig, configDir, dataDir string) (*database.SchemaManager, error) {
	databaseConfig, err := configuredDatabaseConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, err
	}
	return database.NewSchemaManagerWithConfig(databaseConfig)
}

func openStartupSchemaManager(appConfig *config.AppConfig, configDir, dataDir string) (*database.SchemaManager, error) {
	databaseConfig, err := configuredDatabaseConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, err
	}
	return database.NewStartupSchemaManagerWithConfig(databaseConfig), nil
}

func configuredDatabaseConfig(appConfig *config.AppConfig, configDir, dataDir string) (database.DatabaseConfig, error) {
	if appConfig == nil {
		return database.DatabaseConfig{}, fmt.Errorf("application configuration is unavailable")
	}
	appPaths := config.GetAppPaths(configDir, dataDir)
	databaseURL := appConfig.Server.Database.URL
	databaseConfig := database.DatabaseConfig{
		Driver:   database.Driver(appConfig.Server.Database.Driver),
		URL:      databaseURL,
		Token:    appConfig.Server.Database.Token,
		Host:     appConfig.Server.Database.Host,
		Port:     appConfig.Server.Database.Port,
		Name:     appConfig.Server.Database.Name,
		Username: appConfig.Server.Database.Username,
		Password: appConfig.Server.Database.Password,
		SSLMode:  appConfig.Server.Database.TLS.Mode,
		SSLCA:    appConfig.Server.Database.TLS.CA,
		SSLCert:  appConfig.Server.Database.TLS.Cert,
		SSLKey:   appConfig.Server.Database.TLS.Key,
		Pool: database.PoolConfig{
			MaxOpen:     appConfig.Server.Database.Pool.MaxOpen,
			MaxIdle:     appConfig.Server.Database.Pool.MaxIdle,
			MaxLifetime: appConfig.Server.Database.Pool.MaxLifetime,
			MaxIdleTime: appConfig.Server.Database.Pool.MaxIdleTime,
		},
		Cache: database.ReadCacheConfig{
			Path:          config.SQLiteCachePath(appConfig.Server.Database.Cache.Path, appPaths.Data),
			SyncInterval:  parseCacheDuration(appConfig.Server.Database.Cache.SyncInterval, 30*time.Second),
			MaxAge:        parseCacheDuration(appConfig.Server.Database.Cache.MaxAge, time.Hour),
			EncryptionKey: appConfig.Server.Security.EncryptionKey,
		},
	}
	driver := strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver))
	if driver == "" || driver == "sqlite" || driver == "sqlite2" || driver == "sqlite3" {
		databaseConfig.Path = config.SQLiteDatabasePath(databaseURL, appPaths.Data)
	}
	return databaseConfig, nil
}

func parseCacheDuration(value string, fallback time.Duration) time.Duration {
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return fallback
	}
	return duration
}
