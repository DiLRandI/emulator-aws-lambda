package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	_ "modernc.org/sqlite"

	"emulator-aws-lambda/internal/model"
)

type Store struct {
	db *sql.DB
}

func Open(dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Init(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS functions (
			function_name TEXT PRIMARY KEY,
			function_arn TEXT NOT NULL UNIQUE,
			logical_id TEXT NOT NULL DEFAULT '',
			backend_type TEXT NOT NULL,
			backend_target TEXT NOT NULL,
			runtime TEXT NOT NULL DEFAULT '',
			handler TEXT NOT NULL DEFAULT '',
			role_arn TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			package_type TEXT NOT NULL DEFAULT 'Zip',
			timeout_seconds INTEGER NOT NULL,
			memory_size INTEGER NOT NULL,
			source_kind TEXT NOT NULL DEFAULT '',
			source_path TEXT NOT NULL DEFAULT '',
			last_modified_unix INTEGER NOT NULL,
			created_at_unix INTEGER NOT NULL,
			updated_at_unix INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS event_source_mappings (
			uuid TEXT PRIMARY KEY,
			function_name TEXT NOT NULL,
			function_arn TEXT NOT NULL,
			event_source_arn TEXT NOT NULL,
			queue_url TEXT NOT NULL,
			batch_size INTEGER NOT NULL,
			maximum_batching_window_seconds INTEGER NOT NULL,
			enabled INTEGER NOT NULL,
			function_response_types_json TEXT NOT NULL,
			destination_on_failure_arn TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			state_transition_reason TEXT NOT NULL DEFAULT '',
			last_processing_result TEXT NOT NULL DEFAULT '',
			queue_visibility_timeout_seconds INTEGER NOT NULL DEFAULT 0,
			fifo INTEGER NOT NULL DEFAULT 0,
			created_at_unix INTEGER NOT NULL,
			updated_at_unix INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_event_source_mappings_function_name ON event_source_mappings(function_name)`,
		`CREATE INDEX IF NOT EXISTS idx_event_source_mappings_event_source_arn ON event_source_mappings(event_source_arn)`,
		`CREATE TABLE IF NOT EXISTS poller_leases (
			mapping_uuid TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL,
			lease_expires_at_unix INTEGER NOT NULL,
			last_renewed_at_unix INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS invocation_failures (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			mapping_uuid TEXT NOT NULL,
			function_arn TEXT NOT NULL,
			event_source_arn TEXT NOT NULL,
			destination_arn TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			error_type TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			request_id TEXT NOT NULL DEFAULT '',
			message_id TEXT NOT NULL DEFAULT '',
			receive_count INTEGER NOT NULL DEFAULT 0,
			payload_json TEXT NOT NULL,
			created_at_unix INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_invocation_failures_mapping_uuid ON invocation_failures(mapping_uuid, id DESC)`,
	}

	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ReplaceFunctionsForSource(ctx context.Context, sourceKind, sourcePath string, functions []model.Function) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM functions WHERE source_kind = ? AND source_path = ?`, sourceKind, sourcePath); err != nil {
		return err
	}
	for _, function := range functions {
		if err := upsertFunctionTx(ctx, tx, function); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpsertFunction(ctx context.Context, function model.Function) (model.Function, error) {
	if function.CreatedAt.IsZero() {
		function.CreatedAt = time.Now().UTC()
	}
	if function.UpdatedAt.IsZero() {
		function.UpdatedAt = function.CreatedAt
	}
	if function.LastModified.IsZero() {
		function.LastModified = function.UpdatedAt
	}
	if err := upsertFunctionTx(ctx, s.db, function); err != nil {
		return model.Function{}, err
	}
	stored, _, err := s.GetFunctionByName(ctx, function.FunctionName)
	return stored, err
}

func upsertFunctionTx(ctx context.Context, exec sqlExecutor, function model.Function) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO functions (
			function_name, function_arn, logical_id, backend_type, backend_target, runtime, handler,
			role_arn, description, package_type, timeout_seconds, memory_size, source_kind, source_path,
			last_modified_unix, created_at_unix, updated_at_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(function_name) DO UPDATE SET
			function_arn = excluded.function_arn,
			logical_id = excluded.logical_id,
			backend_type = excluded.backend_type,
			backend_target = excluded.backend_target,
			runtime = excluded.runtime,
			handler = excluded.handler,
			role_arn = excluded.role_arn,
			description = excluded.description,
			package_type = excluded.package_type,
			timeout_seconds = excluded.timeout_seconds,
			memory_size = excluded.memory_size,
			source_kind = excluded.source_kind,
			source_path = excluded.source_path,
			last_modified_unix = excluded.last_modified_unix,
			updated_at_unix = excluded.updated_at_unix
	`,
		function.FunctionName,
		function.FunctionArn,
		function.LogicalID,
		function.BackendType,
		function.BackendTarget,
		function.Runtime,
		function.Handler,
		function.Role,
		function.Description,
		function.PackageType,
		function.Timeout,
		function.MemorySize,
		function.SourceKind,
		function.SourcePath,
		function.LastModified.Unix(),
		function.CreatedAt.Unix(),
		function.UpdatedAt.Unix(),
	)
	return err
}

func (s *Store) ListFunctions(ctx context.Context, limit int, marker string) ([]model.Function, string, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT function_name, function_arn, logical_id, backend_type, backend_target, runtime, handler,
			role_arn, description, package_type, timeout_seconds, memory_size, source_kind, source_path,
			last_modified_unix, created_at_unix, updated_at_unix
		FROM functions
		WHERE function_name > ?
		ORDER BY function_name
		LIMIT ?
	`, marker, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	functions, err := scanFunctions(rows)
	if err != nil {
		return nil, "", err
	}
	nextMarker := ""
	if len(functions) > limit {
		nextMarker = functions[limit].FunctionName
		functions = functions[:limit]
	}
	return functions, nextMarker, nil
}

func (s *Store) GetFunctionByName(ctx context.Context, name string) (model.Function, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT function_name, function_arn, logical_id, backend_type, backend_target, runtime, handler,
			role_arn, description, package_type, timeout_seconds, memory_size, source_kind, source_path,
			last_modified_unix, created_at_unix, updated_at_unix
		FROM functions
		WHERE function_name = ?
	`, name)
	function, ok, err := scanFunctionRow(row)
	return function, ok, err
}

func (s *Store) GetFunctionByARN(ctx context.Context, arn string) (model.Function, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT function_name, function_arn, logical_id, backend_type, backend_target, runtime, handler,
			role_arn, description, package_type, timeout_seconds, memory_size, source_kind, source_path,
			last_modified_unix, created_at_unix, updated_at_unix
		FROM functions
		WHERE function_arn = ?
	`, arn)
	function, ok, err := scanFunctionRow(row)
	return function, ok, err
}

func (s *Store) CreateEventSourceMapping(ctx context.Context, mapping model.EventSourceMapping) (model.EventSourceMapping, error) {
	rawResponseTypes, err := json.Marshal(mapping.FunctionResponseTypes)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO event_source_mappings (
			uuid, function_name, function_arn, event_source_arn, queue_url, batch_size,
			maximum_batching_window_seconds, enabled, function_response_types_json,
			destination_on_failure_arn, state, state_transition_reason, last_processing_result,
			queue_visibility_timeout_seconds, fifo, created_at_unix, updated_at_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		mapping.UUID,
		mapping.FunctionName,
		mapping.FunctionArn,
		mapping.EventSourceArn,
		mapping.QueueURL,
		mapping.BatchSize,
		mapping.MaximumBatchingWindowInSeconds,
		boolToInt(mapping.Enabled),
		string(rawResponseTypes),
		mapping.DestinationOnFailureArn,
		mapping.State,
		mapping.StateTransitionReason,
		mapping.LastProcessingResult,
		mapping.QueueVisibilityTimeoutSeconds,
		boolToInt(mapping.FIFO),
		mapping.CreatedAt.Unix(),
		mapping.UpdatedAt.Unix(),
	)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	stored, _, err := s.GetEventSourceMapping(ctx, mapping.UUID)
	return stored, err
}

func (s *Store) UpdateEventSourceMapping(ctx context.Context, mapping model.EventSourceMapping) error {
	rawResponseTypes, err := json.Marshal(mapping.FunctionResponseTypes)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE event_source_mappings
		SET function_name = ?, function_arn = ?, event_source_arn = ?, queue_url = ?, batch_size = ?,
			maximum_batching_window_seconds = ?, enabled = ?, function_response_types_json = ?,
			destination_on_failure_arn = ?, state = ?, state_transition_reason = ?, last_processing_result = ?,
			queue_visibility_timeout_seconds = ?, fifo = ?, updated_at_unix = ?
		WHERE uuid = ?
	`,
		mapping.FunctionName,
		mapping.FunctionArn,
		mapping.EventSourceArn,
		mapping.QueueURL,
		mapping.BatchSize,
		mapping.MaximumBatchingWindowInSeconds,
		boolToInt(mapping.Enabled),
		string(rawResponseTypes),
		mapping.DestinationOnFailureArn,
		mapping.State,
		mapping.StateTransitionReason,
		mapping.LastProcessingResult,
		mapping.QueueVisibilityTimeoutSeconds,
		boolToInt(mapping.FIFO),
		mapping.UpdatedAt.Unix(),
		mapping.UUID,
	)
	return err
}

func (s *Store) UpdateEventSourceMappingState(ctx context.Context, uuid, state, transitionReason, lastProcessingResult string, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE event_source_mappings
		SET state = ?, state_transition_reason = ?, last_processing_result = ?, updated_at_unix = ?
		WHERE uuid = ?
	`, state, transitionReason, lastProcessingResult, updatedAt.Unix(), uuid)
	return err
}

func (s *Store) GetEventSourceMapping(ctx context.Context, uuid string) (model.EventSourceMapping, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT uuid, function_name, function_arn, event_source_arn, queue_url, batch_size,
			maximum_batching_window_seconds, enabled, function_response_types_json,
			destination_on_failure_arn, state, state_transition_reason, last_processing_result,
			queue_visibility_timeout_seconds, fifo, created_at_unix, updated_at_unix
		FROM event_source_mappings
		WHERE uuid = ?
	`, uuid)
	mapping, ok, err := scanEventSourceMappingRow(row)
	return mapping, ok, err
}

func (s *Store) ListEventSourceMappings(ctx context.Context, limit int, marker, functionName, eventSourceARN string) ([]model.EventSourceMapping, string, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT uuid, function_name, function_arn, event_source_arn, queue_url, batch_size,
			maximum_batching_window_seconds, enabled, function_response_types_json,
			destination_on_failure_arn, state, state_transition_reason, last_processing_result,
			queue_visibility_timeout_seconds, fifo, created_at_unix, updated_at_unix
		FROM event_source_mappings
		WHERE uuid > ?
			AND (? = '' OR function_name = ?)
			AND (? = '' OR event_source_arn = ?)
		ORDER BY uuid
		LIMIT ?
	`, marker, functionName, functionName, eventSourceARN, eventSourceARN, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	mappings, err := scanEventSourceMappings(rows)
	if err != nil {
		return nil, "", err
	}
	nextMarker := ""
	if len(mappings) > limit {
		nextMarker = mappings[limit].UUID
		mappings = mappings[:limit]
	}
	return mappings, nextMarker, nil
}

func (s *Store) ListEnabledEventSourceMappings(ctx context.Context) ([]model.EventSourceMapping, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT uuid, function_name, function_arn, event_source_arn, queue_url, batch_size,
			maximum_batching_window_seconds, enabled, function_response_types_json,
			destination_on_failure_arn, state, state_transition_reason, last_processing_result,
			queue_visibility_timeout_seconds, fifo, created_at_unix, updated_at_unix
		FROM event_source_mappings
		WHERE enabled = 1
		ORDER BY uuid
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEventSourceMappings(rows)
}

func (s *Store) DeleteEventSourceMapping(ctx context.Context, uuid string) (model.EventSourceMapping, bool, error) {
	mapping, ok, err := s.GetEventSourceMapping(ctx, uuid)
	if err != nil || !ok {
		return model.EventSourceMapping{}, ok, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.EventSourceMapping{}, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM poller_leases WHERE mapping_uuid = ?`, uuid); err != nil {
		return model.EventSourceMapping{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_source_mappings WHERE uuid = ?`, uuid); err != nil {
		return model.EventSourceMapping{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return model.EventSourceMapping{}, false, err
	}
	return mapping, true, nil
}

func (s *Store) AcquirePollerLease(ctx context.Context, mappingUUID, ownerID string, ttl time.Duration, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var currentOwner string
	var leaseExpiresAt int64
	err = tx.QueryRowContext(ctx, `SELECT owner_id, lease_expires_at_unix FROM poller_leases WHERE mapping_uuid = ?`, mappingUUID).Scan(&currentOwner, &leaseExpiresAt)
	switch {
	case err == sql.ErrNoRows:
		_, err = tx.ExecContext(ctx, `
			INSERT INTO poller_leases (mapping_uuid, owner_id, lease_expires_at_unix, last_renewed_at_unix)
			VALUES (?, ?, ?, ?)
		`, mappingUUID, ownerID, now.Add(ttl).Unix(), now.Unix())
		if err != nil {
			return false, err
		}
	case err != nil:
		return false, err
	default:
		if currentOwner != ownerID && leaseExpiresAt > now.Unix() {
			return false, nil
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE poller_leases
			SET owner_id = ?, lease_expires_at_unix = ?, last_renewed_at_unix = ?
			WHERE mapping_uuid = ?
		`, ownerID, now.Add(ttl).Unix(), now.Unix(), mappingUUID)
		if err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) RenewPollerLease(ctx context.Context, mappingUUID, ownerID string, ttl time.Duration, now time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE poller_leases
		SET lease_expires_at_unix = ?, last_renewed_at_unix = ?
		WHERE mapping_uuid = ? AND owner_id = ?
	`, now.Add(ttl).Unix(), now.Unix(), mappingUUID, ownerID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

func (s *Store) ReleasePollerLease(ctx context.Context, mappingUUID, ownerID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM poller_leases WHERE mapping_uuid = ? AND owner_id = ?`, mappingUUID, ownerID)
	return err
}

func (s *Store) InsertFailureRecord(ctx context.Context, record model.FailureRecord) (model.FailureRecord, error) {
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now().UTC()
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO invocation_failures (
			mapping_uuid, function_arn, event_source_arn, destination_arn, outcome,
			error_type, error_message, request_id, message_id, receive_count, payload_json, created_at_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		record.MappingUUID,
		record.FunctionArn,
		record.EventSourceArn,
		record.DestinationArn,
		record.Outcome,
		record.ErrorType,
		record.ErrorMessage,
		record.RequestID,
		record.MessageID,
		record.ReceiveCount,
		record.PayloadJSON,
		record.CreatedAt.Unix(),
	)
	if err != nil {
		return model.FailureRecord{}, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return model.FailureRecord{}, err
	}
	record.ID = id
	return record, nil
}

func (s *Store) ListFailureRecords(ctx context.Context, limit int, mappingUUID string) ([]model.FailureRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, mapping_uuid, function_arn, event_source_arn, destination_arn, outcome,
			error_type, error_message, request_id, message_id, receive_count, payload_json, created_at_unix
		FROM invocation_failures
		WHERE (? = '' OR mapping_uuid = ?)
		ORDER BY id DESC
		LIMIT ?
	`, mappingUUID, mappingUUID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []model.FailureRecord
	for rows.Next() {
		var record model.FailureRecord
		var createdAtUnix int64
		if err := rows.Scan(
			&record.ID,
			&record.MappingUUID,
			&record.FunctionArn,
			&record.EventSourceArn,
			&record.DestinationArn,
			&record.Outcome,
			&record.ErrorType,
			&record.ErrorMessage,
			&record.RequestID,
			&record.MessageID,
			&record.ReceiveCount,
			&record.PayloadJSON,
			&createdAtUnix,
		); err != nil {
			return nil, err
		}
		record.CreatedAt = time.Unix(createdAtUnix, 0).UTC()
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func scanFunctions(rows *sql.Rows) ([]model.Function, error) {
	var functions []model.Function
	for rows.Next() {
		var function model.Function
		var lastModifiedUnix, createdAtUnix, updatedAtUnix int64
		if err := rows.Scan(
			&function.FunctionName,
			&function.FunctionArn,
			&function.LogicalID,
			&function.BackendType,
			&function.BackendTarget,
			&function.Runtime,
			&function.Handler,
			&function.Role,
			&function.Description,
			&function.PackageType,
			&function.Timeout,
			&function.MemorySize,
			&function.SourceKind,
			&function.SourcePath,
			&lastModifiedUnix,
			&createdAtUnix,
			&updatedAtUnix,
		); err != nil {
			return nil, err
		}
		function.LastModified = time.Unix(lastModifiedUnix, 0).UTC()
		function.CreatedAt = time.Unix(createdAtUnix, 0).UTC()
		function.UpdatedAt = time.Unix(updatedAtUnix, 0).UTC()
		functions = append(functions, function)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return functions, nil
}

func scanFunctionRow(row *sql.Row) (model.Function, bool, error) {
	var function model.Function
	var lastModifiedUnix, createdAtUnix, updatedAtUnix int64
	err := row.Scan(
		&function.FunctionName,
		&function.FunctionArn,
		&function.LogicalID,
		&function.BackendType,
		&function.BackendTarget,
		&function.Runtime,
		&function.Handler,
		&function.Role,
		&function.Description,
		&function.PackageType,
		&function.Timeout,
		&function.MemorySize,
		&function.SourceKind,
		&function.SourcePath,
		&lastModifiedUnix,
		&createdAtUnix,
		&updatedAtUnix,
	)
	if err == sql.ErrNoRows {
		return model.Function{}, false, nil
	}
	if err != nil {
		return model.Function{}, false, err
	}
	function.LastModified = time.Unix(lastModifiedUnix, 0).UTC()
	function.CreatedAt = time.Unix(createdAtUnix, 0).UTC()
	function.UpdatedAt = time.Unix(updatedAtUnix, 0).UTC()
	return function, true, nil
}

func scanEventSourceMappings(rows *sql.Rows) ([]model.EventSourceMapping, error) {
	var mappings []model.EventSourceMapping
	for rows.Next() {
		mapping, err := scanEventSourceMapping(rows)
		if err != nil {
			return nil, err
		}
		mappings = append(mappings, mapping)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return mappings, nil
}

func scanEventSourceMappingRow(row *sql.Row) (model.EventSourceMapping, bool, error) {
	mapping, err := scanEventSourceMapping(row)
	if err == sql.ErrNoRows {
		return model.EventSourceMapping{}, false, nil
	}
	if err != nil {
		return model.EventSourceMapping{}, false, err
	}
	return mapping, true, nil
}

type rowScanner interface {
	Scan(...any) error
}

func scanEventSourceMapping(scanner rowScanner) (model.EventSourceMapping, error) {
	var mapping model.EventSourceMapping
	var functionResponseTypesJSON string
	var enabledInt, fifoInt int
	var createdAtUnix, updatedAtUnix int64
	err := scanner.Scan(
		&mapping.UUID,
		&mapping.FunctionName,
		&mapping.FunctionArn,
		&mapping.EventSourceArn,
		&mapping.QueueURL,
		&mapping.BatchSize,
		&mapping.MaximumBatchingWindowInSeconds,
		&enabledInt,
		&functionResponseTypesJSON,
		&mapping.DestinationOnFailureArn,
		&mapping.State,
		&mapping.StateTransitionReason,
		&mapping.LastProcessingResult,
		&mapping.QueueVisibilityTimeoutSeconds,
		&fifoInt,
		&createdAtUnix,
		&updatedAtUnix,
	)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	mapping.Enabled = enabledInt == 1
	mapping.FIFO = fifoInt == 1
	if functionResponseTypesJSON != "" {
		if err := json.Unmarshal([]byte(functionResponseTypesJSON), &mapping.FunctionResponseTypes); err != nil {
			return model.EventSourceMapping{}, err
		}
	}
	mapping.CreatedAt = time.Unix(createdAtUnix, 0).UTC()
	mapping.UpdatedAt = time.Unix(updatedAtUnix, 0).UTC()
	return mapping, nil
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
