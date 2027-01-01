// SPDX-License-Identifier: MIT
// AI.md PART 10: Manual database compatibility checks.
package database

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseCompatibility(t *testing.T) {
	if os.Getenv("VIDVEIL_DATABASE_COMPATIBILITY") != "1" {
		t.Skip("run tests/database_compatibility.sh to check every SQL driver")
	}
	drivers := []struct {
		name   string
		driver Driver
		url    string
	}{
		{name: "sqlite", driver: DriverSQLite},
		{name: "libsql", driver: DriverLibSQL, url: requiredCompatibilityValue(t, "VIDVEIL_COMPAT_LIBSQL_URL")},
		{name: "postgres", driver: DriverPostgres, url: requiredCompatibilityValue(t, "VIDVEIL_COMPAT_POSTGRES_URL")},
		{name: "mysql", driver: DriverMySQL, url: requiredCompatibilityValue(t, "VIDVEIL_COMPAT_MYSQL_URL")},
		{name: "mariadb", driver: DriverMySQL, url: requiredCompatibilityValue(t, "VIDVEIL_COMPAT_MARIADB_URL")},
		{name: "mssql", driver: DriverMSSQL, url: requiredCompatibilityValue(t, "VIDVEIL_COMPAT_MSSQL_URL")},
	}

	for _, test := range drivers {
		t.Run(test.name, func(t *testing.T) {
			if test.driver != DriverSQLite {
				assertLocalCompatibilityURL(t, test.driver, test.url)
			}
			db := openCompatibilityDatabase(t, test.driver, test.url)
			verifyDatabaseCompatibility(t, db, test.driver)
		})
	}
}

func assertLocalCompatibilityURL(t *testing.T, driver Driver, raw string) {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("invalid local %s compatibility URL", driver)
	}
	wantScheme := map[Driver]string{
		DriverLibSQL: "http", DriverPostgres: "postgres", DriverMySQL: "mysql", DriverMSSQL: "sqlserver",
	}[driver]
	if parsed.Scheme != wantScheme {
		t.Fatalf("%s compatibility URL must use scheme %q", driver, wantScheme)
	}
	host := parsed.Hostname()
	containerName := strings.HasPrefix(host, "vidveil-") && len(host) == len("vidveil-")+8
	privateAddress := net.ParseIP(host) != nil && net.ParseIP(host).IsPrivate()
	if !containerName && !privateAddress {
		t.Fatalf("%s compatibility URL must target a disposable local container", driver)
	}
	if containerName {
		for _, digit := range host[len("vidveil-"):] {
			if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
				t.Fatalf("%s compatibility URL must target a disposable local container", driver)
			}
		}
	}
}

func requiredCompatibilityValue(t *testing.T, name string) string {
	t.Helper()
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		t.Fatalf("%s is required when VIDVEIL_DATABASE_COMPATIBILITY=1", name)
	}
	return value
}

func openCompatibilityDatabase(t *testing.T, driver Driver, databaseURL string) *sql.DB {
	t.Helper()
	config := DatabaseConfig{Driver: driver, URL: databaseURL}
	var db *sql.DB
	var err error
	switch driver {
	case DriverSQLite:
		config.Path = filepath.Join(t.TempDir(), "compatibility.db")
		db, err = openSQLite(config)
	case DriverLibSQL:
		db, err = openLibSQL(config)
	default:
		db, err = openSQL(config, driver)
	}
	if err != nil {
		t.Fatalf("open local %s compatibility database", driver)
	}
	t.Cleanup(func() { _ = db.Close() })
	deadline := time.Now().Add(150 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := db.PingContext(pingCtx)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connect to local %s compatibility database", driver)
		}
		time.Sleep(time.Second)
	}
	return db
}

func verifyDatabaseCompatibility(t *testing.T, db *sql.DB, driver Driver) {
	t.Helper()
	table := compatibilityTableName()
	statement := `CREATE TABLE ` + table + ` (id BIGINT PRIMARY KEY, epoch_seconds INTEGER NOT NULL, date_value DATETIME NOT NULL, updated_at TEXT NOT NULL)`
	if driver == DriverSQLite || driver == DriverLibSQL {
		statement = `CREATE TABLE ` + table + ` (id INTEGER PRIMARY KEY, epoch_seconds INTEGER NOT NULL, date_value DATETIME NOT NULL, updated_at TEXT NOT NULL)`
	}
	statement = translateSQLDialect(statement, driver)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, statement); err != nil {
		t.Fatalf("create compatibility table for %s: %v", driver, err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, _ = db.ExecContext(cleanupCtx, `DROP TABLE `+table)
	})

	columnTypes := compatibilityColumnTypes(t, ctx, db, driver, table)
	wantEpochType := "BIGINT"
	if driver == DriverSQLite || driver == DriverLibSQL {
		wantEpochType = "INTEGER"
	}
	assertDatabaseType(t, driver, "epoch_seconds", columnTypes[0], wantEpochType)
	assertDatabaseType(t, driver, "date_value", columnTypes[1], timestampType(driver))
	assertTextDatabaseType(t, driver, "updated_at", columnTypes[2])

	cases := []struct {
		seconds int64
		text    string
	}{
		{seconds: 2147483647, text: "2038-01-19T03:14:07Z"},
		{seconds: 2147483648, text: "2038-01-19T03:14:08Z"},
		{seconds: 2208988800, text: "2040-01-01T00:00:00Z"},
		{seconds: 253402207200, text: "9999-12-30T22:00:00Z"},
	}
	for index, test := range cases {
		when := time.Unix(test.seconds, 0).UTC()
		if got := when.Format(time.RFC3339Nano); got != test.text {
			t.Fatalf("epoch %d formatted as %q, want %q", test.seconds, got, test.text)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO `+table+` (id, epoch_seconds, date_value, updated_at) VALUES (?, ?, ?, ?)`, index+1, test.seconds, when, test.text); err != nil {
			t.Fatalf("insert %s compatibility value %d: %v", driver, test.seconds, err)
		}
		var gotEpoch int64
		var gotDate time.Time
		var gotText string
		if err := db.QueryRowContext(ctx, `SELECT epoch_seconds, date_value, updated_at FROM `+table+` WHERE id = ?`, index+1).Scan(&gotEpoch, &gotDate, &gotText); err != nil {
			t.Fatalf("read %s compatibility value %d: %v", driver, test.seconds, err)
		}
		if gotEpoch != test.seconds {
			t.Errorf("%s epoch round-trip = %d, want %d", driver, gotEpoch, test.seconds)
		}
		if !gotDate.UTC().Equal(when) {
			t.Errorf("%s date/time round-trip = %s, want %s", driver, gotDate.UTC().Format(time.RFC3339Nano), test.text)
		}
		if gotText != test.text {
			t.Errorf("%s text timestamp round-trip = %q, want %q", driver, gotText, test.text)
		}
	}
}

func compatibilityColumnTypes(t *testing.T, ctx context.Context, db *sql.DB, driver Driver, table string) []string {
	t.Helper()
	if driver == DriverSQLite || driver == DriverLibSQL {
		rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
		if err != nil {
			t.Fatalf("inspect compatibility schema for %s: %v", driver, err)
		}
		defer func() {
			if err := rows.Close(); err != nil {
				t.Errorf("close compatibility schema rows for %s: %v", driver, err)
			}
		}()
		types := make([]string, 0, 3)
		for rows.Next() {
			var ordinal, notNull, primaryKey int
			var name, databaseType string
			var defaultValue sql.NullString
			if err := rows.Scan(&ordinal, &name, &databaseType, &notNull, &defaultValue, &primaryKey); err != nil {
				t.Fatalf("read compatibility schema for %s: %v", driver, err)
			}
			if name == "epoch_seconds" || name == "date_value" || name == "updated_at" {
				types = append(types, databaseType)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("finish reading compatibility schema for %s: %v", driver, err)
		}
		if len(types) != 3 {
			t.Fatalf("%s compatibility schema has %d checked columns, want 3", driver, len(types))
		}
		return types
	}
	columns, err := db.QueryContext(ctx, `SELECT epoch_seconds, date_value, updated_at FROM `+table+` WHERE 1 = 0`)
	if err != nil {
		t.Fatalf("inspect compatibility schema for %s: %v", driver, err)
	}
	columnTypes, err := columns.ColumnTypes()
	_ = columns.Close()
	if err != nil {
		t.Fatalf("read compatibility schema types for %s: %v", driver, err)
	}
	if len(columnTypes) != 3 {
		t.Fatalf("%s compatibility schema has %d columns, want 3", driver, len(columnTypes))
	}
	types := make([]string, len(columnTypes))
	for index, column := range columnTypes {
		types[index] = column.DatabaseTypeName()
	}
	return types
}

func assertDatabaseType(t *testing.T, driver Driver, column, got, want string) {
	t.Helper()
	if column == "epoch_seconds" && driver == DriverPostgres && strings.EqualFold(got, "INT8") {
		return
	}
	if !strings.EqualFold(got, want) {
		t.Errorf("%s %s column type = %q, want %q", driver, column, got, want)
	}
}

func assertTextDatabaseType(t *testing.T, driver Driver, column, got string) {
	t.Helper()
	want := "TEXT"
	switch driver {
	case DriverMSSQL:
		want = "NVARCHAR"
	}
	got = strings.ToUpper(got)
	if driver == DriverMSSQL {
		if !strings.HasPrefix(got, want) {
			t.Errorf("%s %s column type = %q, want %s(MAX)", driver, column, got, want)
		}
		return
	}
	if got != want {
		t.Errorf("%s %s column type = %q, want %q", driver, column, got, want)
	}
}

func compatibilityTableName() string {
	return fmt.Sprintf("vidveil_database_compatibility_%d", time.Now().UTC().UnixNano())
}
