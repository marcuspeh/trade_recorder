// Package migrations embeds the service's numbered, forward-only SQL
// migrations and applies them to MySQL.
//
// Migration files are named NNN_name.sql (for example
// 001_initial_schema.sql), where the numeric prefix is the version. Files
// are discovered from the embedded filesystem and applied in ascending
// version order; only files whose version is not yet recorded in
// schema_migrations are executed. Re-running with no new files is a no-op.
//
// The runner owns the schema_migrations table
// (version, checksum, applied_at), creating it if missing. Each applied
// migration's checksum is the SHA-256 hex digest of the raw file bytes.
// Before applying anything the runner verifies every recorded row:
//
//   - an applied version whose checksum differs from the embedded file is a
//     fatal error (the migration files are immutable once applied);
//   - an applied version with no corresponding embedded file is also a fatal
//     error, because a binary older than the database schema must not run.
//
// MySQL implicitly commits DDL, so a migration is not transactional. The
// runner executes each statement in a file separately (the driver's
// multiStatements mode is not required) and writes the schema_migrations row
// only after every statement succeeds. If a migration fails partway, its
// version is not recorded; schema-only migrations use CREATE TABLE IF NOT
// EXISTS so a corrected retry can complete cleanly.
//
// Foreign keys use ON DELETE RESTRICT: ledger rows are soft-deleted and
// trackers are never physically deleted, so physical deletion should fail
// rather than cascade away history.
package migrations
