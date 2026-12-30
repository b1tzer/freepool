package main

// SQL metadata store: one implementation for SQLite, MySQL and
// PostgreSQL over database/sql. The only dialect differences are
// placeholders (? vs $1..$n), DDL, and the upsert statement; all
// queries are otherwise identical, so behavior is the same on every
// SQL backend.
//
// SQLite keeps its original schema and migration path verbatim (an
// existing freepool.db must keep working). MySQL/PostgreSQL schemas
// mirror it, plus an `ord` column on backends: SQLite preserves
// backends.json insertion order via rowid, which other databases do
// not have, so SQL stores outside SQLite order by `ord` instead.
//
// Drivers are pure Go (no cgo): modernc.org/sqlite, go-sql-driver/
// mysql, lib/pq. The static binary stays cgo-free.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

// sqlDialect identifies one of the three SQL backends.
type sqlDialect string

const (
	dialectSQLite   sqlDialect = "sqlite"
	dialectMySQL    sqlDialect = "mysql"
	dialectPostgres sqlDialect = "postgres"
)

// q rewrites "?" placeholders to the dialect's form. SQLite and MySQL
// use "?" as-is; PostgreSQL needs $1, $2, ... in order of appearance.
func (d sqlDialect) q(query string) string {
	if d != dialectPostgres {
		return query
	}
	var b strings.Builder
	n := 0
	for _, c := range query {
		if c == '?' {
			n++
			fmt.Fprintf(&b, "$%d", n)
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// orderBy returns the ORDER BY clause that preserves backends.json
// insertion order for this dialect.
func (d sqlDialect) orderBy() string {
	if d == dialectSQLite {
		return "ORDER BY rowid"
	}
	return "ORDER BY ord"
}

// ddl returns the CREATE TABLE statements for the dialect.
func (d sqlDialect) ddl() []string {
	switch d {
	case dialectMySQL:
		return []string{`
			CREATE TABLE IF NOT EXISTS backends(
				name VARCHAR(255) PRIMARY KEY, endpoint TEXT, bucket TEXT,
				region TEXT, capacity_bytes BIGINT, public_endpoint TEXT, ord INT)`,
			`CREATE TABLE IF NOT EXISTS files(
				id VARCHAR(64) PRIMARY KEY, name TEXT, folder_id VARCHAR(64) NOT NULL DEFAULT '',
				size BIGINT,
				sha256 VARCHAR(64), content_type TEXT, backend VARCHAR(255),
				bucket TEXT, obj_key TEXT, status VARCHAR(32),
				starred TINYINT NOT NULL DEFAULT 0,
				created_at BIGINT, updated_at BIGINT, version INT DEFAULT 1,
				expires_at BIGINT, deleted_at BIGINT,
				overwrite_snapshot TEXT,
				INDEX idx_files_backend_status (backend, status),
				INDEX idx_files_sha (sha256, size),
				INDEX idx_files_deleted (status, deleted_at),
				INDEX idx_files_folder (folder_id))`,
			`CREATE TABLE IF NOT EXISTS folders(
				id VARCHAR(64) PRIMARY KEY, parent_id VARCHAR(64) NOT NULL DEFAULT '',
				name VARCHAR(255) NOT NULL, starred TINYINT NOT NULL DEFAULT 0,
				created_at BIGINT, updated_at BIGINT,
				UNIQUE KEY uniq_parent_name (parent_id, name),
				INDEX idx_folders_parent (parent_id))`,
			`CREATE TABLE IF NOT EXISTS audit_log(
				id BIGINT AUTO_INCREMENT PRIMARY KEY, ts BIGINT,
				action VARCHAR(64), file_id VARCHAR(64), name TEXT,
				backend VARCHAR(255), obj_key TEXT, detail TEXT,
				result VARCHAR(16), err TEXT,
				client_ip TEXT, user_agent TEXT, client TEXT,
				platform TEXT, endpoint TEXT, actor TEXT,
				INDEX idx_audit_action (action),
				INDEX idx_audit_ts (ts))`,
			`CREATE TABLE IF NOT EXISTS settings(
				key_name VARCHAR(255) PRIMARY KEY, value TEXT)`,
			`CREATE TABLE IF NOT EXISTS dav_props(
				owner_type VARCHAR(32), owner_id VARCHAR(64),
				name VARCHAR(255), value TEXT,
				PRIMARY KEY (owner_type, owner_id, name))`,
		}
	case dialectPostgres:
		return []string{`
			CREATE TABLE IF NOT EXISTS backends(
				name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT,
				region TEXT, capacity_bytes BIGINT, public_endpoint TEXT, ord INTEGER)`,
			`CREATE TABLE IF NOT EXISTS files(
				id TEXT PRIMARY KEY, name TEXT, folder_id TEXT NOT NULL DEFAULT '',
				size BIGINT,
				sha256 TEXT, content_type TEXT, backend TEXT,
				bucket TEXT, obj_key TEXT, status TEXT,
				starred BOOLEAN NOT NULL DEFAULT FALSE,
				created_at BIGINT, updated_at BIGINT, version INTEGER DEFAULT 1,
				expires_at BIGINT, deleted_at BIGINT,
				overwrite_snapshot TEXT)`,
			`CREATE INDEX IF NOT EXISTS idx_files_backend_status
				ON files (backend, status)`,
			`CREATE INDEX IF NOT EXISTS idx_files_sha
				ON files (sha256, size)`,
			`CREATE INDEX IF NOT EXISTS idx_files_deleted
				ON files (status, deleted_at)`,
			`CREATE INDEX IF NOT EXISTS idx_files_folder
				ON files (folder_id)`,
			`CREATE TABLE IF NOT EXISTS folders(
				id TEXT PRIMARY KEY, parent_id TEXT NOT NULL DEFAULT '',
				name TEXT NOT NULL, starred BOOLEAN NOT NULL DEFAULT FALSE,
				created_at BIGINT, updated_at BIGINT,
				UNIQUE (parent_id, name))`,
			`CREATE INDEX IF NOT EXISTS idx_folders_parent
				ON folders (parent_id)`,
			`CREATE TABLE IF NOT EXISTS audit_log(
				id BIGSERIAL PRIMARY KEY, ts BIGINT, action TEXT,
				file_id TEXT, name TEXT, backend TEXT, obj_key TEXT,
				detail TEXT, result TEXT, err TEXT,
				client_ip TEXT, user_agent TEXT, client TEXT,
				platform TEXT, endpoint TEXT, actor TEXT)`,
			`CREATE INDEX IF NOT EXISTS idx_audit_action
				ON audit_log (action)`,
			`CREATE INDEX IF NOT EXISTS idx_audit_ts
				ON audit_log (ts)`,
			`CREATE TABLE IF NOT EXISTS settings(
				key_name TEXT PRIMARY KEY, value TEXT)`,
			`CREATE TABLE IF NOT EXISTS dav_props(
				owner_type TEXT, owner_id TEXT, name TEXT, value TEXT,
				PRIMARY KEY (owner_type, owner_id, name))`,
		}
	default: // SQLite: original schema, unchanged.
		return []string{`
			CREATE TABLE IF NOT EXISTS backends(
				name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT, region TEXT,
				capacity_bytes INTEGER, public_endpoint TEXT);
			CREATE TABLE IF NOT EXISTS files(
				id TEXT PRIMARY KEY, name TEXT, folder_id TEXT NOT NULL DEFAULT '',
				size INTEGER, sha256 TEXT,
				content_type TEXT, backend TEXT, bucket TEXT, obj_key TEXT,
				status TEXT, starred INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER, updated_at INTEGER, version INTEGER DEFAULT 1,
				expires_at INTEGER, deleted_at INTEGER,
				overwrite_snapshot TEXT,
				FOREIGN KEY(backend) REFERENCES backends(name));
			CREATE INDEX IF NOT EXISTS idx_files_folder ON files(folder_id);
			CREATE TABLE IF NOT EXISTS folders(
				id TEXT PRIMARY KEY, parent_id TEXT NOT NULL DEFAULT '',
				name TEXT NOT NULL, starred INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER, updated_at INTEGER,
				UNIQUE(parent_id, name));
			CREATE INDEX IF NOT EXISTS idx_folders_parent ON folders(parent_id);
			CREATE TABLE IF NOT EXISTS audit_log(
				id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER,
				action TEXT, file_id TEXT, name TEXT, backend TEXT,
				obj_key TEXT, detail TEXT, result TEXT, err TEXT,
				client_ip TEXT, user_agent TEXT, client TEXT,
				platform TEXT, endpoint TEXT, actor TEXT);
			CREATE INDEX IF NOT EXISTS idx_audit_action ON audit_log(action);
			CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_log(ts);
			CREATE TABLE IF NOT EXISTS settings(
				key_name TEXT PRIMARY KEY, value TEXT);
			CREATE TABLE IF NOT EXISTS dav_props(
				owner_type TEXT, owner_id TEXT, name TEXT, value TEXT,
				PRIMARY KEY (owner_type, owner_id, name));
		`}
	}
}

// upsertBackend returns the dialect's upsert for one backend row.
// The final argument is the insertion-order index (ord); SQLite
// ignores it and relies on rowid instead.
func (d sqlDialect) upsertBackend() string {
	switch d {
	case dialectMySQL:
		return `INSERT INTO backends (name, endpoint, bucket, region, capacity_bytes, public_endpoint, ord) VALUES (?,?,?,?,?,?,?)
			ON DUPLICATE KEY UPDATE endpoint=VALUES(endpoint),
			bucket=VALUES(bucket), region=VALUES(region),
			capacity_bytes=VALUES(capacity_bytes),
			public_endpoint=VALUES(public_endpoint), ord=VALUES(ord)`
	case dialectPostgres:
		return `INSERT INTO backends (name, endpoint, bucket, region, capacity_bytes, public_endpoint, ord) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT (name) DO UPDATE SET endpoint=EXCLUDED.endpoint,
			bucket=EXCLUDED.bucket, region=EXCLUDED.region,
			capacity_bytes=EXCLUDED.capacity_bytes,
			public_endpoint=EXCLUDED.public_endpoint, ord=EXCLUDED.ord`
	default:
		return "INSERT OR REPLACE INTO backends (name, endpoint, bucket, region, capacity_bytes, public_endpoint) VALUES (?,?,?,?,?,?)"
	}
}

type sqlStore struct {
	db      *sql.DB
	dialect sqlDialect
}

func (s *sqlStore) Close() error { return s.db.Close() }

func (s *sqlStore) RecountUsage() error { return nil } // usage is computed on the fly

// openSQLStore opens (and migrates/creates) a SQL store. dsn is the
// driver connection string: a file path for SQLite, a driver DSN for
// MySQL/PostgreSQL (passed straight to sql.Open).
func openSQLStore(dialect sqlDialect, dsn string) (*sqlStore, error) {
	var driver string
	switch dialect {
	case dialectSQLite:
		driver = "sqlite"
	case dialectMySQL:
		driver = "mysql"
	case dialectPostgres:
		driver = "postgres"
	default:
		return nil, fmt.Errorf("unknown SQL dialect %q", dialect)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	if dialect == dialectSQLite {
		// One connection: SQLite + a single writer avoids locking
		// surprises, and this service is personal-use scale.
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(5)
		db.SetMaxIdleConns(2)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	// The v0.5.0 folder column must exist BEFORE the DDL loop: the
	// DDL creates an index on files(folder_id), which fails on a
	// pre-v0.5 database that lacks the column. On a fresh database
	// the probe and the ALTER both fail harmlessly (no table yet)
	// and the DDL below creates the table with the column.
	ensureFolderIDColumn(db)
	for _, stmt := range dialect.ddl() {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, err
		}
	}
	// Databases created before public_endpoint existed (2026-12-17)
	// get the column added; fresh databases already have it.
	ensurePublicEndpointColumn(db)
	// Databases created before v0.14.0 get the starred columns.
	ensureStarredColumns(db, dialect)
	// Databases created before v0.14.3 get the audit source columns.
	ensureAuditSourceColumns(db)
	// Databases created before v0.14.6 get the overwrite snapshot
	// column (see BeginOverwrite): a pending overwrite must be
	// able to restore the previous file after a restart, so the
	// snapshot has to live in the row, not in process memory.
	ensureOverwriteSnapshotColumn(db)
	// Databases created before updated_at existed get the column
	// plus a backfill: a file that was never overwritten was last
	// uploaded when it was created.
	ensureUpdatedAtColumn(db)
	if dialect == dialectSQLite {
		if err := migrateSQLite(db); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &sqlStore{db: db, dialect: dialect}, nil
}

// ensurePublicEndpointColumn adds the public_endpoint column to
// backends on databases created before it existed. A probe SELECT
// tells us whether the column is there; the ALTER runs only when the
// probe fails, so it is safe to run on every startup on every
// dialect. A genuinely broken database still fails loudly at the
// next SaveBackends.
func ensurePublicEndpointColumn(db *sql.DB) {
	rows, err := db.Query("SELECT public_endpoint FROM backends LIMIT 0")
	if err == nil {
		rows.Close()
		return
	}
	_, _ = db.Exec("ALTER TABLE backends ADD COLUMN public_endpoint TEXT")
}

// ensureStarredColumns adds the v0.14.0 starred flag to files and
// folders on databases created before it existed. Same
// probe-then-ALTER pattern as ensurePublicEndpointColumn; the type
// differs per dialect (SQLite has no BOOLEAN type).
func ensureStarredColumns(db *sql.DB, d sqlDialect) {
	typ := "INTEGER NOT NULL DEFAULT 0"
	switch d {
	case dialectMySQL:
		typ = "TINYINT NOT NULL DEFAULT 0"
	case dialectPostgres:
		typ = "BOOLEAN NOT NULL DEFAULT FALSE"
	}
	for _, table := range []string{"files", "folders"} {
		rows, err := db.Query("SELECT starred FROM " + table + " LIMIT 0")
		if err == nil {
			rows.Close()
			continue
		}
		_, _ = db.Exec("ALTER TABLE " + table + " ADD COLUMN starred " + typ)
	}
}

// ensureAuditSourceColumns adds the v0.14.3 request-source columns
// (client_ip, user_agent, client, platform, endpoint, actor) to
// audit_log on databases created before they existed. Same
// probe-then-ALTER pattern as ensurePublicEndpointColumn; all six
// are TEXT on every dialect, and existing rows read back "".
func ensureAuditSourceColumns(db *sql.DB) {
	for _, col := range []string{"client_ip", "user_agent", "client", "platform", "endpoint", "actor"} {
		rows, err := db.Query("SELECT " + col + " FROM audit_log LIMIT 0")
		if err == nil {
			rows.Close()
			continue
		}
		_, _ = db.Exec("ALTER TABLE audit_log ADD COLUMN " + col + " TEXT")
	}
}

// ensureOverwriteSnapshotColumn adds the v0.14.6 overwrite
// snapshot column (files.overwrite_snapshot, JSON) to databases
// created before it existed. Same probe-then-ALTER pattern as
// ensurePublicEndpointColumn; TEXT on every dialect, existing
// rows read back NULL (no pending overwrite to restore).
func ensureOverwriteSnapshotColumn(db *sql.DB) {
	rows, err := db.Query("SELECT overwrite_snapshot FROM files LIMIT 0")
	if err == nil {
		rows.Close()
		return
	}
	_, _ = db.Exec("ALTER TABLE files ADD COLUMN overwrite_snapshot TEXT")
}

// ensureUpdatedAtColumn adds the updated_at column
// (files.updated_at, Unix seconds of the last upload) to databases
// created before it existed, and backfills existing rows with
// updated_at = created_at (a file that was never overwritten was
// last uploaded when it was created). Same probe-then-ALTER pattern
// as ensureOverwriteSnapshotColumn; the backfill UPDATE is
// idempotent (it only touches NULL rows), so it is safe to run on
// every startup.
func ensureUpdatedAtColumn(db *sql.DB) {
	rows, err := db.Query("SELECT updated_at FROM files LIMIT 0")
	if err == nil {
		rows.Close()
	} else {
		if _, err := db.Exec("ALTER TABLE files ADD COLUMN updated_at BIGINT"); err != nil {
			return
		}
	}
	_, _ = db.Exec("UPDATE files SET updated_at = created_at WHERE updated_at IS NULL")
}

// ensureFolderIDColumn adds files.folder_id to databases created
// before v0.5.0. Same probe-then-ALTER pattern as
// ensurePublicEndpointColumn; the folders table itself comes from
// ddl() (CREATE TABLE IF NOT EXISTS). Existing rows read back ” =
// root, which is exactly what the migration expects.
func ensureFolderIDColumn(db *sql.DB) {
	rows, err := db.Query("SELECT folder_id FROM files LIMIT 0")
	if err == nil {
		rows.Close()
		return
	}
	_, _ = db.Exec("ALTER TABLE files ADD COLUMN folder_id TEXT NOT NULL DEFAULT ''")
}

// migrateSQLite adds columns missing from pre-2026-12-14 databases.
func migrateSQLite(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(files)")
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		cols[name] = true
	}
	rows.Close()
	for col, ddl := range map[string]string{
		"version":    "INTEGER DEFAULT 1",
		"expires_at": "INTEGER",
		"deleted_at": "INTEGER",
	} {
		if !cols[col] {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE files ADD COLUMN %s %s", col, ddl)); err != nil {
				return err
			}
		}
	}
	return nil
}

const backendColumns = "name, endpoint, bucket, region, capacity_bytes, public_endpoint"
const fileColumns = "id, name, folder_id, size, sha256, content_type, backend, bucket, obj_key, status, starred, created_at, updated_at, version, expires_at, deleted_at, overwrite_snapshot"
const fileListColumns = "id, name, folder_id, size, content_type, backend, bucket, obj_key, status, starred, created_at, updated_at, version, deleted_at"
const folderColumns = "id, parent_id, name, starred, created_at, updated_at"

func scanBackend(row *sql.Row) (*Backend, error) {
	var b Backend
	var pub sql.NullString
	if err := row.Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes, &pub); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	b.PublicEndpoint = pub.String
	return &b, nil
}

func (s *sqlStore) ListBackends() ([]Backend, error) {
	rows, err := s.db.Query("SELECT " + backendColumns + " FROM backends " + s.dialect.orderBy())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backend
	for rows.Next() {
		var b Backend
		var pub sql.NullString
		if err := rows.Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes, &pub); err != nil {
			return nil, err
		}
		b.PublicEndpoint = pub.String
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *sqlStore) DiskBackends() ([]Backend, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT " + backendColumns + " FROM backends WHERE name LIKE '%-disk' " + s.dialect.orderBy()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backend
	for rows.Next() {
		var b Backend
		var pub sql.NullString
		if err := rows.Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes, &pub); err != nil {
			return nil, err
		}
		b.PublicEndpoint = pub.String
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *sqlStore) BackendByName(name string) (*Backend, error) {
	return scanBackend(s.db.QueryRow(s.dialect.q(
		"SELECT "+backendColumns+" FROM backends WHERE name=?"), name))
}

func (s *sqlStore) SaveBackends(backends []Backend) error {
	// The upsert template carries `?` placeholders like every other
	// statement; it must go through the dialect translation too, or
	// Postgres receives literal `?` and fails with a syntax error
	// (caught by the live Postgres conformance run, 2026-12-17).
	stmt := s.dialect.q(s.dialect.upsertBackend())
	for i, b := range backends {
		var err error
		if s.dialect == dialectSQLite {
			_, err = s.db.Exec(stmt, b.Name, b.Endpoint, b.Bucket, b.Region, b.CapacityBytes, b.PublicEndpoint)
		} else {
			_, err = s.db.Exec(stmt, b.Name, b.Endpoint, b.Bucket, b.Region, b.CapacityBytes, b.PublicEndpoint, i)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// DeleteBackend removes one backend row. It is idempotent: deleting
// a name that is not stored deletes zero rows and returns nil.
func (s *sqlStore) DeleteBackend(name string) error {
	_, err := s.db.Exec(s.dialect.q("DELETE FROM backends WHERE name=?"), name)
	return err
}

// RepointFile atomically moves one file row to another backend,
// guarded on the row's current backend and on status in
// (completed, deleted). See Store.RepointFile: applied=false with a
// nil error means the row is already elsewhere or in another state
// (the caller re-reads it); a missing row returns ErrNotFound.
func (s *sqlStore) RepointFile(id, fromBackend, toBackend, toBucket, toKey string) (bool, error) {
	applied, err := s.conditionalUpdate(
		"UPDATE files SET backend=?, bucket=?, obj_key=? WHERE id=? AND backend=? AND status IN ('completed','deleted')",
		toBackend, toBucket, toKey, id, fromBackend)
	if err != nil {
		return false, err
	}
	if applied {
		return true, nil
	}
	if _, err := s.GetFile(id); err != nil {
		return false, err // ErrNotFound
	}
	return false, nil
}

// BackendFileCounts counts live / trash / unfinished-upload rows
// for one backend. Expired rows are not counted.
func (s *sqlStore) BackendFileCounts(backend string) (live, trash, intents int, err error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT status, COUNT(*) FROM files WHERE backend=? AND status IN ('completed','deleted','initiated','multipart','purging') GROUP BY status"), backend)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return 0, 0, 0, err
		}
		switch status {
		case "completed":
			live = n
		case "deleted", "purging":
			trash = n
		case "initiated", "multipart":
			intents += n
		}
	}
	return live, trash, intents, rows.Err()
}

// DiscardBackendFiles deletes every file row for the backend
// (live, trash, intents, expired) plus their dead props, in one
// transaction, and returns the removed counts. Remote objects are
// untouched. A crash before commit deletes nothing (the caller
// reports the error and the backend stays); the operation is
// idempotent, so a retry after a partial failure is safe.
func (s *sqlStore) DiscardBackendFiles(backend string) (live, trash, intents int, err error) {
	live, trash, intents, err = s.BackendFileCounts(backend)
	if err != nil {
		return 0, 0, 0, err
	}
	// Expired rows are not in the counts but are rows too: count
	// them as intents in the returned number so the audit total
	// matches the rows removed.
	var expired int
	err = s.db.QueryRow(s.dialect.q(
		"SELECT COUNT(*) FROM files WHERE backend=? AND status='expired'"), backend).Scan(&expired)
	if err != nil {
		return 0, 0, 0, err
	}
	intents += expired
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(s.dialect.q(
		"DELETE FROM dav_props WHERE owner_type='file' AND owner_id IN (SELECT id FROM files WHERE backend=?)"), backend); err != nil {
		return 0, 0, 0, err
	}
	if _, err := tx.Exec(s.dialect.q(
		"DELETE FROM files WHERE backend=?"), backend); err != nil {
		return 0, 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	return live, trash, intents, nil
}

func (s *sqlStore) BackendUsage(name string) (used, reserved int64, err error) {
	err = s.db.QueryRow(s.dialect.q(
		"SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "+
			"AND status='completed' AND deleted_at IS NULL"), name).Scan(&used)
	if err != nil {
		return 0, 0, err
	}
	now := time.Now().Unix()
	err = s.db.QueryRow(s.dialect.q(
		"SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "+
			"AND status IN ('initiated','multipart') "+
			"AND expires_at IS NOT NULL AND expires_at > ?"),
		name, now).Scan(&reserved)
	if err != nil {
		return 0, 0, err
	}
	return used, reserved, nil
}

// parseOverwriteSnapshot decodes the JSON snapshot stored in
// files.overwrite_snapshot. A NULL / empty / corrupt value means
// "no pending overwrite" — never fail a row read for it.
func parseOverwriteSnapshot(raw sql.NullString) *overwriteSnapshot {
	if !raw.Valid || raw.String == "" {
		return nil
	}
	var snap overwriteSnapshot
	if err := json.Unmarshal([]byte(raw.String), &snap); err != nil {
		return nil
	}
	return &snap
}

func scanFileRow(rows *sql.Rows) (fileRecord, error) {
	var f fileRecord
	var deletedAt, expiresAt, updatedAt sql.NullInt64
	var sha, snap sql.NullString
	err := rows.Scan(&f.ID, &f.Name, &f.FolderID, &f.Size, &sha, &f.ContentType,
		&f.Backend, &f.Bucket, &f.ObjKey, &f.Status, &f.Starred, &f.CreatedAt,
		&updatedAt, &f.Version, &expiresAt, &deletedAt, &snap)
	if err != nil {
		return f, err
	}
	if sha.Valid {
		f.SHA256 = sha.String
	}
	// updated_at is NULL for rows written before the column
	// existed and never backfilled; those were last uploaded
	// when they were created.
	if updatedAt.Valid {
		f.UpdatedAt = updatedAt.Int64
	} else {
		f.UpdatedAt = f.CreatedAt
	}
	if expiresAt.Valid {
		v := expiresAt.Int64
		f.ExpiresAt = &v
	}
	if deletedAt.Valid {
		v := deletedAt.Int64
		f.DeletedAt = &v
	}
	f.OverwriteSnapshot = parseOverwriteSnapshot(snap)
	return f, nil
}

func (s *sqlStore) GetFile(id string) (*fileRecord, error) {
	row := s.db.QueryRow(s.dialect.q(
		"SELECT "+fileColumns+" FROM files WHERE id=?"), id)
	var f fileRecord
	var deletedAt, expiresAt, updatedAt sql.NullInt64
	var sha, snap sql.NullString
	err := row.Scan(&f.ID, &f.Name, &f.FolderID, &f.Size, &sha, &f.ContentType,
		&f.Backend, &f.Bucket, &f.ObjKey, &f.Status, &f.Starred, &f.CreatedAt,
		&updatedAt, &f.Version, &expiresAt, &deletedAt, &snap)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if sha.Valid {
		f.SHA256 = sha.String
	}
	if updatedAt.Valid {
		f.UpdatedAt = updatedAt.Int64
	} else {
		f.UpdatedAt = f.CreatedAt
	}
	if expiresAt.Valid {
		v := expiresAt.Int64
		f.ExpiresAt = &v
	}
	if deletedAt.Valid {
		v := deletedAt.Int64
		f.DeletedAt = &v
	}
	f.OverwriteSnapshot = parseOverwriteSnapshot(snap)
	return &f, nil
}

func (s *sqlStore) FileByHash(sha256 string, size int64) (*fileRecord, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT "+fileColumns+" FROM files "+
			"WHERE sha256=? AND size=? AND status='completed' AND deleted_at IS NULL LIMIT 1"),
		sha256, size)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, ErrNotFound
	}
	f, err := scanFileRow(rows)
	if err != nil {
		return nil, err
	}
	return &f, rows.Err()
}

// fileByPathQuery is the shared lookup for LiveFileByPath /
// PendingFileByPath: one row at an exact (folder_id, name), with
// the caller's status predicate. ORDER BY created_at DESC picks
// the newest row when pre-existing duplicates hold the same path
// (created before v0.14.6); LIMIT 1 keeps it a point lookup.
func (s *sqlStore) fileByPathQuery(folderID, name, statusPred string, args ...any) (*fileRecord, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT "+fileColumns+" FROM files "+
			"WHERE folder_id=? AND name=? AND "+statusPred+" "+
			"ORDER BY created_at DESC, id DESC LIMIT 1"),
		append([]any{folderID, name}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, ErrNotFound
	}
	f, err := scanFileRow(rows)
	if err != nil {
		return nil, err
	}
	return &f, rows.Err()
}

func (s *sqlStore) LiveFileByPath(folderID, name string) (*fileRecord, error) {
	return s.fileByPathQuery(folderID, name, "status='completed' AND deleted_at IS NULL")
}

func (s *sqlStore) PendingFileByPath(folderID, name string) (*fileRecord, error) {
	return s.fileByPathQuery(folderID, name,
		"status IN ('initiated','multipart') AND expires_at IS NOT NULL AND expires_at > ?",
		time.Now().Unix())
}

func (s *sqlStore) BeginOverwrite(id, status string, size int64, sha256, contentType string, expiresAt int64) error {
	// Read the live row first: its metadata is the overwrite
	// snapshot, persisted in the same conditional UPDATE below
	// so the rollback survives restarts and other requests.
	// The UPDATE is guarded on status='completed' AND the
	// version just read, so a concurrent overwrite loses here
	// instead of overwriting the snapshot of another cycle.
	old, err := s.GetFile(id)
	if err != nil {
		return err // ErrNotFound
	}
	if old.Status != "completed" {
		return ErrWrongState
	}
	snap, err := json.Marshal(overwriteSnapshot{
		Size: old.Size, SHA256: old.SHA256, ContentType: old.ContentType, Version: old.Version,
	})
	if err != nil {
		return err
	}
	applied, err := s.conditionalUpdate(
		"UPDATE files SET status=?, size=?, sha256=?, content_type=?, expires_at=?, version=version+1, overwrite_snapshot=? "+
			"WHERE id=? AND status='completed' AND version=?",
		status, size, nullableString(sha256), contentType, expiresAt, string(snap), id, old.Version)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}
	if _, err := s.GetFile(id); err != nil {
		return err // ErrNotFound
	}
	return ErrWrongState
}

func (s *sqlStore) CancelOverwrite(id string, old *fileRecord) error {
	// Guarded on the bumped version as well as the pending
	// status: a late cancel must not clobber a newer overwrite
	// cycle that already began on the same row. The snapshot
	// goes away with the rollback — a completed row never
	// carries one.
	applied, err := s.conditionalUpdate(
		"UPDATE files SET status='completed', size=?, sha256=?, content_type=?, expires_at=NULL, version=?, overwrite_snapshot=NULL "+
			"WHERE id=? AND status IN ('initiated','multipart') AND version=?",
		old.Size, nullableString(old.SHA256), old.ContentType, old.Version, id, old.Version+1)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}
	if _, err := s.GetFile(id); err != nil {
		return err // ErrNotFound
	}
	return ErrWrongState
}

func (s *sqlStore) ListFiles(trash bool) ([]FileRow, error) {
	// Live list shows finished files only. The old predicate
	// (status != 'deleted') also returned initiated/multipart rows
	// and expired intents, which the UI then aggregated into phantom
	// folders (e.g. a "verify" folder with 2 files / 128 KiB that no
	// longer existed after reconcile expired them).
	query := "SELECT " + fileListColumns + " " +
		"FROM files WHERE status='completed' AND deleted_at IS NULL " +
		"ORDER BY created_at DESC LIMIT 200"
	if trash {
		query = "SELECT " + fileListColumns + " " +
			"FROM files WHERE status='deleted' AND deleted_at IS NOT NULL " +
			"ORDER BY deleted_at DESC LIMIT 200"
	}
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		var f FileRow
		var deletedAt, updatedAt sql.NullInt64
		if err := rows.Scan(&f.ID, &f.Name, &f.FolderID, &f.Size, &f.ContentType, &f.Backend,
			&f.Bucket, &f.ObjKey, &f.Status, &f.Starred, &f.CreatedAt, &updatedAt, &f.Version, &deletedAt); err != nil {
			return nil, err
		}
		if updatedAt.Valid {
			f.UpdatedAt = updatedAt.Int64
		} else {
			f.UpdatedAt = f.CreatedAt
		}
		if deletedAt.Valid {
			v := deletedAt.Int64
			f.DeletedAt = &v
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *sqlStore) CreateFile(f *fileRecord) error {
	// Explicit column list, NOT bare VALUES: ALTER TABLE appends a
	// migrated column last, so on a pre-v0.5 database folder_id sits
	// at the END of the physical row while the fresh DDL puts it
	// third. A positional INSERT silently shifts every value by one
	// (live v0.5.0 caught this: folder_id got NULL and the insert
	// failed its NOT NULL constraint). The same hazard applies to
	// the backends upsert and the folders insert below.
	_, err := s.db.Exec(s.dialect.q(
		"INSERT INTO files (id, name, folder_id, size, sha256, content_type, backend, bucket, obj_key, status, starred, created_at, updated_at, version, expires_at, deleted_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"),
		f.ID, f.Name, f.FolderID, f.Size, nullableString(f.SHA256), f.ContentType,
		f.Backend, f.Bucket, f.ObjKey, f.Status, f.Starred, f.CreatedAt, f.CreatedAt, f.Version,
		nullableInt(f.ExpiresAt), nullableInt(f.DeletedAt))
	return err
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// conditionalUpdate runs an UPDATE with a status guard and reports
// whether it applied. A 0-row update means the row is missing or in
// another state; the follow-up GetFile tells which, so callers can
// return ErrNotFound vs ErrWrongState. The UPDATE itself is atomic,
// so concurrent claimers cannot both win — the GetFile afterwards
// only decides which error to report.
func (s *sqlStore) conditionalUpdate(query string, args ...any) (applied bool, err error) {
	res, err := s.db.Exec(s.dialect.q(query), args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (s *sqlStore) CompleteFile(id string) (bool, error) {
	// Publishing the new version clears the overwrite snapshot:
	// there is no previous file to restore any more. When the row
	// carries a snapshot this completion publishes an overwrite,
	// so updated_at refreshes to the latest upload time; the CASE
	// reads the pre-update snapshot (all SET expressions see the
	// old row). A new file has a NULL snapshot and keeps the
	// updated_at set at creation. created_at is never changed.
	applied, err := s.conditionalUpdate(
		"UPDATE files SET status='completed', expires_at=NULL, overwrite_snapshot=NULL, "+
			"updated_at=CASE WHEN overwrite_snapshot IS NOT NULL THEN ? ELSE updated_at END "+
			"WHERE id=? AND status IN ('initiated','multipart')", time.Now().Unix(), id)
	if err != nil {
		return false, err
	}
	if applied {
		return true, nil
	}
	if _, err := s.GetFile(id); err != nil {
		return false, err // ErrNotFound
	}
	return false, nil
}

func (s *sqlStore) ExpireFile(id string) error {
	// A row carrying an overwrite snapshot is a live file whose
	// replacement never arrived: roll it back to the previous
	// file instead of expiring it. The snapshot supplies the old
	// metadata, and CancelOverwrite's version guard means a
	// newer overwrite cycle (or a completed row) is left alone —
	// those report ErrWrongState, which is "nothing to expire"
	// here, not an error. A plain intent has no snapshot and
	// expires as before.
	f, err := s.GetFile(id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil // ExpireFile was always lenient about missing rows
		}
		return err
	}
	if f.OverwriteSnapshot != nil {
		snap := f.OverwriteSnapshot
		old := &fileRecord{FileRow: FileRow{
			Size: snap.Size, SHA256: snap.SHA256, ContentType: snap.ContentType, Version: snap.Version,
		}}
		if err := s.CancelOverwrite(id, old); err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrWrongState) {
				return nil
			}
			return err
		}
		return nil
	}
	_, err = s.conditionalUpdate(
		"UPDATE files SET status='expired' "+
			"WHERE id=? AND status IN ('initiated','multipart')", id)
	return err
}

func (s *sqlStore) ExpireIntents(now int64) (int64, error) {
	// Per-row, through ExpireFile: an expired overwrite intent
	// rolls its row back to the previous file instead of
	// expiring it (a bulk UPDATE cannot read the snapshot). The
	// count is the intents swept — expired or rolled back — so a
	// second sweep at the same time finds nothing.
	rows, err := s.db.Query(s.dialect.q(
		"SELECT id FROM files WHERE status IN ('initiated','multipart') "+
			"AND expires_at IS NOT NULL AND expires_at < ?"), now)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var n int64
	for _, id := range ids {
		if err := s.ExpireFile(id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (s *sqlStore) SoftDelete(id string, now int64) error {
	applied, err := s.conditionalUpdate(
		"UPDATE files SET status='deleted', deleted_at=? "+
			"WHERE id=? AND status='completed'", now, id)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}
	f, err := s.GetFile(id)
	if err != nil {
		return err // ErrNotFound
	}
	if f.Status == "deleted" {
		return nil // idempotent: already in trash
	}
	return ErrWrongState
}

func (s *sqlStore) Restore(id string) error {
	applied, err := s.conditionalUpdate(
		"UPDATE files SET status='completed', deleted_at=NULL "+
			"WHERE id=? AND status='deleted'", id)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}
	if _, err := s.GetFile(id); err != nil {
		return err // ErrNotFound
	}
	return ErrWrongState
}

// ClaimForPurge atomically moves deleted -> purging. Exactly one
// concurrent claimer wins the UPDATE; the others see 0 rows and get
// ErrWrongState (or ErrNotFound once the row is purged).
func (s *sqlStore) ClaimForPurge(id string) (*fileRecord, error) {
	applied, err := s.conditionalUpdate(
		"UPDATE files SET status='purging' WHERE id=? AND status='deleted'", id)
	if err != nil {
		return nil, err
	}
	if !applied {
		if _, err := s.GetFile(id); err != nil {
			return nil, err // ErrNotFound
		}
		return nil, ErrWrongState
	}
	return s.GetFile(id)
}

// FinishPurge deletes the purging row and writes the audit entry in
// one transaction: a purge either leaves both traces or neither, so
// a crash cannot produce "object gone, row still there" or vice
// versa (the object delete itself is verified by the caller first).
func (s *sqlStore) FinishPurge(id string, e AuditEntry) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(s.dialect.q(
		"DELETE FROM files WHERE id=? AND status='purging'"), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrWrongState
	}
	if _, err := tx.Exec(s.dialect.q(
		"INSERT INTO audit_log(ts, action, file_id, name, backend, obj_key, detail, result, err, "+
			"client_ip, user_agent, client, platform, endpoint, actor) "+
			"VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"),
		e.Ts, e.Action, e.FileID, e.Name, e.Backend, e.ObjKey, e.Detail, e.Result, e.Error,
		e.ClientIP, e.UserAgent, e.Client, e.Platform, e.Endpoint, e.Actor); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *sqlStore) UnclaimPurge(id string) error {
	_, err := s.conditionalUpdate(
		"UPDATE files SET status='deleted' WHERE id=? AND status='purging'", id)
	return err
}

func (s *sqlStore) ListBackendFiles(backend string) ([]FileRow, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT "+fileListColumns+" "+
			"FROM files WHERE backend=? AND status IN ('completed','deleted','initiated','multipart')"),
		backend)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		var f FileRow
		var deletedAt, updatedAt sql.NullInt64
		if err := rows.Scan(&f.ID, &f.Name, &f.FolderID, &f.Size, &f.ContentType, &f.Backend,
			&f.Bucket, &f.ObjKey, &f.Status, &f.Starred, &f.CreatedAt, &updatedAt, &f.Version, &deletedAt); err != nil {
			return nil, err
		}
		if updatedAt.Valid {
			f.UpdatedAt = updatedAt.Int64
		} else {
			f.UpdatedAt = f.CreatedAt
		}
		if deletedAt.Valid {
			v := deletedAt.Int64
			f.DeletedAt = &v
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// --- metadata-only folders (v0.5.0) ---

// isUniqueViolation reports whether err is a unique-constraint
// violation on this dialect. The three dialects phrase it
// differently (SQLite "UNIQUE constraint failed", MySQL "Duplicate
// entry", Postgres "duplicate key value"), so the match is by
// substring — good enough to turn a name clash into ErrConflict
// instead of a 500.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint") ||
		strings.Contains(msg, "Duplicate entry") ||
		strings.Contains(msg, "duplicate key value")
}

func scanFolder(rows *sql.Rows) (Folder, error) {
	var f Folder
	err := rows.Scan(&f.ID, &f.ParentID, &f.Name, &f.Starred, &f.CreatedAt, &f.UpdatedAt)
	return f, err
}

func (s *sqlStore) CreateFolder(f *Folder) error {
	_, err := s.db.Exec(s.dialect.q(
		"INSERT INTO folders (id, parent_id, name, starred, created_at, updated_at) VALUES (?,?,?,?,?,?)"),
		f.ID, f.ParentID, f.Name, f.Starred, f.CreatedAt, f.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	return nil
}

func (s *sqlStore) GetFolder(id string) (*Folder, error) {
	row := s.db.QueryRow(s.dialect.q(
		"SELECT " + folderColumns + " FROM folders WHERE id=?"), id)
	var f Folder
	if err := row.Scan(&f.ID, &f.ParentID, &f.Name, &f.Starred, &f.CreatedAt, &f.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &f, nil
}

func (s *sqlStore) GetFolderByParentAndName(parentID, name string) (*Folder, error) {
	row := s.db.QueryRow(s.dialect.q(
		"SELECT " + folderColumns + " FROM folders WHERE parent_id=? AND name=?"),
		parentID, name)
	var f Folder
	if err := row.Scan(&f.ID, &f.ParentID, &f.Name, &f.Starred, &f.CreatedAt, &f.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &f, nil
}

func (s *sqlStore) ListFolders(parentID string) ([]Folder, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT " + folderColumns + " FROM folders WHERE parent_id=? ORDER BY name"),
		parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Folder
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *sqlStore) ListAllFolders() ([]Folder, error) {
	rows, err := s.db.Query(
		"SELECT " + folderColumns + " FROM folders ORDER BY parent_id, name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Folder
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *sqlStore) RenameFolder(id, name string, now int64) error {
	_, err := s.db.Exec(s.dialect.q(
		"UPDATE folders SET name=?, updated_at=? WHERE id=?"), name, now, id)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	if _, err := s.GetFolder(id); err != nil {
		return err // ErrNotFound
	}
	return nil
}

// MoveFolder changes a folder's parent, guarded on the parent the
// caller read: if another move changed the parent first, the UPDATE
// applies to 0 rows and the caller gets ErrWrongState. A name clash
// in the new parent violates the UNIQUE(parent_id, name)
// constraint and maps to ErrConflict.
func (s *sqlStore) MoveFolder(id, parentID string, now int64) error {
	cur, err := s.GetFolder(id)
	if err != nil {
		return err // ErrNotFound
	}
	applied, err := s.conditionalUpdate(
		"UPDATE folders SET parent_id=?, updated_at=? WHERE id=? AND parent_id=?",
		parentID, now, id, cur.ParentID)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	if applied {
		return nil
	}
	if _, err := s.GetFolder(id); err != nil {
		return err // ErrNotFound (deleted concurrently)
	}
	return ErrWrongState
}

func (s *sqlStore) DeleteFolderRow(id string) error {
	res, err := s.db.Exec(s.dialect.q("DELETE FROM folders WHERE id=?"), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *sqlStore) ListAllFiles() ([]FileRow, error) {
	rows, err := s.db.Query(
		"SELECT "+fileListColumns+" "+
			"FROM files ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		var f FileRow
		var deletedAt, updatedAt sql.NullInt64
		if err := rows.Scan(&f.ID, &f.Name, &f.FolderID, &f.Size, &f.ContentType, &f.Backend,
			&f.Bucket, &f.ObjKey, &f.Status, &f.Starred, &f.CreatedAt, &updatedAt, &f.Version, &deletedAt); err != nil {
			return nil, err
		}
		if updatedAt.Valid {
			f.UpdatedAt = updatedAt.Int64
		} else {
			f.UpdatedAt = f.CreatedAt
		}
		if deletedAt.Valid {
			v := deletedAt.Int64
			f.DeletedAt = &v
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// MoveFile moves a file to another folder, guarded on the folder the
// caller read (see Store.MoveFile). The name is untouched.
func (s *sqlStore) MoveFile(id, folderID string) (bool, error) {
	cur, err := s.GetFile(id)
	if err != nil {
		return false, err // ErrNotFound
	}
	applied, err := s.conditionalUpdate(
		"UPDATE files SET folder_id=? WHERE id=? AND folder_id=?",
		folderID, id, cur.FolderID)
	if err != nil {
		return false, err
	}
	if applied {
		return true, nil
	}
	if _, err := s.GetFile(id); err != nil {
		return false, err // ErrNotFound
	}
	return false, nil
}

// SetFileFolderAndName is the migration-only unconditional write
// (see Store interface).
func (s *sqlStore) SetFileFolderAndName(id, folderID, name string) error {
	_, err := s.db.Exec(s.dialect.q(
		"UPDATE files SET folder_id=?, name=? WHERE id=?"), folderID, name, id)
	return err
}

func (s *sqlStore) SetFileStarred(id string, starred bool) error {
	applied, err := s.conditionalUpdate(
		"UPDATE files SET starred=? WHERE id=?", starred, id)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}
	if _, err := s.GetFile(id); err != nil {
		return err // ErrNotFound
	}
	return nil // already in the wanted state
}

func (s *sqlStore) SetFolderStarred(id string, starred bool) error {
	res, err := s.db.Exec(s.dialect.q(
		"UPDATE folders SET starred=? WHERE id=?"), starred, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.GetFolder(id); err != nil {
			return err // ErrNotFound
		}
	}
	return nil
}

func (s *sqlStore) AppendAudit(e AuditEntry) error {
	_, err := s.db.Exec(s.dialect.q(
		"INSERT INTO audit_log(ts, action, file_id, name, backend, obj_key, detail, result, err, "+
			"client_ip, user_agent, client, platform, endpoint, actor) "+
			"VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"),
		e.Ts, e.Action, e.FileID, e.Name, e.Backend, e.ObjKey, e.Detail, e.Result, e.Error,
		e.ClientIP, e.UserAgent, e.Client, e.Platform, e.Endpoint, e.Actor)
	return err
}

// escapeLike escapes the LIKE wildcards in a user-supplied
// substring so a literal "%" cannot match everything.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// auditFilterConds builds the WHERE conditions shared by ListAudit
// and CountAudit, so the count can never drift from the listing.
func auditFilterConds(f AuditFilter) (conds []string, args []any) {
	if f.Action != "" {
		conds = append(conds, "action=?")
		args = append(args, f.Action)
	}
	if f.Backend != "" {
		conds = append(conds, "backend=?")
		args = append(args, f.Backend)
	}
	if f.Result != "" {
		conds = append(conds, "result=?")
		args = append(args, f.Result)
	}
	if f.Client != "" {
		conds = append(conds, "client=?")
		args = append(args, f.Client)
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		conds = append(conds, "(LOWER(action) LIKE LOWER(?) ESCAPE '\\' OR "+
			"LOWER(name) LIKE LOWER(?) ESCAPE '\\' OR "+
			"LOWER(detail) LIKE LOWER(?) ESCAPE '\\' OR "+
			"LOWER(err) LIKE LOWER(?) ESCAPE '\\')")
		args = append(args, like, like, like, like)
	}
	return conds, args
}

func (s *sqlStore) ListAudit(limit int, f AuditFilter) ([]AuditEntry, error) {
	// LOWER() keeps the free-text match case-insensitive on every
	// dialect (Postgres LIKE is case-sensitive; SQLite/MySQL LIKE
	// are not, but LOWER is harmless there).
	conds, args := auditFilterConds(f)
	query := "SELECT id,ts,action,file_id,name,backend,obj_key,detail,result,err," +
		"client_ip,user_agent,client,platform,endpoint,actor FROM audit_log"
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(s.dialect.q(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var name, backend, objKey, detail, errStr sql.NullString
		var fileID sql.NullString
		var clientIP, userAgent, client, platform, endpoint, actor sql.NullString
		if err := rows.Scan(&e.ID, &e.Ts, &e.Action, &fileID, &name, &backend,
			&objKey, &detail, &e.Result, &errStr,
			&clientIP, &userAgent, &client, &platform, &endpoint, &actor); err != nil {
			return nil, err
		}
		e.FileID = fileID.String
		e.Name = name.String
		e.Backend = backend.String
		e.ObjKey = objKey.String
		e.Detail = detail.String
		e.Error = errStr.String
		e.ClientIP = clientIP.String
		e.UserAgent = userAgent.String
		e.Client = client.String
		e.Platform = platform.String
		e.Endpoint = endpoint.String
		e.Actor = actor.String
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountAudit counts the audit rows matching f, with the same filter
// conditions as ListAudit and no limit.
func (s *sqlStore) CountAudit(f AuditFilter) (int, error) {
	conds, args := auditFilterConds(f)
	query := "SELECT COUNT(*) FROM audit_log"
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	var n int
	if err := s.db.QueryRow(s.dialect.q(query), args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *sqlStore) TrashCandidates(olderThan int64) ([]TrashEntry, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT id,name,size,backend,bucket,obj_key,deleted_at FROM files "+
			"WHERE status='deleted' AND deleted_at IS NOT NULL AND deleted_at < ? "+
			"ORDER BY deleted_at ASC LIMIT 200"),
		olderThan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrashEntry
	for rows.Next() {
		var t TrashEntry
		if err := rows.Scan(&t.ID, &t.Name, &t.Size, &t.Backend, &t.Bucket, &t.Key, &t.DeletedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *sqlStore) TrashCount() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM files WHERE status='deleted'").Scan(&n)
	return n, err
}

// ListPurging returns every row in the 'purging' state: a purge
// was claimed but neither finished nor rolled back, which only
// happens when the process died (or panicked) mid-purge.
func (s *sqlStore) ListPurging() ([]FileRow, error) {
	rows, err := s.db.Query(
		"SELECT "+fileListColumns+" "+
			"FROM files WHERE status='purging' ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		var f FileRow
		var deletedAt, updatedAt sql.NullInt64
		if err := rows.Scan(&f.ID, &f.Name, &f.FolderID, &f.Size, &f.ContentType, &f.Backend,
			&f.Bucket, &f.ObjKey, &f.Status, &f.Starred, &f.CreatedAt, &updatedAt, &f.Version, &deletedAt); err != nil {
			return nil, err
		}
		if updatedAt.Valid {
			f.UpdatedAt = updatedAt.Int64
		} else {
			f.UpdatedAt = f.CreatedAt
		}
		if deletedAt.Valid {
			v := deletedAt.Int64
			f.DeletedAt = &v
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Settings live in a small key/value table (one row per key). The
// table is created by ddl() on every open, so existing databases
// gain it automatically on upgrade.
func (s *sqlStore) GetSetting(key string) (string, error) {
	var value sql.NullString
	err := s.db.QueryRow(s.dialect.q(
		"SELECT value FROM settings WHERE key_name=?"), key).Scan(&value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	return value.String, nil
}

func (s *sqlStore) SetSetting(key, value string) error {
	var stmt string
	switch s.dialect {
	case dialectMySQL:
		stmt = "INSERT INTO settings VALUES (?,?) " +
			"ON DUPLICATE KEY UPDATE value=VALUES(value)"
	case dialectPostgres:
		stmt = "INSERT INTO settings VALUES (?,?) " +
			"ON CONFLICT (key_name) DO UPDATE SET value=EXCLUDED.value"
	default:
		stmt = "INSERT OR REPLACE INTO settings VALUES (?,?)"
	}
	_, err := s.db.Exec(s.dialect.q(stmt), key, value)
	return err
}

// Dead properties for WebDAV (v0.6.0): one row per (owner, Clark
// name). The table is created by ddl() on every open, so existing
// databases gain it automatically. All writes name their columns
// explicitly (see the v0.5.0 positional-INSERT lesson).
func (s *sqlStore) SetProp(ownerType, ownerID, name, value string) error {
	var stmt string
	switch s.dialect {
	case dialectMySQL:
		stmt = "INSERT INTO dav_props (owner_type, owner_id, name, value) VALUES (?,?,?,?) " +
			"ON DUPLICATE KEY UPDATE value=VALUES(value)"
	case dialectPostgres:
		stmt = "INSERT INTO dav_props (owner_type, owner_id, name, value) VALUES (?,?,?,?) " +
			"ON CONFLICT (owner_type, owner_id, name) DO UPDATE SET value=EXCLUDED.value"
	default:
		stmt = "INSERT OR REPLACE INTO dav_props (owner_type, owner_id, name, value) VALUES (?,?,?,?)"
	}
	_, err := s.db.Exec(s.dialect.q(stmt), ownerType, ownerID, name, value)
	return err
}

func (s *sqlStore) GetProps(ownerType, ownerID string) (map[string]string, error) {
	rows, err := s.db.Query(s.dialect.q(
		"SELECT name, value FROM dav_props WHERE owner_type=? AND owner_id=? ORDER BY name"),
		ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, rows.Err()
}

func (s *sqlStore) DeleteProp(ownerType, ownerID, name string) error {
	_, err := s.db.Exec(s.dialect.q(
		"DELETE FROM dav_props WHERE owner_type=? AND owner_id=? AND name=?"),
		ownerType, ownerID, name)
	return err
}

func (s *sqlStore) DeletePropsFor(ownerType, ownerID string) error {
	_, err := s.db.Exec(s.dialect.q(
		"DELETE FROM dav_props WHERE owner_type=? AND owner_id=?"),
		ownerType, ownerID)
	return err
}
