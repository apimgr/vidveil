// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

type mirrorJournalEntry struct {
	seq           int64
	table         string
	rowKey        string
	op            string
	rowData       sql.NullString
	baseUpdatedAt sql.NullString
	baseRow       sql.NullString
}

type journalReplayState struct {
	columns     []string
	keyColumns  []string
	keyValues   []any
	rowData     map[string]any
	baseRow     map[string]any
	remoteTable string
}

func (c *readCache) replayJournal(ctx context.Context, remote *sql.DB, databaseDriver Driver) (int, int, error) {
	replayed := 0
	conflicts := 0
	for {
		entry, exists, err := c.nextJournalEntry(ctx)
		if err != nil {
			return replayed, conflicts, err
		}
		if !exists {
			return replayed, conflicts, nil
		}
		state, err := c.prepareJournalReplay(ctx, entry, databaseDriver)
		if err != nil {
			return replayed, conflicts, err
		}
		remoteRow, conflict, err := c.applyJournalReplay(ctx, remote, databaseDriver, entry, state)
		if err != nil {
			return replayed, conflicts, err
		}
		if conflict {
			conflicts++
			c.auditJournalConflict(entry, state.columns, state.rowData, remoteRow)
		}
		if err := c.deleteJournalEntry(ctx, entry.seq); err != nil {
			return replayed, conflicts, err
		}
		replayed++
	}
}

func (c *readCache) prepareJournalReplay(ctx context.Context, entry mirrorJournalEntry, databaseDriver Driver) (journalReplayState, error) {
	if !cacheableTable(entry.table) {
		return journalReplayState{}, fmt.Errorf("journal references unsupported table %q", entry.table)
	}
	columns, err := c.tableColumns(ctx, entry.table)
	if err != nil {
		return journalReplayState{}, fmt.Errorf("inspect replay table %s: %w", entry.table, err)
	}
	keyColumns, err := c.primaryKeyColumns(ctx, entry.table)
	if err != nil {
		return journalReplayState{}, fmt.Errorf("inspect replay key for %s: %w", entry.table, err)
	}
	if len(columns) == 0 || len(keyColumns) == 0 {
		return journalReplayState{}, fmt.Errorf("journal table %s has no columns or primary key", entry.table)
	}
	key, err := decodeJournalObject(entry.rowKey)
	if err != nil {
		return journalReplayState{}, fmt.Errorf("decode journal key for %s: %w", entry.table, err)
	}
	keyValues, err := journalValues(keyColumns, key)
	if err != nil {
		return journalReplayState{}, fmt.Errorf("read journal key for %s: %w", entry.table, err)
	}
	rowData, err := decodeOptionalJournalObject(entry.rowData)
	if err != nil {
		return journalReplayState{}, fmt.Errorf("decode journal row for %s: %w", entry.table, err)
	}
	baseRow, err := decodeOptionalJournalObject(entry.baseRow)
	if err != nil {
		return journalReplayState{}, fmt.Errorf("decode journal base row for %s: %w", entry.table, err)
	}
	return journalReplayState{
		columns: columns, keyColumns: keyColumns, keyValues: keyValues,
		rowData: rowData, baseRow: baseRow, remoteTable: mapDatabaseName(entry.table, databaseDriver),
	}, nil
}

func (c *readCache) applyJournalReplay(ctx context.Context, remote *sql.DB, databaseDriver Driver, entry mirrorJournalEntry, state journalReplayState) (map[string]any, bool, error) {
	tx, err := remote.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, false, fmt.Errorf("begin journal replay transaction: %w", err)
	}
	remoteRow, rowExists, err := readRemoteJournalRow(ctx, tx, databaseDriver, state.remoteTable, state.columns, state.keyColumns, state.keyValues)
	if err != nil {
		_ = tx.Rollback()
		return nil, false, fmt.Errorf("read remote journal row %s: %w", entry.table, err)
	}
	alreadyApplied, conflict, err := classifyJournalReplay(entry, state, remoteRow, rowExists)
	if err != nil {
		_ = tx.Rollback()
		return nil, false, err
	}
	if !conflict && !alreadyApplied {
		if err := applyJournalEntry(ctx, tx, databaseDriver, state.remoteTable, entry, state.columns, state.keyColumns, state.keyValues, state.rowData); err != nil {
			_ = tx.Rollback()
			return nil, false, fmt.Errorf("apply journal entry %d: %w", entry.seq, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("commit journal entry %d: %w", entry.seq, err)
	}
	return remoteRow, conflict, nil
}

func classifyJournalReplay(entry mirrorJournalEntry, state journalReplayState, remoteRow map[string]any, rowExists bool) (bool, bool, error) {
	if entry.op == "insert" {
		if !rowExists {
			return false, false, nil
		}
		alreadyApplied := journalRowsEqual(state.columns, remoteRow, state.rowData)
		return alreadyApplied, !alreadyApplied, nil
	}
	if entry.op == "delete" && !rowExists {
		return true, false, nil
	}
	if !rowExists {
		return false, true, nil
	}
	alreadyApplied := entry.op != "delete" && journalRowsEqual(state.columns, remoteRow, state.rowData)
	if alreadyApplied {
		return true, false, nil
	}
	conflict, err := journalBaseConflicts(entry, state.columns, remoteRow, state.baseRow)
	if err != nil {
		return false, false, fmt.Errorf("compare journal base row %s: %w", entry.table, err)
	}
	return false, conflict, nil
}

func (c *readCache) nextJournalEntry(ctx context.Context) (mirrorJournalEntry, bool, error) {
	var entry mirrorJournalEntry
	err := c.readDB.QueryRowContext(ctx, `SELECT seq, table_name, row_key, op, row_data, base_updated_at, base_row FROM mirror_journal ORDER BY seq LIMIT 1`).Scan(
		&entry.seq, &entry.table, &entry.rowKey, &entry.op, &entry.rowData, &entry.baseUpdatedAt, &entry.baseRow,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return mirrorJournalEntry{}, false, nil
	}
	if err != nil {
		return mirrorJournalEntry{}, false, fmt.Errorf("read next mirror journal entry: %w", err)
	}
	return entry, true, nil
}

func decodeOptionalJournalObject(encoded sql.NullString) (map[string]any, error) {
	if !encoded.Valid {
		return nil, nil
	}
	return decodeJournalObject(encoded.String)
}

func journalValues(columns []string, row map[string]any) ([]any, error) {
	values := make([]any, len(columns))
	for index, column := range columns {
		value, exists := row[column]
		if !exists {
			return nil, fmt.Errorf("journal row is missing column %q", column)
		}
		values[index] = value
	}
	return values, nil
}

func readRemoteJournalRow(ctx context.Context, tx *sql.Tx, databaseDriver Driver, table string, columns, keyColumns []string, keyValues []any) (map[string]any, bool, error) {
	query := `SELECT ` + quoteIdentifiers(columns) + ` FROM ` + quoteIdentifier(table) + ` WHERE ` + keyPredicate(keyColumns)
	query = translateDatabaseQuery(query, databaseDriver)
	values := make([]any, len(columns))
	pointers := make([]any, len(columns))
	for index := range values {
		pointers[index] = &values[index]
	}
	err := tx.QueryRowContext(ctx, query, keyValues...).Scan(pointers...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	row := make(map[string]any, len(columns))
	for index, column := range columns {
		row[column] = values[index]
	}
	return row, true, nil
}

func journalBaseConflicts(entry mirrorJournalEntry, columns []string, remoteRow, baseRow map[string]any) (bool, error) {
	if baseRow == nil {
		return true, nil
	}
	updatedAt := ""
	for _, column := range columns {
		if strings.EqualFold(column, "updated_at") {
			updatedAt = column
			break
		}
	}
	if updatedAt != "" {
		if !entry.baseUpdatedAt.Valid {
			return !journalValuesEqual(remoteRow[updatedAt], nil), nil
		}
		return !journalValuesEqual(remoteRow[updatedAt], entry.baseUpdatedAt.String), nil
	}
	for _, column := range columns {
		if !journalValuesEqual(remoteRow[column], baseRow[column]) {
			return true, nil
		}
	}
	return false, nil
}

func journalRowsEqual(columns []string, remoteRow, writtenRow map[string]any) bool {
	if remoteRow == nil || writtenRow == nil {
		return remoteRow == nil && writtenRow == nil
	}
	for _, column := range columns {
		if !journalValuesEqual(remoteRow[column], writtenRow[column]) {
			return false
		}
	}
	return true
}

func journalValuesEqual(left, right any) bool {
	return reflect.DeepEqual(normalizeJournalComparison(left), normalizeJournalComparison(right))
}

func normalizeJournalComparison(value any) any {
	switch typed := value.(type) {
	case []byte:
		return string(typed)
	case time.Time:
		return typed.UTC().Format(time.RFC3339Nano)
	case int:
		return int64(typed)
	case int32:
		return int64(typed)
	case string:
		if integer, err := strconv.ParseInt(typed, 10, 64); err == nil {
			return integer
		}
		if parsed, err := time.Parse(time.RFC3339Nano, typed); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano)
		}
		return typed
	case uint:
		return uint64(typed)
	default:
		return value
	}
}

func applyJournalEntry(ctx context.Context, tx *sql.Tx, databaseDriver Driver, table string, entry mirrorJournalEntry, columns, keyColumns []string, keyValues []any, rowData map[string]any) error {
	query, args, err := journalEntryStatement(table, entry, columns, keyColumns, keyValues, rowData)
	if err != nil || query == "" {
		return err
	}
	result, err := tx.ExecContext(ctx, translateDatabaseQuery(query, databaseDriver), args...)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return fmt.Errorf("journal operation affected %d rows, want 1", affected)
	}
	return nil
}

func journalEntryStatement(table string, entry mirrorJournalEntry, columns, keyColumns []string, keyValues []any, rowData map[string]any) (string, []any, error) {
	switch entry.op {
	case "insert":
		values, err := journalValues(columns, rowData)
		if err != nil {
			return "", nil, err
		}
		query := `INSERT INTO ` + quoteIdentifier(table) + ` (` + quoteIdentifiers(columns) + `) VALUES (` + placeholders(len(columns)) + `)`
		return query, values, nil
	case "update":
		return journalUpdateStatement(table, columns, keyColumns, keyValues, rowData)
	case "delete":
		query := `DELETE FROM ` + quoteIdentifier(table) + ` WHERE ` + keyPredicate(keyColumns)
		return query, keyValues, nil
	default:
		return "", nil, fmt.Errorf("unsupported journal operation %q", entry.op)
	}
}

func journalUpdateStatement(table string, columns, keyColumns []string, keyValues []any, rowData map[string]any) (string, []any, error) {
	if rowData == nil {
		return "", nil, errors.New("update journal row is null")
	}
	keySet := make(map[string]bool, len(keyColumns))
	for _, column := range keyColumns {
		keySet[strings.ToLower(column)] = true
	}
	assignments := make([]string, 0, len(columns)-len(keyColumns))
	args := make([]any, 0, len(columns)-len(keyColumns)+len(keyValues))
	for _, column := range columns {
		if keySet[strings.ToLower(column)] {
			continue
		}
		value, exists := rowData[column]
		if !exists {
			return "", nil, fmt.Errorf("journal row is missing column %q", column)
		}
		assignments = append(assignments, quoteIdentifier(column)+" = ?")
		args = append(args, value)
	}
	if len(assignments) == 0 {
		return "", nil, nil
	}
	query := `UPDATE ` + quoteIdentifier(table) + ` SET ` + strings.Join(assignments, ", ") + ` WHERE ` + keyPredicate(keyColumns)
	args = append(args, keyValues...)
	return query, args, nil
}

func (c *readCache) auditJournalConflict(entry mirrorJournalEntry, columns []string, rowData, remoteRow map[string]any) {
	if c == nil {
		return
	}
	updatedAt := ""
	for _, column := range columns {
		if strings.EqualFold(column, "updated_at") {
			updatedAt = column
			break
		}
	}
	var localUpdatedAt, remoteUpdatedAt any
	if updatedAt != "" {
		if rowData != nil {
			localUpdatedAt = rowData[updatedAt]
		}
		if localUpdatedAt == nil && entry.baseUpdatedAt.Valid {
			localUpdatedAt = entry.baseUpdatedAt.String
		}
		if remoteRow != nil {
			remoteUpdatedAt = remoteRow[updatedAt]
		}
	}
	c.auditEvent("db.sync_conflict", map[string]interface{}{
		"table": entry.table, "row_key": entry.rowKey,
		"local_updated_at": localUpdatedAt, "remote_updated_at": remoteUpdatedAt,
	})
}

func (c *readCache) deleteJournalEntry(ctx context.Context, sequence int64) error {
	return c.app.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM mirror_journal WHERE seq=?`, sequence)
		if err != nil {
			return fmt.Errorf("remove committed journal entry %d: %w", sequence, err)
		}
		if affected, err := result.RowsAffected(); err != nil || affected != 1 {
			return fmt.Errorf("remove committed journal entry %d affected %d rows: %w", sequence, affected, err)
		}
		return nil
	})
}
