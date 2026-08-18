// Package media implements the player's local media library.
//
// Every acquisition path — Admin UI upload today, controller download or
// removable-media import later — converges on this one abstraction
// (SPEC §5.5). Assets are immutable and content-addressed: bytes are stored
// under their SHA-256 digest and the display filename is metadata only.
//
// Ingest always follows the same shape:
//
//	staging/<temp>  --write+hash-->  verify  --rename-->  media/<ab>/<digest>
//
// The rename is atomic within the data directory, so a crash or power loss
// mid-ingest can leave a stray staging file but can never publish a partial
// or corrupt asset.
package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/ids"
	"github.com/phs/phs-signage/player/internal/store"
	"github.com/phs/phs-signage/shared/protocol"
)

// ErrUnsupportedType is returned for files the player cannot play.
var ErrUnsupportedType = errors.New("unsupported media type")

// Library owns the media directory and the asset index that describes it.
type Library struct {
	paths config.Paths
	store *store.Store
}

// New returns a Library over the given layout. Directories must already exist
// (see config.Paths.EnsureDirs).
func New(paths config.Paths, st *store.Store) *Library {
	return &Library{paths: paths, store: st}
}

// Path returns the absolute location of an asset's bytes.
func (l *Library) Path(a protocol.Asset) string {
	return l.pathForDigest(a.SHA256)
}

func (l *Library) pathForDigest(digest string) string {
	// Two-character fan-out keeps directory listings small on a Pi's SD card.
	return filepath.Join(l.paths.Media, digest[:2], digest)
}

// IngestResult describes the outcome of an ingest.
type IngestResult struct {
	Asset protocol.Asset
	// Duplicate is true when identical bytes were already in the library; the
	// existing asset is returned and no new copy is stored.
	Duplicate bool
}

// Ingest streams r into staging, hashes it, and publishes it into the media
// directory. name is the display filename and decides the media kind.
//
// The context is honoured while copying, so a cancelled upload does not leave
// the player writing gigabytes to the SD card.
func (l *Library) Ingest(ctx context.Context, name string, r io.Reader) (IngestResult, error) {
	name = sanitizeName(name)
	kind, contentType, ok := protocol.KindForFilename(name)
	if !ok {
		return IngestResult{}, fmt.Errorf("%w: %s", ErrUnsupportedType, filepath.Ext(name))
	}

	tmp, err := os.CreateTemp(l.paths.Staging, "ingest-*.part")
	if err != nil {
		return IngestResult{}, fmt.Errorf("create staging file: %w", err)
	}
	tmpName := tmp.Name()
	// Any early return must not leave the partial file behind. Once the file
	// is published, remove() on the (now missing) staging path is harmless.
	defer func() {
		tmp.Close()
		os.Remove(tmpName)
	}()

	hasher := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, hasher), &ctxReader{ctx: ctx, r: r})
	if err != nil {
		return IngestResult{}, fmt.Errorf("write staging file: %w", err)
	}
	if size == 0 {
		return IngestResult{}, errors.New("refusing to store an empty file")
	}
	// fsync before the rename: without it a power loss immediately after
	// publishing can leave a correctly named file with unwritten contents.
	if err := tmp.Sync(); err != nil {
		return IngestResult{}, fmt.Errorf("sync staging file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return IngestResult{}, fmt.Errorf("close staging file: %w", err)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))

	if existing, err := l.store.AssetBySHA256(ctx, digest); err == nil {
		if _, statErr := os.Stat(l.Path(existing)); statErr == nil {
			return IngestResult{Asset: existing, Duplicate: true}, nil
		}
		// Index says we have it but the bytes are gone; fall through and
		// republish under the same asset ID.
	} else if !errors.Is(err, store.ErrNotFound) {
		return IngestResult{}, err
	}

	if err := l.publish(tmpName, digest); err != nil {
		return IngestResult{}, err
	}

	asset := protocol.Asset{
		ID:          ids.New("asset"),
		Name:        name,
		Kind:        kind,
		Size:        size,
		SHA256:      digest,
		ContentType: contentType,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if existing, err := l.store.AssetBySHA256(ctx, digest); err == nil {
		asset.ID = existing.ID
		asset.CreatedAt = existing.CreatedAt
	}
	if err := l.store.PutAsset(ctx, asset); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Asset: asset}, nil
}

// publish moves a fully written, hashed staging file into its final
// content-addressed location.
func (l *Library) publish(stagingPath, digest string) error {
	dir := filepath.Join(l.paths.Media, digest[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create media directory: %w", err)
	}
	final := filepath.Join(dir, digest)
	if err := os.Rename(stagingPath, final); err != nil {
		return fmt.Errorf("publish asset: %w", err)
	}
	if err := os.Chmod(final, 0o644); err != nil {
		return fmt.Errorf("set asset permissions: %w", err)
	}
	// Sync the directory so the rename itself survives power loss.
	return syncDir(dir)
}

// Verify checks that an asset's bytes are present and match the recorded size
// and digest. checkDigest re-hashes the file, which is comparatively slow on
// a Pi, so callers pass false for cheap presence checks.
func (l *Library) Verify(a protocol.Asset, checkDigest bool) error {
	path := l.Path(a)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("asset %s (%s): file missing", a.ID, a.Name)
	}
	if err != nil {
		return fmt.Errorf("asset %s: %w", a.ID, err)
	}
	if info.Size() != a.Size {
		return fmt.Errorf("asset %s (%s): size is %d, expected %d", a.ID, a.Name, info.Size(), a.Size)
	}
	if !checkDigest {
		return nil
	}
	digest, err := hashFile(path)
	if err != nil {
		return fmt.Errorf("asset %s: %w", a.ID, err)
	}
	if digest != a.SHA256 {
		return fmt.Errorf("asset %s (%s): checksum mismatch", a.ID, a.Name)
	}
	return nil
}

// Assets returns the indexed library.
func (l *Library) Assets(ctx context.Context) ([]protocol.Asset, error) {
	return l.store.Assets(ctx)
}

// Asset returns one asset by ID.
func (l *Library) Asset(ctx context.Context, id string) (protocol.Asset, error) {
	return l.store.Asset(ctx, id)
}

// Delete removes an asset from the index and, unless the bytes are shared
// with another indexed asset, from disk.
func (l *Library) Delete(ctx context.Context, id string) error {
	asset, err := l.store.Asset(ctx, id)
	if err != nil {
		return err
	}
	if err := l.store.DeleteAsset(ctx, id); err != nil {
		return err
	}
	if _, err := l.store.AssetBySHA256(ctx, asset.SHA256); err == nil {
		return nil // another record still points at these bytes
	}
	if err := os.Remove(l.Path(asset)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove asset file: %w", err)
	}
	return nil
}

// Resolve looks up every asset a program needs and reports the ones that are
// missing or unusable. It never returns a partial success: callers use it to
// decide whether a program may be activated at all (P-004).
func (l *Library) Resolve(ctx context.Context, p protocol.Program, checkDigest bool) (map[string]protocol.Asset, []string) {
	assets := make(map[string]protocol.Asset)
	var problems []string
	for _, item := range p.Items {
		if _, done := assets[item.MediaID]; done {
			continue
		}
		asset, err := l.store.Asset(ctx, item.MediaID)
		if errors.Is(err, store.ErrNotFound) {
			problems = append(problems, fmt.Sprintf("media %s is not in the library", item.MediaID))
			continue
		}
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if item.SHA256 != "" && item.SHA256 != asset.SHA256 {
			problems = append(problems, fmt.Sprintf("media %s (%s) does not match the checksum the program pins", asset.ID, asset.Name))
			continue
		}
		if err := l.Verify(asset, checkDigest); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		assets[item.MediaID] = asset
	}
	return assets, problems
}

// Usage reports the number of indexed assets and their total size.
func (l *Library) Usage(ctx context.Context) (count int, bytes int64, err error) {
	assets, err := l.store.Assets(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, a := range assets {
		bytes += a.Size
	}
	return len(assets), bytes, nil
}

// CleanStaging deletes staging files older than maxAge. Anything in staging
// is by definition not in use (SPEC §5.3), so this is safe to run at startup
// to reclaim space after a crash mid-upload.
func (l *Library) CleanStaging(maxAge time.Duration) (removed int, err error) {
	entries, err := os.ReadDir(l.paths.Staging)
	if err != nil {
		return 0, fmt.Errorf("read staging: %w", err)
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(l.paths.Staging, e.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}

// CollectGarbage removes stored files that no indexed asset refers to. It is
// the retention policy hook from SPEC §5.5 item 7; it deliberately only
// considers the index, never the active program, because an asset in use is
// always indexed.
func (l *Library) CollectGarbage(ctx context.Context) (removed int, freed int64, err error) {
	assets, err := l.store.Assets(ctx)
	if err != nil {
		return 0, 0, err
	}
	keep := make(map[string]bool, len(assets))
	for _, a := range assets {
		keep[a.SHA256] = true
	}
	walkErr := filepath.WalkDir(l.paths.Media, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if keep[d.Name()] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if err := os.Remove(path); err == nil {
			removed++
			freed += info.Size()
		}
		return nil
	})
	return removed, freed, walkErr
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// sanitizeName reduces an uploaded filename to a safe display name. The name
// never determines where bytes are written, so this only has to produce
// something sane to show an operator.
func sanitizeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "upload"
	}
	if len(name) > 200 {
		ext := filepath.Ext(name)
		name = name[:200-len(ext)] + ext
	}
	return name
}

// ctxReader aborts a copy when the request context is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
