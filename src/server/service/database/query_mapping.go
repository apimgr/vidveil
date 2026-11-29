// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"sync"
)

var createObjectNamePattern = regexp.MustCompile("(?i)\\bCREATE\\s+(?:UNIQUE\\s+)?(?:TABLE|INDEX)\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\"'`]?([a-z_][a-z0-9_]*)")

var (
	databaseObjectsOnce sync.Once
	databaseObjects     map[string]struct{}
)

// mapDatabaseName is the only place that applies the remote database prefix.
func mapDatabaseName(name string, databaseDriver Driver) string {
	if normalizeDriver(databaseDriver) != DriverLibSQL || strings.HasPrefix(name, "srv_") {
		return name
	}
	return "srv_" + name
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
			"rate_limit_counters", "idx_rate_limit_counters_window", "idx_rate_limit_counters_global",
			"scheduled_tasks", "task_history", "idx_favorites_owner_id", "idx_api_tokens_primary",
			"idx_api_tokens_hash", "idx_api_tokens_prefix", "idx_api_tokens_owner", "idx_api_tokens_active",
			"idx_api_tokens_public_id",
		} {
			databaseObjects[name] = struct{}{}
		}
	})
	return databaseObjects
}

func translateDatabaseQuery(query string, databaseDriver Driver) string {
	if normalizeDriver(databaseDriver) != DriverLibSQL || query == "" {
		return query
	}
	objects := databaseObjectNames()
	var translated strings.Builder
	translated.Grow(len(query) + 32)
	for index := 0; index < len(query); {
		if index+1 < len(query) && query[index:index+2] == "--" {
			end := strings.IndexByte(query[index:], '\n')
			if end < 0 {
				translated.WriteString(query[index:])
				break
			}
			end += index
			translated.WriteString(query[index:end])
			index = end
			continue
		}
		if index+1 < len(query) && query[index:index+2] == "/*" {
			end := strings.Index(query[index+2:], "*/")
			if end < 0 {
				translated.WriteString(query[index:])
				break
			}
			end += index + 4
			translated.WriteString(query[index:end])
			index = end
			continue
		}
		character := query[index]
		if character == '\'' {
			end := quotedSQLStringEnd(query, index, '\'')
			literal := query[index:end]
			if isPragmaTableInfoArgument(query, index) {
				name := literal[1 : len(literal)-1]
				if _, ok := objects[strings.ToLower(name)]; ok {
					literal = "'" + mapDatabaseName(name, databaseDriver) + "'"
				}
			}
			translated.WriteString(literal)
			index = end
			continue
		}
		if character == '"' || character == '`' || character == '[' {
			closing := character
			if character == '[' {
				closing = ']'
			}
			end := quotedSQLStringEnd(query, index, closing)
			name := query[index+1 : end-1]
			if _, ok := objects[strings.ToLower(name)]; ok {
				translated.WriteByte(character)
				translated.WriteString(mapDatabaseName(name, databaseDriver))
				translated.WriteByte(closing)
			} else {
				translated.WriteString(query[index:end])
			}
			index = end
			continue
		}
		if isSQLIdentifierStart(character) {
			end := index + 1
			for end < len(query) && isSQLIdentifierPart(query[end]) {
				end++
			}
			name := query[index:end]
			if _, ok := objects[strings.ToLower(name)]; ok {
				translated.WriteString(mapDatabaseName(name, databaseDriver))
			} else {
				translated.WriteString(name)
			}
			index = end
			continue
		}
		translated.WriteByte(character)
		index++
	}
	return translated.String()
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
	driver driver.Driver
	url    string
}

func (connector mappedLibSQLConnector) Connect(context.Context) (driver.Conn, error) {
	connection, err := connector.driver.Open(connector.url)
	if err != nil {
		return nil, err
	}
	return mappedLibSQLConnection{Conn: connection}, nil
}

func (connector mappedLibSQLConnector) Driver() driver.Driver {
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
