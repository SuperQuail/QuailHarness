// Package checkpoint stores immutable filesystem snapshots and applies three-way changes.
package checkpoint

import (
	"context"
	"errors"
	"slices"
)

// Preview verifies the plan and persists only its resulting objects.
func (s *Store) Preview(ctx context.Context, p Plan, resolutions map[string][]byte) (Snapshot, error) {
	expected, out, err := s.plan(ctx, p.Before, p.After, p.Current)
	if err != nil {
		return Snapshot{}, err
	}
	if !slices.Equal(expected.Changes, p.Changes) || !slices.Equal(expected.Conflicts, p.Conflicts) {
		return Snapshot{}, errors.New("checkpoint plan mismatch")
	}
	if err = s.resolve(expected, out, resolutions); err != nil {
		return Snapshot{}, err
	}
	if err = ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	return s.save(out)
}

type Options struct {
	// Exclude contains literal workspace-relative paths, including their descendants.
	Exclude []string
	// Ignored contains exact slash-separated paths from Git. A directory
	// entry covers its descendants. Ignored contents are never read.
	Ignored map[string]bool
	// AutoLimit is nonzero for partial observations only. Entries over the
	// limit are marked, never mistaken for missing paths.
	AutoLimit int64
	Skipped   map[string]bool
	Cache     *Cache
	// Targets restricts automatic file-tool observations to their declared
	// paths and the ancestor directories needed for a valid tree.
	Targets []string
}

type Store struct{ dir string }
type Snapshot struct{ ID string }

// Before and After are content hashes, "dir" for directories or "" for absence.
// Kind is "add", "delete" or "modify". Modes are permission bits.
type Change struct {
	Path, Before, After, Kind string
	BeforeMode, AfterMode     uint32
}
type Conflict struct{ Path, Reason string }
type Plan struct {
	Before, After, Current string
	Changes                []Change
	Conflicts              []Conflict
}

func Open(dir string) (*Store, error) { return openStore(dir) }
func (s *Store) Capture(ctx context.Context, root string, opts Options) (Snapshot, error) {
	return s.capture(ctx, root, opts)
}
func (s *Store) Changes(ctx context.Context, before, after string) ([]Change, error) {
	return s.changes(ctx, before, after)
}
func (s *Store) Read(ctx context.Context, id, path string) ([]byte, error) {
	return s.read(ctx, id, path)
}
func (s *Store) Materialize(ctx context.Context, id, emptyRoot string) error {
	return s.materialize(ctx, id, emptyRoot)
}

// Plan applies before → after to current. Swap before and after for undo.
func (s *Store) Plan(ctx context.Context, before, after, current string) (Plan, error) {
	p, _, err := s.plan(ctx, before, after, current)
	return p, err
}

// Apply requires exactly one resolution per conflict. nil deletes, []byte{} creates an empty file.
func (s *Store) Apply(ctx context.Context, root string, p Plan, resolutions map[string][]byte, opts Options) (Snapshot, error) {
	return s.apply(ctx, root, p, resolutions, opts)
}
func (s *Store) Recover(ctx context.Context, root string, opts Options) error {
	return s.recover(ctx, root, opts)
}
