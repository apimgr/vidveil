// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for database DDL functions.
// Per AI.md PART 3/10 only SQLite and libsql/Turso are supported; both share one DDL dialect.
package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
)

// ── DDL function coverage ─────────────────────────────────────────────────────

// newSchemaManagerForDriver constructs a SchemaManager with the given driver
// without opening a real database connection. The db field is nil — only DDL
// helper methods (which do not use the db field) are safe to call.
func newSchemaManagerForDriver(d Driver) *SchemaManager {
	return &SchemaManager{driver: d}
}

func TestGetSQLiteDDL_NonEmpty(t *testing.T) {
	sm := newSchemaManagerForDriver(DriverSQLite)
	ddl := sm.getSQLiteDDL()
	if len(ddl) == 0 {
		t.Error("getSQLiteDDL: returned empty slice")
	}
	for i, stmt := range ddl {
		if strings.TrimSpace(stmt) == "" {
			t.Errorf("getSQLiteDDL[%d]: empty statement", i)
		}
	}
}

func TestGetSQLiteDDL_ContainsCreateTable(t *testing.T) {
	sm := newSchemaManagerForDriver(DriverSQLite)
	for _, stmt := range sm.getSQLiteDDL() {
		if strings.Contains(strings.ToUpper(stmt), "CREATE TABLE") {
			return
		}
	}
	t.Error("getSQLiteDDL: no CREATE TABLE statement found")
}

// ── getTablesDDL coverage ─────────────────────────────────────────────────────

func TestGetTablesDDL_SQLite(t *testing.T) {
	sm := newSchemaManagerForDriver(DriverSQLite)
	ddl := sm.getTablesDDL()
	if len(ddl) == 0 {
		t.Error("getTablesDDL sqlite: returned empty slice")
	}
}

func TestGetTablesDDL_LibSQLPrefixesDatabaseObjects(t *testing.T) {
	sm := newSchemaManagerForDriver(DriverLibSQL)
	ddl := sm.getTablesDDL()
	if len(ddl) == 0 {
		t.Error("getTablesDDL libsql: returned empty slice")
	}
	joined := strings.Join(ddl, "\n")
	for _, name := range []string{"srv_server_state", "srv_scheduler_tasks", "srv_audit_log", "srv_idx_audit_timestamp"} {
		if !strings.Contains(joined, name) {
			t.Errorf("getTablesDDL libsql: missing mapped database object %q", name)
		}
	}
	for _, fragment := range []string{
		"IF NOT EXISTS server_state (", "IF NOT EXISTS scheduler_tasks (",
		"IF NOT EXISTS audit_log (", "INDEX IF NOT EXISTS idx_audit_timestamp ",
	} {
		if strings.Contains(joined, fragment) {
			t.Errorf("getTablesDDL libsql: contains unprefixed database object fragment %q", fragment)
		}
	}
}

// ── RegisterDefaultMigrations ─────────────────────────────────────────────────

func TestRegisterDefaultMigrations_NoPanic(t *testing.T) {
	sm := newSchemaManagerForDriver(DriverSQLite)
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("RegisterDefaultMigrations panicked: %v", r)
		}
	}()
	sm.RegisterDefaultMigrations()
}

// ── TranslateQuery ────────────────────────────────────────────────────────────

func TestTranslateQuery_Passthrough(t *testing.T) {
	db := &AppDatabase{driver: DriverSQLite}
	input := "SELECT * FROM t WHERE id = ? AND name = ?"
	got := db.TranslateQuery(input)
	if got != input {
		t.Errorf("TranslateQuery: got %q, want unchanged %q", got, input)
	}
}

func TestTranslateQuery_LibSQLMapsNamesOutsideStringLiterals(t *testing.T) {
	db := &AppDatabase{driver: DriverLibSQL}
	input := "INSERT INTO scheduler_tasks (name) VALUES ('scheduler_tasks')"
	got := db.TranslateQuery(input)
	want := "INSERT INTO srv_scheduler_tasks (name) VALUES ('scheduler_tasks')"
	if got != want {
		t.Errorf("TranslateQuery libsql: got %q, want %q", got, want)
	}
}

func TestTranslateQuery_LibSQLMapsQuotedIdentifiersAndPragmaNames(t *testing.T) {
	db := &AppDatabase{driver: DriverLibSQL}
	for input, want := range map[string]string{
		`ALTER TABLE "favorites" ADD COLUMN owner_id TEXT REFERENCES owners(id)`:      `ALTER TABLE "srv_favorites" ADD COLUMN owner_id TEXT REFERENCES srv_owners(id)`,
		`SELECT COUNT(*) FROM pragma_table_info('favorites') WHERE name = 'owner_id'`: `SELECT COUNT(*) FROM pragma_table_info('srv_favorites') WHERE name = 'owner_id'`,
	} {
		if got := db.TranslateQuery(input); got != want {
			t.Errorf("TranslateQuery(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestMapDatabaseName(t *testing.T) {
	tests := []struct {
		name   string
		driver Driver
		want   string
	}{
		{name: "scheduler_tasks", driver: DriverSQLite, want: "scheduler_tasks"},
		{name: "scheduler_tasks", driver: DriverLibSQL, want: "srv_scheduler_tasks"},
		{name: "srv_scheduler_tasks", driver: DriverLibSQL, want: "srv_scheduler_tasks"},
	}
	for _, test := range tests {
		if got := mapDatabaseName(test.name, test.driver); got != test.want {
			t.Errorf("mapDatabaseName(%q, %q) = %q, want %q", test.name, test.driver, got, test.want)
		}
	}
}

func TestMappedLibSQLDriverTranslatesAutocommitAndTransactionQueries(t *testing.T) {
	var queries []string
	db := sql.OpenDB(mappedLibSQLConnector{driver: mappingTestDriver{queries: &queries}})
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO owners(id) VALUES ('owner')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = 1 WHERE owner_id = 'owner'`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`INSERT INTO srv_owners(id) VALUES ('owner')`,
		`UPDATE srv_api_tokens SET revoked_at = 1 WHERE owner_id = 'owner'`,
	}
	if len(queries) != len(want) {
		t.Fatalf("captured %d queries, want %d: %#v", len(queries), len(want), queries)
	}
	for index := range want {
		if queries[index] != want[index] {
			t.Errorf("query[%d] = %q, want %q", index, queries[index], want[index])
		}
	}
}

type mappingTestDriver struct {
	queries *[]string
}

func (databaseDriver mappingTestDriver) Open(string) (driver.Conn, error) {
	return mappingTestConnection(databaseDriver), nil
}

type mappingTestConnection struct {
	queries *[]string
}

func (connection mappingTestConnection) Prepare(query string) (driver.Stmt, error) {
	return mappingTestStatement{connection: connection, query: query}, nil
}

func (mappingTestConnection) Close() error { return nil }

func (connection mappingTestConnection) Begin() (driver.Tx, error) {
	return mappingTestTransaction{connection: connection}, nil
}

func (connection mappingTestConnection) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return mappingTestTransaction{connection: connection}, nil
}

func (connection mappingTestConnection) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	*connection.queries = append(*connection.queries, query)
	return driver.RowsAffected(1), nil
}

type mappingTestStatement struct {
	connection mappingTestConnection
	query      string
}

func (statement mappingTestStatement) Close() error { return nil }
func (mappingTestStatement) NumInput() int          { return -1 }
func (statement mappingTestStatement) Exec([]driver.Value) (driver.Result, error) {
	*statement.connection.queries = append(*statement.connection.queries, statement.query)
	return driver.RowsAffected(1), nil
}
func (mappingTestStatement) Query([]driver.Value) (driver.Rows, error) { return nil, nil }

type mappingTestTransaction struct {
	connection mappingTestConnection
}

func (mappingTestTransaction) Commit() error   { return nil }
func (mappingTestTransaction) Rollback() error { return nil }
