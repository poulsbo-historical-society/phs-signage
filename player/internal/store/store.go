// Package store is the player's local structured persistence: the media
// index, program definitions and a small key/value table for state that must
// survive reboot (P-010).
//
// It uses SQLite through the pure-Go modernc driver so the player still
// cross-compiles to arm64 with CGO disabled and ships as a single binary.
// Bulk media bytes are *not* stored here — they live in the content-addressed
// media directory; the database only indexes them.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/phs/phs-signage/shared/protocol"
)

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("store: not found")

// Store wraps the player database.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the database at path and applies migrations.
// Use ":memory:" for tests.
func Open(path string) (*Store, error) {
	dsn := path
	if path != ":memory:" {
		// WAL keeps readers from blocking the writer, and synchronous=NORMAL
		// is the recommended durability/perf tradeoff under WAL. busy_timeout
		// covers the brief overlap between HTTP handlers and the playback
		// loop touching the database at once.
		dsn = path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// SQLite tolerates concurrent readers but a single writer; keeping one
	// connection avoids SQLITE_BUSY entirely at this scale.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the underlying handle for callers that need a transaction.
func (s *Store) DB() *sql.DB { return s.db }

// migrations are applied in order; each is recorded in schema_migrations so
// re-running is a no-op. Never edit an applied migration — append a new one.
var migrations = []struct {
	name string
	stmt string
}{
	{
		name: "0001_initial",
		stmt: `
CREATE TABLE assets (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    kind          TEXT NOT NULL,
    size          INTEGER NOT NULL,
    sha256        TEXT NOT NULL,
    content_type  TEXT NOT NULL,
    created_at    TEXT NOT NULL
);
CREATE UNIQUE INDEX assets_sha256 ON assets(sha256);

CREATE TABLE programs (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL,
    loop_program     INTEGER NOT NULL DEFAULT 1,
    operator_visible INTEGER NOT NULL DEFAULT 0,
    updated_at       TEXT NOT NULL
);

CREATE TABLE program_items (
    program_id       TEXT NOT NULL REFERENCES programs(id) ON DELETE CASCADE,
    position         INTEGER NOT NULL,
    kind             TEXT NOT NULL,
    media_id         TEXT NOT NULL,
    sha256           TEXT NOT NULL DEFAULT '',
    duration_seconds INTEGER NOT NULL DEFAULT 0,
    label            TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (program_id, position)
);
CREATE INDEX program_items_media ON program_items(media_id);

CREATE TABLE kv (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
`,
	},
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	for _, m := range migrations {
		var seen int
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, m.name).Scan(&seen)
		if err != nil {
			return fmt.Errorf("check migration %s: %w", m.name, err)
		}
		if seen > 0 {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, m.stmt); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`,
			m.name, time.Now().UTC().Format(time.RFC3339)); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", m.name, err)
		}
	}
	return nil
}

// --- key/value state -------------------------------------------------------

// GetValue returns the string stored under key, or ErrNotFound.
func (s *Store) GetValue(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get %s: %w", key, err)
	}
	return v, nil
}

// SetValue stores value under key.
func (s *Store) SetValue(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value)
	if err != nil {
		return fmt.Errorf("set %s: %w", key, err)
	}
	return nil
}

// --- assets ----------------------------------------------------------------

// PutAsset inserts or replaces an asset record.
func (s *Store) PutAsset(ctx context.Context, a protocol.Asset) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if a.CreatedAt == "" {
		a.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO assets (id, name, kind, size, sha256, content_type, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    name = excluded.name, kind = excluded.kind, size = excluded.size,
    sha256 = excluded.sha256, content_type = excluded.content_type`,
		a.ID, a.Name, string(a.Kind), a.Size, a.SHA256, a.ContentType, a.CreatedAt)
	if err != nil {
		return fmt.Errorf("put asset %s: %w", a.ID, err)
	}
	return nil
}

// Asset returns one asset by ID.
func (s *Store) Asset(ctx context.Context, id string) (protocol.Asset, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, name, kind, size, sha256, content_type, created_at FROM assets WHERE id = ?`, id)
	return scanAsset(row)
}

// AssetBySHA256 finds an existing asset with the same content, which is how
// duplicate uploads are collapsed.
func (s *Store) AssetBySHA256(ctx context.Context, digest string) (protocol.Asset, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, name, kind, size, sha256, content_type, created_at FROM assets WHERE sha256 = ?`, digest)
	return scanAsset(row)
}

// Assets lists the media library, newest first.
func (s *Store) Assets(ctx context.Context) ([]protocol.Asset, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, kind, size, sha256, content_type, created_at FROM assets ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list assets: %w", err)
	}
	defer rows.Close()
	var out []protocol.Asset
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAsset removes the asset record. It fails if the asset is still
// referenced by a program, so the caller can report a useful error instead of
// silently breaking a playlist.
func (s *Store) DeleteAsset(ctx context.Context, id string) error {
	var refs int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM program_items WHERE media_id = ?`, id).Scan(&refs); err != nil {
		return fmt.Errorf("check references for %s: %w", id, err)
	}
	if refs > 0 {
		return fmt.Errorf("asset %s is used by %d program item(s)", id, refs)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM assets WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete asset %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AssetUsage reports how many program items reference each asset ID.
func (s *Store) AssetUsage(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT media_id, COUNT(*) FROM program_items GROUP BY media_id`)
	if err != nil {
		return nil, fmt.Errorf("asset usage: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanAsset(row scanner) (protocol.Asset, error) {
	var a protocol.Asset
	var kind string
	err := row.Scan(&a.ID, &a.Name, &kind, &a.Size, &a.SHA256, &a.ContentType, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, fmt.Errorf("scan asset: %w", err)
	}
	a.Kind = protocol.MediaKind(kind)
	return a, nil
}
