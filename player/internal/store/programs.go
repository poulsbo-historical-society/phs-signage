package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

// SaveProgram inserts or replaces a program and its ordered items in one
// transaction, so a program is never half-written.
func (s *Store) SaveProgram(ctx context.Context, p protocol.Program) error {
	if err := p.Validate(); err != nil {
		return err
	}
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save program: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO programs (id, name, loop_program, operator_visible, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    name = excluded.name, loop_program = excluded.loop_program,
    operator_visible = excluded.operator_visible, updated_at = excluded.updated_at`,
		p.ID, p.Name, boolToInt(p.Loop), boolToInt(p.OperatorVisible), p.UpdatedAt); err != nil {
		return fmt.Errorf("save program %s: %w", p.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM program_items WHERE program_id = ?`, p.ID); err != nil {
		return fmt.Errorf("clear items for %s: %w", p.ID, err)
	}
	for i, it := range p.Items {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO program_items (program_id, position, kind, media_id, sha256, duration_seconds, label)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
			p.ID, i, string(it.Kind), it.MediaID, it.SHA256, it.DurationSeconds, it.Label); err != nil {
			return fmt.Errorf("save item %d of %s: %w", i, p.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit program %s: %w", p.ID, err)
	}
	return nil
}

// Program loads one program with its items in order.
func (s *Store) Program(ctx context.Context, id string) (protocol.Program, error) {
	var p protocol.Program
	var loop, visible int
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, loop_program, operator_visible, updated_at FROM programs WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &loop, &visible, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, fmt.Errorf("load program %s: %w", id, err)
	}
	p.Loop = loop != 0
	p.OperatorVisible = visible != 0
	p.Items, err = s.programItems(ctx, id)
	return p, err
}

func (s *Store) programItems(ctx context.Context, programID string) ([]protocol.ProgramItem, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT kind, media_id, sha256, duration_seconds, label
FROM program_items WHERE program_id = ? ORDER BY position`, programID)
	if err != nil {
		return nil, fmt.Errorf("load items for %s: %w", programID, err)
	}
	defer rows.Close()
	var out []protocol.ProgramItem
	for rows.Next() {
		var it protocol.ProgramItem
		var kind string
		if err := rows.Scan(&kind, &it.MediaID, &it.SHA256, &it.DurationSeconds, &it.Label); err != nil {
			return nil, fmt.Errorf("scan item: %w", err)
		}
		it.Kind = protocol.MediaKind(kind)
		out = append(out, it)
	}
	return out, rows.Err()
}

// Programs lists all programs by name. Items are populated.
func (s *Store) Programs(ctx context.Context) ([]protocol.Program, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, loop_program, operator_visible, updated_at FROM programs ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, fmt.Errorf("list programs: %w", err)
	}
	var out []protocol.Program
	for rows.Next() {
		var p protocol.Program
		var loop, visible int
		if err := rows.Scan(&p.ID, &p.Name, &loop, &visible, &p.UpdatedAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan program: %w", err)
		}
		p.Loop = loop != 0
		p.OperatorVisible = visible != 0
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Items are loaded after the outer cursor is closed: the store holds a
	// single connection, so a nested query would deadlock.
	for i := range out {
		items, err := s.programItems(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Items = items
	}
	return out, nil
}

// DeleteProgram removes a program and its items.
func (s *Store) DeleteProgram(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM programs WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete program %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ProgramCount returns the number of stored programs.
func (s *Store) ProgramCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM programs`).Scan(&n)
	return n, err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
