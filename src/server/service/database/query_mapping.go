// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

var createObjectNamePattern = regexp.MustCompile("(?i)\\bCREATE\\s+(?:UNIQUE\\s+)?(?:TABLE|INDEX)\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\"'`]?([a-z_][a-z0-9_]*)")
var pragmaTableInfoPattern = regexp.MustCompile("(?i)^\\s*PRAGMA\\s+table_info\\s*\\(\\s*[\"'`]?([a-z_][a-z0-9_]*)[\"'`]?\\s*\\)\\s*;?\\s*$")
var pragmaTableInfoFunctionPattern = regexp.MustCompile(`(?i)\b(?:pragma_table_info|pragma\.table_info)\s*\(\s*\?\s*\)`)
var pragmaTableInfoLiteralFunctionPattern = regexp.MustCompile(`(?i)\b(?:pragma_table_info|pragma\.table_info)\s*\(\s*['"]([a-z_][a-z0-9_]*)['"]\s*\)`)
var pragmaForeignKeyFunctionPattern = regexp.MustCompile(`(?i)\bpragma_foreign_key_list\s*\(\s*\?\s*\)`)
var sqliteMasterTableCountPattern = regexp.MustCompile(`(?is)^\s*SELECT\s+COUNT\(\*\)\s+FROM\s+sqlite_master\s+WHERE\s+type\s*=\s*'table'\s+AND\s+name\s*=\s*(\?|['"][a-z_][a-z0-9_]*['"])\s*;?\s*$`)

var (
	databaseObjectsOnce sync.Once
	databaseObjects     map[string]struct{}
)

// mapDatabaseName is the only place that applies the remote database prefix.
func mapDatabaseName(name string, databaseDriver Driver) string {
	if !isRemoteDriver(databaseDriver) || strings.HasPrefix(name, "srv_") {
		return name
	}
	return "srv_" + name
}

func isRemoteDriver(databaseDriver Driver) bool {
	switch normalizeDriver(databaseDriver) {
	case DriverLibSQL, DriverPostgres, DriverMySQL, DriverMSSQL:
		return true
	default:
		return false
	}
}

func databaseObjectNames() map[string]struct{} {
	databaseObjectsOnce.Do(func() {
		databaseObjects = make(map[string]struct{})
		for _, statement := range (&SchemaManager{}).getSQLiteDDL() {
			matches := createObjectNamePattern.FindAllStringSubmatch(statement, -1)
			for _, match := range matches {
				if len(match) > 1 {
					databaseObjects[strings.ToLower(match[1])] = struct{}{}
				}
			}
		}
		for _, name := range []string{
			"idx_favorites_owner_id", "idx_api_tokens_primary",
			"idx_api_tokens_hash", "idx_api_tokens_prefix", "idx_api_tokens_owner", "idx_api_tokens_active",
			"idx_api_tokens_public_id",
		} {
			databaseObjects[name] = struct{}{}
		}
	})
	return databaseObjects
}

func translateDatabaseQuery(query string, databaseDriver Driver) string {
	if !isRemoteDriver(databaseDriver) || query == "" {
		return query
	}
	query = translateRemoteMetadataQuery(query, databaseDriver)
	objects := databaseObjectNames()
	var translated strings.Builder
	translated.Grow(len(query) + 32)
	for index := 0; index < len(query); {
		if comment, end, ok := sqlCommentAt(query, index); ok {
			translated.WriteString(comment)
			index = end
			continue
		}
		character := query[index]
		switch {
		case character == '\'':
			literal, end := translateSQLStringLiteral(query, index, databaseDriver, objects)
			translated.WriteString(literal)
			index = end
		case isSQLQuotedIdentifier(character):
			identifier, end := translateSQLQuotedIdentifier(query, index, databaseDriver, objects)
			translated.WriteString(identifier)
			index = end
		case isSQLIdentifierStart(character):
			identifier, end := translateSQLIdentifier(query, index, databaseDriver, objects, translated.String())
			translated.WriteString(identifier)
			index = end
		default:
			translated.WriteByte(character)
			index++
		}
	}
	return translateSQLDialect(translated.String(), databaseDriver)
}

func sqlCommentAt(query string, index int) (string, int, bool) {
	if index+1 >= len(query) {
		return "", index, false
	}
	if query[index:index+2] == "--" {
		end := strings.IndexByte(query[index:], '\n')
		if end < 0 {
			return query[index:], len(query), true
		}
		end += index
		return query[index:end], end, true
	}
	if query[index:index+2] != "/*" {
		return "", index, false
	}
	end := strings.Index(query[index+2:], "*/")
	if end < 0 {
		return query[index:], len(query), true
	}
	end += index + 4
	return query[index:end], end, true
}

func translateSQLStringLiteral(query string, index int, databaseDriver Driver, objects map[string]struct{}) (string, int) {
	end := quotedSQLStringEnd(query, index, '\'')
	literal := query[index:end]
	if !isPragmaTableInfoArgument(query, index) {
		return literal, end
	}
	name := literal[1 : len(literal)-1]
	if _, ok := objects[strings.ToLower(name)]; ok {
		return "'" + mapDatabaseName(name, databaseDriver) + "'", end
	}
	return literal, end
}

func isSQLQuotedIdentifier(character byte) bool {
	return character == '"' || character == '`' || character == '['
}

func translateSQLQuotedIdentifier(query string, index int, databaseDriver Driver, objects map[string]struct{}) (string, int) {
	character := query[index]
	closing := character
	if character == '[' {
		closing = ']'
	}
	end := quotedSQLStringEnd(query, index, closing)
	name := query[index+1 : end-1]
	_, knownObject := objects[strings.ToLower(name)]
	isMSSQLObject := normalizeDriver(databaseDriver) == DriverMSSQL && strings.HasPrefix(strings.ToLower(name), "srv_")
	if !knownObject && !isMSSQLObject {
		return query[index:end], end
	}
	if normalizeDriver(databaseDriver) == DriverMSSQL {
		prefix := ""
		if !isDatabaseIndexName(name) && (index == 0 || query[index-1] != '.') {
			prefix = "dbo."
		}
		return prefix + mapDatabaseName(name, databaseDriver), end
	}
	return string(character) + mapDatabaseName(name, databaseDriver) + string(closing), end
}

func translateSQLIdentifier(query string, index int, databaseDriver Driver, objects map[string]struct{}, prefix string) (string, int) {
	end := index + 1
	for end < len(query) && isSQLIdentifierPart(query[end]) {
		end++
	}
	name := query[index:end]
	if isDialectReservedIdentifier(name, databaseDriver) && !isSQLKeyKeyword(prefix) && !isSQLTypeName(query, index, end, prefix) {
		if normalizeDriver(databaseDriver) == DriverMySQL {
			return "`" + strings.ToLower(name) + "`", end
		}
		return "[" + strings.ToLower(name) + "]", end
	}
	_, knownObject := objects[strings.ToLower(name)]
	isMSSQLObject := normalizeDriver(databaseDriver) == DriverMSSQL && strings.HasPrefix(strings.ToLower(name), "srv_")
	if !knownObject && !isMSSQLObject {
		return name, end
	}
	if normalizeDriver(databaseDriver) == DriverMSSQL && !isDatabaseIndexName(name) && (index == 0 || query[index-1] != '.') {
		return "dbo." + mapDatabaseName(name, databaseDriver), end
	}
	return mapDatabaseName(name, databaseDriver), end
}

func isDatabaseIndexName(name string) bool {
	name = strings.ToLower(name)
	return strings.HasPrefix(name, "idx_") || strings.HasPrefix(name, "srv_idx_")
}

func isSQLTypeName(query string, start, end int, prefix string) bool {
	if !strings.EqualFold(query[start:end], "timestamp") {
		return false
	}
	previous := strings.TrimSpace(prefix)
	if previous == "" || strings.HasSuffix(previous, "(") || strings.HasSuffix(previous, ",") {
		return false
	}
	next := strings.TrimSpace(query[end:])
	if next == "" {
		return false
	}
	if strings.HasPrefix(next, "(") {
		return true
	}
	if next[0] == ',' || next[0] == ')' {
		lastWord := strings.ToUpper(lastSQLWord(previous))
		return lastWord != "SELECT" && lastWord != "WHERE" && lastWord != "SET" && lastWord != "AND" && lastWord != "OR" && lastWord != "BY"
	}
	endWord := 0
	for endWord < len(next) && isSQLIdentifierPart(next[endWord]) {
		endWord++
	}
	if endWord == 0 {
		return false
	}
	switch strings.ToUpper(next[:endWord]) {
	case "NOT", "NULL", "DEFAULT", "PRIMARY", "UNIQUE", "REFERENCES", "CHECK", "COLLATE", "CONSTRAINT":
		return true
	default:
		return false
	}
}

func lastSQLWord(value string) string {
	end := len(value)
	start := end
	for start > 0 && isSQLIdentifierPart(value[start-1]) {
		start--
	}
	return value[start:end]
}

func isSQLKeyKeyword(prefix string) bool {
	prefix = strings.ToUpper(strings.TrimSpace(prefix))
	for _, keyword := range []string{"PRIMARY", "FOREIGN", "UNIQUE", "DUPLICATE"} {
		if strings.HasSuffix(prefix, keyword) {
			return true
		}
	}
	return false
}

func isDialectReservedIdentifier(name string, databaseDriver Driver) bool {
	name = strings.ToLower(name)
	switch normalizeDriver(databaseDriver) {
	case DriverMySQL:
		return name == "key" || name == "timestamp"
	case DriverMSSQL:
		return name == "key" || name == "timestamp"
	default:
		return false
	}
}

func translateRemoteMetadataQuery(query string, databaseDriver Driver) string {
	if normalizeDriver(databaseDriver) == DriverLibSQL {
		return query
	}
	if match := pragmaTableInfoPattern.FindStringSubmatch(query); len(match) == 2 {
		return remoteColumnInfoQuery(databaseDriver, "'"+mapDatabaseName(match[1], databaseDriver)+"'")
	}
	if pragmaTableInfoFunctionPattern.MatchString(query) {
		return pragmaTableInfoFunctionPattern.ReplaceAllString(query, pragmaTableInfoSubquery(databaseDriver, "?")+" AS pragma_table_info")
	}
	if pragmaForeignKeyFunctionPattern.MatchString(query) {
		return pragmaForeignKeyFunctionPattern.ReplaceAllString(query, remoteForeignKeySubquery(databaseDriver)+" AS pragma_foreign_key_list")
	}
	if match := pragmaTableInfoLiteralFunctionPattern.FindStringSubmatch(query); len(match) == 2 {
		name := "'" + mapDatabaseName(match[1], databaseDriver) + "'"
		return pragmaTableInfoLiteralFunctionPattern.ReplaceAllString(query, pragmaTableInfoSubquery(databaseDriver, name)+" AS pragma_table_info")
	}
	lower := strings.ToLower(strings.TrimSpace(query))
	if match := sqliteMasterTableCountPattern.FindStringSubmatch(query); len(match) == 2 {
		name := match[1]
		if name != "?" {
			name = strings.Trim(name, "\"'")
			name = "'" + mapDatabaseName(name, databaseDriver) + "'"
		}
		return "SELECT COUNT(*) FROM information_schema.tables WHERE table_name = " + name + remoteSchemaFilter(databaseDriver)
	}
	if strings.Contains(lower, "from sqlite_master where type = 'table'") && strings.Contains(lower, "name not like 'sqlite_%'") {
		return "SELECT table_name FROM information_schema.tables WHERE table_name LIKE 'srv_%'" + remoteSchemaFilter(databaseDriver)
	}
	if lower == "select sqlite_version()" {
		switch normalizeDriver(databaseDriver) {
		case DriverPostgres:
			return "SELECT version()"
		case DriverMySQL:
			return "SELECT VERSION()"
		case DriverMSSQL:
			return "SELECT @@VERSION"
		}
	}
	return query
}

func pragmaTableInfoSubquery(databaseDriver Driver, name string) string {
	query := remoteColumnInfoQuery(databaseDriver, name)
	if query == "" {
		return ""
	}
	return "(" + query + ")"
}

func remoteSchemaFilter(databaseDriver Driver) string {
	switch normalizeDriver(databaseDriver) {
	case DriverPostgres:
		return " AND table_schema = current_schema()"
	case DriverMySQL:
		return " AND table_schema = DATABASE()"
	case DriverMSSQL:
		return " AND table_schema = 'dbo'"
	default:
		return ""
	}
}

func remoteColumnInfoQuery(databaseDriver Driver, name string) string {
	switch normalizeDriver(databaseDriver) {
	case DriverPostgres:
		return "SELECT c.ordinal_position - 1 AS cid, c.column_name AS name, c.data_type AS type, CASE WHEN c.is_nullable = 'NO' THEN 1 ELSE 0 END AS notnull, c.column_default AS dflt_value, COALESCE(k.ordinal_position, 0) AS pk FROM information_schema.columns c LEFT JOIN information_schema.key_column_usage k ON k.table_schema = c.table_schema AND k.table_name = c.table_name AND k.column_name = c.column_name AND k.constraint_name IN (SELECT constraint_name FROM information_schema.table_constraints WHERE table_schema = c.table_schema AND table_name = c.table_name AND constraint_type = 'PRIMARY KEY') WHERE c.table_name = " + name + " AND c.table_schema = current_schema()"
	case DriverMySQL:
		return "SELECT c.ordinal_position - 1 AS cid, c.column_name AS name, c.data_type AS type, CASE WHEN c.is_nullable = 'NO' THEN 1 ELSE 0 END AS notnull, c.column_default AS dflt_value, COALESCE(k.ordinal_position, 0) AS pk FROM information_schema.columns c LEFT JOIN information_schema.key_column_usage k ON k.table_schema = c.table_schema AND k.table_name = c.table_name AND k.column_name = c.column_name AND k.constraint_name = 'PRIMARY' WHERE c.table_name = " + name + " AND c.table_schema = DATABASE()"
	case DriverMSSQL:
		return "SELECT c.ordinal_position - 1 AS cid, c.column_name AS name, c.data_type AS type, CASE WHEN c.is_nullable = 'NO' THEN 1 ELSE 0 END AS notnull, c.column_default AS dflt_value, COALESCE(k.ordinal_position, 0) AS pk FROM information_schema.columns c LEFT JOIN information_schema.key_column_usage k ON k.table_schema = c.table_schema AND k.table_name = c.table_name AND k.column_name = c.column_name AND k.constraint_name IN (SELECT constraint_name FROM information_schema.table_constraints WHERE table_schema = c.table_schema AND table_name = c.table_name AND constraint_type = 'PRIMARY KEY') WHERE c.table_name = " + name + " AND c.table_schema = 'dbo'"
	default:
		return ""
	}
}

func remoteForeignKeySubquery(databaseDriver Driver) string {
	switch normalizeDriver(databaseDriver) {
	case DriverPostgres:
		return "(SELECT 0 AS id, k.ordinal_position AS seq, k.referenced_table_name AS \"table\", k.column_name AS \"from\", k.referenced_column_name AS \"to\", r.update_rule AS on_update, r.delete_rule AS on_delete, 'NONE' AS match FROM information_schema.key_column_usage k JOIN information_schema.referential_constraints r ON r.constraint_schema = k.constraint_schema AND r.constraint_name = k.constraint_name WHERE k.table_name = ? AND k.table_schema = current_schema() AND k.referenced_table_name IS NOT NULL)"
	case DriverMySQL:
		return "(SELECT 0 AS id, k.ordinal_position AS seq, k.referenced_table_name AS \"table\", k.column_name AS \"from\", k.referenced_column_name AS \"to\", r.update_rule AS on_update, r.delete_rule AS on_delete, 'NONE' AS match FROM information_schema.key_column_usage k JOIN information_schema.referential_constraints r ON r.constraint_schema = k.constraint_schema AND r.constraint_name = k.constraint_name WHERE k.table_name = ? AND k.table_schema = DATABASE() AND k.referenced_table_name IS NOT NULL)"
	case DriverMSSQL:
		return "(SELECT fk.object_id AS id, fkc.constraint_column_id AS seq, rt.name AS \"table\", pc.name AS \"from\", rc.name AS \"to\", fk.update_referential_action_desc AS on_update, fk.delete_referential_action_desc AS on_delete, 'NONE' AS match FROM sys.foreign_keys fk JOIN sys.foreign_key_columns fkc ON fkc.constraint_object_id = fk.object_id JOIN sys.tables pt ON pt.object_id = fk.parent_object_id JOIN sys.columns pc ON pc.object_id = pt.object_id AND pc.column_id = fkc.parent_column_id JOIN sys.tables rt ON rt.object_id = fk.referenced_object_id JOIN sys.columns rc ON rc.object_id = rt.object_id AND rc.column_id = fkc.referenced_column_id WHERE pt.name = ? AND SCHEMA_NAME(pt.schema_id) = 'dbo')"
	default:
		return "(SELECT 0 AS id, 0 AS seq, 0 AS position, '' AS \"table\", '' AS \"from\", '' AS \"to\", '' AS on_update, '' AS on_delete, '' AS match WHERE 1 = 0)"
	}
}

func quotedSQLStringEnd(query string, start int, closing byte) int {
	for index := start + 1; index < len(query); index++ {
		if query[index] != closing {
			continue
		}
		if index+1 < len(query) && query[index+1] == closing {
			index++
			continue
		}
		return index + 1
	}
	return len(query)
}

func isPragmaTableInfoArgument(query string, quoteStart int) bool {
	prefix := strings.ToLower(strings.TrimSpace(query[:quoteStart]))
	return strings.HasSuffix(prefix, "pragma table_info(") || strings.HasSuffix(prefix, "pragma_table_info(")
}

func isSQLIdentifierStart(character byte) bool {
	return character == '_' || character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z'
}

func isSQLIdentifierPart(character byte) bool {
	return isSQLIdentifierStart(character) || character >= '0' && character <= '9'
}

type mappedLibSQLConnector struct {
	connector driver.Connector
	driver    driver.Driver
	url       string
}

func (connector mappedLibSQLConnector) Connect(ctx context.Context) (driver.Conn, error) {
	var connection driver.Conn
	var err error
	if connector.connector != nil {
		connection, err = connector.connector.Connect(ctx)
	} else {
		connection, err = connector.driver.Open(connector.url)
	}
	if err != nil {
		return nil, err
	}
	return mappedLibSQLConnection{Conn: connection}, nil
}

func (connector mappedLibSQLConnector) Driver() driver.Driver {
	if connector.connector != nil {
		return mappedLibSQLDriver{Driver: connector.connector.Driver()}
	}
	return mappedLibSQLDriver{Driver: connector.driver}
}

type mappedLibSQLDriver struct {
	driver.Driver
}

func (databaseDriver mappedLibSQLDriver) Open(name string) (driver.Conn, error) {
	connection, err := databaseDriver.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return mappedLibSQLConnection{Conn: connection}, nil
}

type mappedLibSQLConnection struct {
	driver.Conn
}

func (connection mappedLibSQLConnection) Prepare(query string) (driver.Stmt, error) {
	return connection.Conn.Prepare(translateDatabaseQuery(query, DriverLibSQL))
}

func (connection mappedLibSQLConnection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	query = translateDatabaseQuery(query, DriverLibSQL)
	if preparer, ok := connection.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return connection.Conn.Prepare(query)
}

func (connection mappedLibSQLConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := connection.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, options)
	}
	if options.Isolation != driver.IsolationLevel(sql.LevelDefault) || options.ReadOnly {
		return nil, errors.New("libsql driver does not support requested transaction options")
	}
	return nil, errors.New("libsql driver does not support transactions")
}

func (connection mappedLibSQLConnection) ExecContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Result, error) {
	executor, ok := connection.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return executor.ExecContext(ctx, translateDatabaseQuery(query, DriverLibSQL), arguments)
}

func (connection mappedLibSQLConnection) QueryContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := connection.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, translateDatabaseQuery(query, DriverLibSQL), arguments)
}

func (connection mappedLibSQLConnection) CheckNamedValue(argument *driver.NamedValue) error {
	checker, ok := connection.Conn.(driver.NamedValueChecker)
	if !ok {
		return driver.ErrSkip
	}
	return checker.CheckNamedValue(argument)
}

func (connection mappedLibSQLConnection) Ping(ctx context.Context) error {
	pinger, ok := connection.Conn.(driver.Pinger)
	if !ok {
		return nil
	}
	return pinger.Ping(ctx)
}

type mappedSQLConnector struct {
	driver    driver.Driver
	connector driver.Connector
	dsn       string
	typeID    Driver
}

func (connector mappedSQLConnector) Connect(ctx context.Context) (driver.Conn, error) {
	var connection driver.Conn
	var err error
	if connector.connector != nil {
		connection, err = connector.connector.Connect(ctx)
	} else {
		connection, err = connector.driver.Open(connector.dsn)
	}
	if err != nil {
		return nil, err
	}
	return mappedSQLConnection{Conn: connection, typeID: connector.typeID}, nil
}

func (connector mappedSQLConnector) Driver() driver.Driver {
	return mappedSQLDriver{Driver: connector.driver, dsn: connector.dsn, typeID: connector.typeID}
}

type mappedSQLDriver struct {
	driver.Driver
	dsn    string
	typeID Driver
}

func (databaseDriver mappedSQLDriver) Open(string) (driver.Conn, error) {
	connection, err := databaseDriver.Driver.Open(databaseDriver.dsn)
	if err != nil {
		return nil, err
	}
	return mappedSQLConnection{Conn: connection, typeID: databaseDriver.typeID}, nil
}

type mappedSQLConnection struct {
	driver.Conn
	typeID Driver
}

func (connection mappedSQLConnection) query(query string) string {
	return translateSQLPlaceholders(translateDatabaseQuery(query, connection.typeID), connection.typeID)
}

func (connection mappedSQLConnection) Prepare(query string) (driver.Stmt, error) {
	return connection.Conn.Prepare(connection.query(query))
}

func (connection mappedSQLConnection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	query = connection.query(query)
	if preparer, ok := connection.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return connection.Conn.Prepare(query)
}

func (connection mappedSQLConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := connection.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, options)
	}
	return nil, fmt.Errorf("database driver does not support context-aware transactions")
}

func (connection mappedSQLConnection) ExecContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Result, error) {
	executor, ok := connection.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return executor.ExecContext(ctx, connection.query(query), connection.metadataArguments(query, arguments))
}

func (connection mappedSQLConnection) QueryContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := connection.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, connection.query(query), connection.metadataArguments(query, arguments))
}

func (connection mappedSQLConnection) metadataArguments(query string, arguments []driver.NamedValue) []driver.NamedValue {
	lower := strings.ToLower(query)
	if !strings.Contains(lower, "pragma_table_info(?)") && !strings.Contains(lower, "pragma.table_info(?)") && !strings.Contains(lower, "pragma_foreign_key_list(?)") {
		return arguments
	}
	if len(arguments) == 0 {
		return arguments
	}
	copyArgs := append([]driver.NamedValue(nil), arguments...)
	if table, ok := copyArgs[0].Value.(string); ok {
		copyArgs[0].Value = mapDatabaseName(table, connection.typeID)
	}
	return copyArgs
}

func (connection mappedSQLConnection) CheckNamedValue(argument *driver.NamedValue) error {
	checker, ok := connection.Conn.(driver.NamedValueChecker)
	if !ok {
		return driver.ErrSkip
	}
	return checker.CheckNamedValue(argument)
}

func (connection mappedSQLConnection) Ping(ctx context.Context) error {
	pinger, ok := connection.Conn.(driver.Pinger)
	if !ok {
		return nil
	}
	return pinger.Ping(ctx)
}

func translateSQLPlaceholders(query string, databaseDriver Driver) string {
	if databaseDriver != DriverPostgres && databaseDriver != DriverMSSQL {
		return query
	}
	var translated strings.Builder
	translated.Grow(len(query) + 8)
	argument := 0
	for index := 0; index < len(query); {
		if next, copied := copySQLCommentOrQuotedValue(query, index, &translated); copied {
			index = next
			continue
		}
		if query[index] == '?' {
			argument++
			if databaseDriver == DriverPostgres {
				fmt.Fprintf(&translated, "$%d", argument)
			} else {
				fmt.Fprintf(&translated, "@p%d", argument)
			}
			index++
			continue
		}
		translated.WriteByte(query[index])
		index++
	}
	return translated.String()
}

func copySQLCommentOrQuotedValue(query string, index int, translated *strings.Builder) (int, bool) {
	if index+1 < len(query) && query[index:index+2] == "--" {
		end := strings.IndexByte(query[index:], '\n')
		return copySQLComment(query, index, end, translated)
	}
	if index+1 < len(query) && query[index:index+2] == "/*" {
		end := strings.Index(query[index+2:], "*/")
		if end >= 0 {
			end += 4
		}
		return copySQLComment(query, index, end, translated)
	}
	character := query[index]
	if character != '\'' && character != '"' && character != '`' {
		return index, false
	}
	end := quotedSQLStringEnd(query, index, character)
	translated.WriteString(query[index:end])
	return end, true
}

func copySQLComment(query string, index, relativeEnd int, translated *strings.Builder) (int, bool) {
	if relativeEnd < 0 {
		translated.WriteString(query[index:])
		return len(query), true
	}
	end := index + relativeEnd
	translated.WriteString(query[index:end])
	return end, true
}
