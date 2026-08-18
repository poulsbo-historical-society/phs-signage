// Package program turns a stored program definition into the single
// authoritative "this is what the display should be showing" record.
//
// Activation is the safety-critical part of the player (P-004). A program is
// only ever activated after every asset it references has been resolved and
// verified locally, and the pointer to it is replaced atomically:
//
//	staging/revision-<n>.json  --write+fsync-->  rename  -->  active/revision.json
//
// A failed, interrupted or power-cut activation therefore leaves the previous
// active revision completely intact — the worst case is an abandoned file in
// staging/, which is never read for playback.
package program

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/media"
	"github.com/phs/phs-signage/player/internal/store"
	"github.com/phs/phs-signage/shared/protocol"
)

// keyNextRevision is where the monotonic local revision counter lives in the
// store's key/value table.
const keyNextRevision = "next_revision"

// Revision is the on-disk record of an activated program. It is
// self-contained: the player can resume playback after a reboot by reading
// this file alone, without consulting the database (P-010).
type Revision struct {
	SchemaVersion int              `json:"schema_version"`
	Revision      int64            `json:"revision"`
	Source        protocol.Source  `json:"source"`
	Program       protocol.Program `json:"program"`
	// Assets maps media ID to the asset metadata that was verified at
	// activation time.
	Assets map[string]protocol.Asset `json:"assets"`
	// Paths maps media ID to the absolute file that was verified to exist.
	Paths       map[string]string `json:"paths"`
	ActivatedAt string            `json:"activated_at"`
}

// ErrNoActiveProgram means nothing has been activated yet.
var ErrNoActiveProgram = errors.New("no active program")

// ValidationError reports why a program could not be activated. It carries
// every problem found, so an operator sees the full list rather than fixing
// them one at a time.
type ValidationError struct {
	ProgramID string
	Problems  []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("program %s cannot be activated: %s", e.ProgramID, strings.Join(e.Problems, "; "))
}

// Activator owns the active/ and staging/ directories.
type Activator struct {
	paths config.Paths
	lib   *media.Library
	store *store.Store
	// DeepVerify re-hashes every asset before activation. It is off by
	// default: ingest already verified the bytes, and re-hashing several GB
	// on a Pi's SD card would delay startup by minutes.
	DeepVerify bool
}

// NewActivator returns an Activator over the given layout.
func NewActivator(paths config.Paths, lib *media.Library, st *store.Store) *Activator {
	return &Activator{paths: paths, lib: lib, store: st}
}

// Active reads the currently active revision. It returns ErrNoActiveProgram
// when nothing has been activated.
func (a *Activator) Active() (*Revision, error) {
	data, err := os.ReadFile(a.paths.ActiveRevisionFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoActiveProgram
	}
	if err != nil {
		return nil, fmt.Errorf("read active revision: %w", err)
	}
	var rev Revision
	if err := json.Unmarshal(data, &rev); err != nil {
		// A corrupt pointer must not wedge the player; the caller can fall
		// back to activating a program from the database.
		return nil, fmt.Errorf("parse active revision: %w", err)
	}
	return &rev, nil
}

// Validate resolves a program against the local media library and reports
// every reason it could not be played. It performs no side effects, so the
// Admin UI can call it to preview whether a program is playable.
func (a *Activator) Validate(ctx context.Context, p protocol.Program) (map[string]protocol.Asset, error) {
	if err := p.Validate(); err != nil {
		return nil, &ValidationError{ProgramID: p.ID, Problems: []string{err.Error()}}
	}
	assets, problems := a.lib.Resolve(ctx, p, a.DeepVerify)
	if len(problems) > 0 {
		return nil, &ValidationError{ProgramID: p.ID, Problems: problems}
	}
	return assets, nil
}

// Activate makes p the active program. It returns the new revision, or a
// *ValidationError leaving the previous revision untouched.
func (a *Activator) Activate(ctx context.Context, p protocol.Program, source protocol.Source) (*Revision, error) {
	assets, err := a.Validate(ctx, p)
	if err != nil {
		return nil, err
	}

	number, err := a.nextRevision(ctx)
	if err != nil {
		return nil, err
	}
	rev := &Revision{
		SchemaVersion: protocol.SchemaVersion,
		Revision:      number,
		Source:        source,
		Program:       p,
		Assets:        assets,
		Paths:         make(map[string]string, len(assets)),
		ActivatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	for id, asset := range assets {
		rev.Paths[id] = a.lib.Path(asset)
	}

	if err := a.commit(rev); err != nil {
		return nil, err
	}
	return rev, nil
}

// ActivateExplicit activates a revision whose number is chosen by the caller,
// which is how controller-supplied desired state will be applied (M4). It is
// rejected if the number does not move forward.
func (a *Activator) ActivateExplicit(ctx context.Context, number int64, p protocol.Program, source protocol.Source) (*Revision, error) {
	current, err := a.Active()
	if err != nil && !errors.Is(err, ErrNoActiveProgram) {
		return nil, err
	}
	if current != nil && number <= current.Revision {
		return nil, fmt.Errorf("revision %d is not newer than the active revision %d", number, current.Revision)
	}
	assets, err := a.Validate(ctx, p)
	if err != nil {
		return nil, err
	}
	rev := &Revision{
		SchemaVersion: protocol.SchemaVersion,
		Revision:      number,
		Source:        source,
		Program:       p,
		Assets:        assets,
		Paths:         make(map[string]string, len(assets)),
		ActivatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	for id, asset := range assets {
		rev.Paths[id] = a.lib.Path(asset)
	}
	if err := a.commit(rev); err != nil {
		return nil, err
	}
	// Keep the local counter ahead of a controller-chosen number so a later
	// local activation cannot collide with it.
	a.store.SetValue(ctx, keyNextRevision, strconv.FormatInt(number+1, 10))
	return rev, nil
}

// commit writes the revision to staging and atomically moves it into place.
func (a *Activator) commit(rev *Revision) error {
	data, err := json.MarshalIndent(rev, "", "  ")
	if err != nil {
		return fmt.Errorf("encode revision: %w", err)
	}
	staged := filepath.Join(a.paths.Staging, fmt.Sprintf("revision-%d.json", rev.Revision))
	if err := writeFileSync(staged, data); err != nil {
		return err
	}
	target := a.paths.ActiveRevisionFile()
	if err := os.Rename(staged, target); err != nil {
		os.Remove(staged)
		return fmt.Errorf("activate revision %d: %w", rev.Revision, err)
	}
	// Without syncing the directory the rename itself can be lost on power
	// failure, and the player would come back on the previous revision.
	return syncDir(filepath.Dir(target))
}

// Deactivate removes the active program pointer. Playback stops; nothing in
// the media library is touched.
func (a *Activator) Deactivate() error {
	err := os.Remove(a.paths.ActiveRevisionFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear active revision: %w", err)
	}
	return syncDir(a.paths.Active)
}

func (a *Activator) nextRevision(ctx context.Context) (int64, error) {
	raw, err := a.store.GetValue(ctx, keyNextRevision)
	next := int64(1)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return 0, err
	default:
		parsed, convErr := strconv.ParseInt(raw, 10, 64)
		if convErr == nil {
			next = parsed
		}
	}
	// Never reuse a number that the on-disk revision already claims, even if
	// the database was restored from an older copy.
	if active, err := a.Active(); err == nil && active.Revision >= next {
		next = active.Revision + 1
	}
	if err := a.store.SetValue(ctx, keyNextRevision, strconv.FormatInt(next+1, 10)); err != nil {
		return 0, err
	}
	return next, nil
}

// CleanStagedRevisions removes revision files left in staging by interrupted
// activations. Anything in staging is by definition not active.
func (a *Activator) CleanStagedRevisions() (int, error) {
	entries, err := os.ReadDir(a.paths.Staging)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "revision-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if err := os.Remove(filepath.Join(a.paths.Staging, e.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}

func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
