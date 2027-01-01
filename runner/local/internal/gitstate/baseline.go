package gitstate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

const (
	// baselineSchema is the layout version of a persisted baseline. A manifest
	// written by another version is refused instead of guessed at.
	baselineSchema = 1

	// maxFileBytes bounds one captured file and maxPayloadBytes one capture.
	maxFileBytes    = 32 << 20
	maxPayloadBytes = 512 << 20

	// maxManifestBytes bounds the persisted manifest.
	maxManifestBytes = 32 << 20

	// objectNameBytes is the length of a SHA-256 hex digest used as an object
	// name inside a baseline.
	objectNameBytes = 64

	kindFile    = "file"
	kindSymlink = "symlink"

	manifestName = "baseline.json"
	objectDir    = "objects"
)

// CaptureOptions selects what a capture inherits besides the tracked changes.
type CaptureOptions struct {
	// IncludeUntracked copies the untracked files the caller authorizes. When
	// it is false no untracked file is captured, whatever Paths says.
	IncludeUntracked bool
	// Paths authorizes untracked paths (or directories). An empty list means
	// every untracked path that passes the secret, cache and junk rules.
	Paths []string
}

// Content is the captured payload of one path.
type Content struct {
	// Mode is the Git index mode: 100644, 100755 or 120000.
	Mode string `json:"mode"`
	// Kind is "file" or "symlink"; the content of a link is its target text.
	Kind string `json:"kind"`
	Size int64  `json:"size"`
	// Digest is the SHA-256 of the stored bytes and names them in the store.
	Digest string `json:"sha256"`
	// OID is the Git blob identity, known for paths the index holds.
	OID string `json:"oid,omitempty"`
}

// Entry is one captured path in one layer.
type Entry struct {
	Path    string   `json:"path"`
	Layer   string   `json:"layer"`
	Deleted bool     `json:"deleted,omitempty"`
	Content *Content `json:"content,omitempty"`
}

// Manifest is the persisted description of one captured baseline. It is what a
// caller reviews and what Replay applies, so nothing is applied that was not
// recorded.
type Manifest struct {
	Schema     int       `json:"schema"`
	ID         string    `json:"id"`
	BaseCommit string    `json:"base_commit"`
	SourceHead string    `json:"source_head"`
	CreatedAt  time.Time `json:"created_at"`
	// Staged and Unstaged are the two change layers of the source; Untracked
	// lists only the files that were captured, Excluded the ones left out.
	Staged    []Change `json:"staged"`
	Unstaged  []Change `json:"unstaged"`
	Untracked []string `json:"untracked"`
	Excluded  []string `json:"excluded"`
	Entries   []Entry  `json:"entries"`
	Digest    string   `json:"digest"`
}

// Capture records the uncommitted state of the checkout at root as a baseline
// that any number of sibling workspaces can replay. The source is only ever
// read: no stash, no branch, no index write, no temporary commit. The capture
// is refused when the source changes while it is being read, and when the
// requested base commit is not the commit the changes were made against.
func Capture(ctx context.Context, root, base string, opts CaptureOptions, stateDir string) (Manifest, error) {
	repository, err := open(ctx, root)
	if err != nil {
		return Manifest{}, err
	}
	allow, err := repository.allowedUntrackedPaths(opts.Paths)
	if err != nil {
		return Manifest{}, err
	}
	store, err := openStore(stateDir, repository.root)
	if err != nil {
		return Manifest{}, err
	}
	before, err := repository.status(ctx)
	if err != nil {
		return Manifest{}, err
	}
	if len(before.conflicts) > 0 {
		return Manifest{}, fmt.Errorf("%w: %s has %d unresolved conflict(s), starting with %s",
			core.ErrConflict, repository.root, len(before.conflicts), before.conflicts[0])
	}
	baseCommit := strings.TrimSpace(base)
	if baseCommit == "" {
		if before.head.oid == "" {
			return Manifest{}, fmt.Errorf("%w: %s has no commit yet; a baseline starts from a commit",
				core.ErrInvalid, repository.root)
		}
		baseCommit = before.head.oid
	}
	baseOID, err := repository.resolveCommit(ctx, baseCommit)
	if err != nil {
		return Manifest{}, err
	}

	id, err := newID()
	if err != nil {
		return Manifest{}, err
	}
	if err := store.create(id); err != nil {
		return Manifest{}, err
	}
	// A half-written baseline is never loadable, because the manifest is
	// written last; drop the directory so a failed capture leaves no debris.
	done := false
	defer func() {
		if !done {
			store.remove(id)
		}
	}()
	capture := &payload{store: store, id: id}

	entries, untracked, excluded, err := collect(ctx, repository, before, opts, allow, capture)
	if err != nil {
		return Manifest{}, err
	}
	if baseOID != before.head.oid && len(entries) > 0 {
		return Manifest{}, fmt.Errorf("%w: %s is not the source HEAD %s; uncommitted changes can only be captured on top of the commit they were made against",
			core.ErrConflict, baseOID, describeOID(before.head.oid))
	}

	// Re-read the source: a status change, or a file whose bytes moved under
	// us, invalidates the whole snapshot rather than producing a half-consistent
	// baseline. The caller is expected to show the change and ask again.
	after, err := repository.status(ctx)
	if err != nil {
		return Manifest{}, err
	}
	if after.digest() != before.digest() {
		return Manifest{}, fmt.Errorf("%w: %s changed while the baseline was being captured", core.ErrConflict, repository.root)
	}
	if err := verifyWorktreePayload(repository.root, entries); err != nil {
		return Manifest{}, err
	}

	manifest := Manifest{
		Schema:     baselineSchema,
		ID:         id,
		BaseCommit: baseOID,
		SourceHead: before.head.oid,
		CreatedAt:  time.Now().UTC(),
		Staged:     before.staged,
		Unstaged:   before.unstaged,
		Untracked:  untracked,
		Excluded:   excluded,
		Entries:    entries,
	}
	if manifest.Digest, err = manifestDigest(manifest); err != nil {
		return Manifest{}, err
	}
	if err := store.save(manifest); err != nil {
		return Manifest{}, err
	}
	done = true
	return manifest, nil
}

// Replay applies one captured baseline to a freshly provisioned workspace that
// sits exactly on the captured base commit. The workspace must be clean: a
// baseline is never replayed over work that was done after provisioning, so a
// user's later edits cannot be overwritten. The source workspace is not
// touched, and the same baseline can be replayed to any number of siblings.
func Replay(ctx context.Context, root, id, stateDir string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%w: %q is not a baseline identifier", core.ErrInvalid, clip(id))
	}
	repository, err := open(ctx, root)
	if err != nil {
		return err
	}
	store, err := openStore(stateDir, repository.root)
	if err != nil {
		return err
	}
	manifest, err := store.load(id)
	if err != nil {
		return err
	}
	if _, err := repository.resolveCommit(ctx, manifest.BaseCommit); err != nil {
		return fmt.Errorf("%w: baseline %s starts from %s, which %s does not hold",
			core.ErrConflict, id, manifest.BaseCommit, repository.root)
	}
	current, err := repository.status(ctx)
	if err != nil {
		return err
	}
	if current.head.oid != manifest.BaseCommit {
		return fmt.Errorf("%w: %s is at %s instead of the baseline base %s",
			core.ErrConflict, repository.root, describeOID(current.head.oid), manifest.BaseCommit)
	}
	if !current.clean() {
		return fmt.Errorf("%w: %s already has uncommitted changes; a baseline is never replayed over them",
			core.ErrConflict, repository.root)
	}
	// The base tree decides which paths a replay may replace. Anything else it
	// would write has to be absent from the workspace first, so an ignored file
	// the status query never showed is not overwritten either.
	base, err := repository.treePaths(ctx, manifest.BaseCommit)
	if err != nil {
		return err
	}

	// The index is restored first, in one call, so a failure leaves either the
	// base index or the complete staged layer, never a mixture of both.
	if err := applyIndex(ctx, repository, store, manifest); err != nil {
		return err
	}
	if err := applyWorktree(repository.root, store, manifest, base); err != nil {
		return err
	}

	after, err := repository.status(ctx)
	if err != nil {
		return err
	}
	return compareLayers(manifest, after)
}

// collect reads every captured path exactly once. The staged layer comes from
// the object database, the other two from the working files.
func collect(ctx context.Context, repository repo, before snapshot, opts CaptureOptions, allow []string, capture *payload) ([]Entry, []string, []string, error) {
	entries := make([]Entry, 0, len(before.staged)+len(before.unstaged)+len(before.untracked))
	stagedPaths := make([]string, 0, len(before.staged))
	for _, c := range before.staged {
		if c.Status != "deleted" {
			stagedPaths = append(stagedPaths, c.Path)
		}
	}
	index, err := repository.indexEntries(ctx, stagedPaths)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, c := range before.staged {
		if c.Status == "deleted" {
			entries = append(entries, Entry{Path: c.Path, Layer: stagedLayer, Deleted: true})
			continue
		}
		record, ok := index[c.Path]
		if !ok {
			return nil, nil, nil, fmt.Errorf("%w: %s is staged as %s but has no index entry",
				core.ErrConflict, c.Path, c.Status)
		}
		kind, ok := kindForMode(record.mode)
		if !ok {
			return nil, nil, nil, fmt.Errorf("%w: %s has the unsupported index mode %s",
				core.ErrUnsupported, c.Path, clip(record.mode))
		}
		data, err := repository.blob(ctx, record.oid, maxFileBytes)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("gitstate: staged content of %s: %w", clip(c.Path), err)
		}
		if kind == kindSymlink {
			if err := checkLinkTarget(c.Path, string(data)); err != nil {
				return nil, nil, nil, err
			}
		}
		digest, err := capture.put(data)
		if err != nil {
			return nil, nil, nil, err
		}
		entries = append(entries, Entry{Path: c.Path, Layer: stagedLayer, Content: &Content{
			Mode: record.mode, Kind: kind, Size: int64(len(data)), Digest: digest, OID: record.oid,
		}})
	}

	for _, c := range before.unstaged {
		if c.Status == "deleted" {
			entries = append(entries, Entry{Path: c.Path, Layer: worktreeLayer, Deleted: true})
			continue
		}
		file, err := readWorktree(repository.root, c.Path, maxFileBytes)
		if err != nil {
			return nil, nil, nil, err
		}
		if !file.exists {
			return nil, nil, nil, fmt.Errorf("%w: %s disappeared while it was being captured", core.ErrConflict, clip(c.Path))
		}
		digest, err := capture.put(file.data)
		if err != nil {
			return nil, nil, nil, err
		}
		entries = append(entries, Entry{Path: c.Path, Layer: worktreeLayer, Content: &Content{
			Mode: file.mode(), Kind: file.kind, Size: int64(len(file.data)), Digest: digest,
		}})
	}

	untracked := make([]string, 0, len(before.untracked))
	excluded := make([]string, 0, len(before.untracked))
	for _, p := range before.untracked {
		allowed := authorized(p, allow)
		if !opts.IncludeUntracked || (len(allow) > 0 && !allowed) {
			excluded = append(excluded, p)
			continue
		}
		if include, _ := classifyUntracked(p, allowed); !include {
			excluded = append(excluded, p)
			continue
		}
		file, err := readWorktree(repository.root, p, maxFileBytes)
		if err != nil {
			return nil, nil, nil, err
		}
		if !file.exists {
			return nil, nil, nil, fmt.Errorf("%w: %s disappeared while it was being captured", core.ErrConflict, clip(p))
		}
		digest, err := capture.put(file.data)
		if err != nil {
			return nil, nil, nil, err
		}
		entries = append(entries, Entry{Path: p, Layer: untrackedLayer, Content: &Content{
			Mode: file.mode(), Kind: file.kind, Size: int64(len(file.data)), Digest: digest,
		}})
		untracked = append(untracked, p)
	}
	sortEntries(entries)
	sort.Strings(untracked)
	sort.Strings(excluded)
	return entries, untracked, excluded, nil
}

// applyIndex restores HEAD-to-index changes. An absent index record is written
// as a deletion; every other record is pinned to the object its content hashes
// to, so a damaged store cannot stage the wrong bytes.
func applyIndex(ctx context.Context, repository repo, snapshot store, manifest Manifest) error {
	var input bytes.Buffer
	zero := strings.Repeat("0", len(manifest.BaseCommit))
	for _, e := range manifest.Entries {
		if e.Layer != stagedLayer {
			continue
		}
		if err := checkRel(e.Path); err != nil {
			return err
		}
		if managed(e.Path) {
			return fmt.Errorf("%w: baseline %s names the managed path %s", core.ErrConflict, manifest.ID, clip(e.Path))
		}
		if e.Deleted {
			fmt.Fprintf(&input, "0 %s\t%s\x00", zero, e.Path)
			continue
		}
		if e.Content == nil {
			return fmt.Errorf("%w: baseline %s has no content for %s", core.ErrConflict, manifest.ID, clip(e.Path))
		}
		data, err := snapshot.get(manifest.ID, e.Content)
		if err != nil {
			return err
		}
		oid, err := repository.ensureBlob(ctx, e.Content.OID, data)
		if err != nil {
			return err
		}
		mode := e.Content.Mode
		if _, ok := kindForMode(mode); !ok {
			return fmt.Errorf("%w: baseline %s records the unsupported mode %q for %s",
				core.ErrConflict, manifest.ID, clip(mode), clip(e.Path))
		}
		fmt.Fprintf(&input, "%s %s\t%s\x00", mode, oid, e.Path)
	}
	return repository.updateIndex(ctx, input.Bytes())
}

// applyWorktree writes the working files. A path that appears in more than one
// layer takes the content of the deepest one, so a file that is staged and then
// edited again ends up with the working copy, exactly as in the source.
func applyWorktree(root string, snapshot store, manifest Manifest, base map[string]bool) error {
	plan := make(map[string]Entry, len(manifest.Entries))
	order := make([]string, 0, len(manifest.Entries))
	for _, e := range manifest.Entries {
		switch e.Layer {
		case stagedLayer, worktreeLayer, untrackedLayer:
		default:
			return fmt.Errorf("%w: baseline %s records the unknown layer %q",
				core.ErrConflict, manifest.ID, clip(e.Layer))
		}
		if err := checkRel(e.Path); err != nil {
			return err
		}
		if managed(e.Path) {
			return fmt.Errorf("%w: baseline %s names the managed path %s", core.ErrConflict, manifest.ID, clip(e.Path))
		}
		previous, seen := plan[e.Path]
		if !seen {
			order = append(order, e.Path)
			plan[e.Path] = e
			continue
		}
		if layerRank(e.Layer) >= layerRank(previous.Layer) {
			plan[e.Path] = e
		}
	}
	sort.Strings(order)
	for _, p := range order {
		e := plan[p]
		if e.Deleted {
			if err := removeWorktreeFile(root, e.Path); err != nil {
				return err
			}
			continue
		}
		if e.Content == nil {
			return fmt.Errorf("%w: baseline %s has no content for %s", core.ErrConflict, manifest.ID, clip(e.Path))
		}
		// A path the base commit does not hold is created, not replaced, so the
		// workspace must not already have a file there. An ignored file never
		// shows up in a status query, and it is still somebody's content.
		if !base[e.Path] {
			if err := requireAbsent(root, e.Path); err != nil {
				return err
			}
		}
		data, err := snapshot.get(manifest.ID, e.Content)
		if err != nil {
			return err
		}
		if err := writeWorktreeFile(root, e.Path, e.Content, data); err != nil {
			return err
		}
	}
	return nil
}

// requireAbsent refuses to create a path over anything that is already there.
func requireAbsent(root, rel string) error {
	full, err := joinPath(root, rel)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(full); err == nil {
		return fmt.Errorf("%w: %s already holds a file that the baseline would create", core.ErrConflict, clip(rel))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
	}
	return nil
}

func layerRank(layer string) int {
	switch layer {
	case stagedLayer:
		return 1
	case worktreeLayer:
		return 2
	case untrackedLayer:
		return 3
	}
	return 0
}

// compareLayers proves that the replayed workspace really holds the recorded
// state. A difference means the replay was partial, so the caller is told
// rather than handed a workspace that silently disagrees with its baseline.
func compareLayers(manifest Manifest, got snapshot) error {
	if diff := diffChanges(manifest.Staged, got.staged); diff != "" {
		return fmt.Errorf("%w: baseline %s did not replay its staged layer: %s", core.ErrConflict, manifest.ID, diff)
	}
	if diff := diffChanges(manifest.Unstaged, got.unstaged); diff != "" {
		return fmt.Errorf("%w: baseline %s did not replay its working layer: %s", core.ErrConflict, manifest.ID, diff)
	}
	if diff := diffStrings(manifest.Untracked, got.untracked); diff != "" {
		return fmt.Errorf("%w: baseline %s did not replay its untracked files: %s", core.ErrConflict, manifest.ID, diff)
	}
	return nil
}

func diffChanges(want, got []Change) string {
	seen := make(map[string]string, len(want))
	for _, c := range want {
		seen[c.Path] = c.Status
	}
	for _, c := range got {
		status, ok := seen[c.Path]
		if !ok {
			return fmt.Sprintf("%s is %s but the baseline recorded nothing", clip(c.Path), c.Status)
		}
		if status != c.Status {
			return fmt.Sprintf("%s is %s instead of %s", clip(c.Path), c.Status, status)
		}
		delete(seen, c.Path)
	}
	if len(seen) > 0 {
		missing := make([]string, 0, len(seen))
		for p := range seen {
			missing = append(missing, p)
		}
		sort.Strings(missing)
		return fmt.Sprintf("%s is missing", clip(missing[0]))
	}
	return ""
}

func diffStrings(want, got []string) string {
	if len(want) != len(got) {
		return fmt.Sprintf("%d files instead of %d", len(got), len(want))
	}
	for i := range want {
		if want[i] != got[i] {
			return fmt.Sprintf("%s instead of %s", clip(got[i]), clip(want[i]))
		}
	}
	return ""
}

// payload stores the captured bytes of one baseline, one file at a time, under
// a name derived from their SHA-256 so identical content is stored once.
type payload struct {
	store store
	id    string
	bytes int64
}

func (p *payload) put(data []byte) (string, error) {
	if int64(len(data)) > maxFileBytes {
		return "", fmt.Errorf("%w: a captured file exceeds %d bytes", core.ErrLimit, maxFileBytes)
	}
	p.bytes += int64(len(data))
	if p.bytes > maxPayloadBytes {
		return "", fmt.Errorf("%w: the captured baseline exceeds %d bytes", core.ErrLimit, maxPayloadBytes)
	}
	return p.store.put(p.id, data)
}

// store is the on-disk home of every baseline: <stateDir>/baselines/<id>/ with
// the content under objects/ and the manifest written last.
type store struct {
	dir string
}

// openStore prepares the baseline directory. It must live outside the
// repository being captured: a state directory inside the checkout would show
// up in the very status queries this package answers.
func openStore(stateDir, repoRoot string) (store, error) {
	if strings.TrimSpace(stateDir) == "" {
		return store{}, fmt.Errorf("%w: the runner has no baseline state directory", core.ErrInvalid)
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return store{}, fmt.Errorf("%w: baseline state directory %s: %v", core.ErrInvalid, stateDir, err)
	}
	abs = filepath.Clean(abs)
	// Resolve the state directory before comparing it with the repository: a
	// link in either path would otherwise hide which one contains the other.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	// Both directions are refused: a state directory inside the checkout would
	// appear in the status it is meant to explain, and a checkout inside the
	// state directory would be a workspace living in the archive of baselines.
	if inside(abs, repoRoot) || inside(repoRoot, abs) {
		return store{}, fmt.Errorf("%w: baseline state directory %s and repository %s must not contain each other",
			core.ErrInvalid, abs, repoRoot)
	}
	dir := filepath.Join(abs, "baselines")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return store{}, fmt.Errorf("gitstate: baseline state directory %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return store{}, fmt.Errorf("gitstate: baseline state directory %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return store{}, fmt.Errorf("%w: %s is not a plain directory", core.ErrConflict, dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return store{}, fmt.Errorf("%w: %s resolves nowhere", core.ErrConflict, dir)
	}
	return store{dir: resolved}, nil
}

func (s store) dirOf(id string) string     { return filepath.Join(s.dir, id) }
func (s store) objectsOf(id string) string { return filepath.Join(s.dir, id, objectDir) }

// create reserves the directory of one new baseline. The identifier is random,
// so an existing directory is never taken over.
func (s store) create(id string) error {
	if err := os.Mkdir(s.dirOf(id), 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: baseline %s already exists", core.ErrConflict, id)
		}
		return fmt.Errorf("gitstate: baseline %s: %w", id, err)
	}
	if err := os.Mkdir(s.objectsOf(id), 0o700); err != nil {
		return fmt.Errorf("gitstate: baseline %s: %w", id, err)
	}
	return nil
}

// remove drops a baseline this call created after the capture failed.
func (s store) remove(id string) { os.RemoveAll(s.dirOf(id)) }

func (s store) put(id string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:])
	target := filepath.Join(s.objectsOf(id), name)
	if existing, err := readBoundedFile(target, maxFileBytes); err == nil {
		if !bytes.Equal(existing, data) {
			return "", fmt.Errorf("%w: baseline %s holds different bytes under %s", core.ErrConflict, id, name)
		}
		return name, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		return "", err
	}
	return name, nil
}

// get returns the stored bytes of one content record, proving both their size
// and their digest so a damaged store can never be applied.
func (s store) get(id string, c *Content) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: baseline %s has no content record", core.ErrConflict, id)
	}
	if !validObjectName(c.Digest) {
		return nil, fmt.Errorf("%w: baseline %s names an object that is not a digest", core.ErrConflict, id)
	}
	data, err := readBoundedFile(filepath.Join(s.objectsOf(id), c.Digest), maxFileBytes)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: baseline %s is missing the content %s", core.ErrConflict, id, c.Digest)
		}
		return nil, err
	}
	if int64(len(data)) != c.Size {
		return nil, fmt.Errorf("%w: baseline %s holds %d bytes instead of %d for %s",
			core.ErrConflict, id, len(data), c.Size, c.Digest)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != c.Digest {
		return nil, fmt.Errorf("%w: baseline %s is damaged at %s", core.ErrConflict, id, c.Digest)
	}
	return data, nil
}

func (s store) save(m Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("gitstate: baseline %s: %w", m.ID, err)
	}
	return writeFileAtomic(filepath.Join(s.dirOf(m.ID), manifestName), append(data, '\n'), 0o600)
}

// load reads one persisted manifest and re-verifies that it is the baseline it
// claims to be: the identifier, the schema and its own digest must agree.
func (s store) load(id string) (Manifest, error) {
	data, err := readBoundedFile(filepath.Join(s.dirOf(id), manifestName), maxManifestBytes)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Manifest{}, fmt.Errorf("%w: baseline %s is unknown", core.ErrInvalid, id)
		}
		return Manifest{}, err
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: baseline %s has an unreadable manifest", core.ErrConflict, id)
	}
	if manifest.Schema != baselineSchema {
		return Manifest{}, fmt.Errorf("%w: baseline %s uses schema %d instead of %d",
			core.ErrConflict, id, manifest.Schema, baselineSchema)
	}
	if manifest.ID != id {
		return Manifest{}, fmt.Errorf("%w: baseline %s names itself %q", core.ErrConflict, id, clip(manifest.ID))
	}
	if !oidPattern.MatchString(manifest.BaseCommit) {
		return Manifest{}, fmt.Errorf("%w: baseline %s has a malformed base commit", core.ErrConflict, id)
	}
	sum, err := manifestDigest(manifest)
	if err != nil {
		return Manifest{}, err
	}
	if sum != manifest.Digest {
		return Manifest{}, fmt.Errorf("%w: baseline %s was modified after it was captured", core.ErrConflict, id)
	}
	if err := verifyManifest(manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// verifyManifest proves that a manifest describes one consistent capture before
// a single byte is applied: every entry must carry what its layer needs, no
// path may be recorded twice in one layer, and the recorded change lists must
// agree with the entries path by path.
func verifyManifest(m Manifest) error {
	type key struct{ layer, path string }
	seen := make(map[key]bool, len(m.Entries))
	paths := map[string]map[string]bool{stagedLayer: {}, worktreeLayer: {}, untrackedLayer: {}}
	for _, e := range m.Entries {
		layer, ok := paths[e.Layer]
		if !ok {
			return fmt.Errorf("%w: baseline %s records the unknown layer %q", core.ErrConflict, m.ID, clip(e.Layer))
		}
		if err := checkRel(e.Path); err != nil {
			return fmt.Errorf("%w: baseline %s records the unsafe path %s", core.ErrConflict, m.ID, clip(e.Path))
		}
		if managed(e.Path) {
			return fmt.Errorf("%w: baseline %s records the managed path %s", core.ErrConflict, m.ID, clip(e.Path))
		}
		k := key{layer: e.Layer, path: e.Path}
		if seen[k] {
			return fmt.Errorf("%w: baseline %s records %s twice in its %s layer", core.ErrConflict, m.ID, clip(e.Path), e.Layer)
		}
		seen[k] = true
		if e.Deleted {
			if e.Content != nil {
				return fmt.Errorf("%w: baseline %s records a deleted %s with content", core.ErrConflict, m.ID, e.Path)
			}
			layer[e.Path] = true
			continue
		}
		if e.Content == nil {
			return fmt.Errorf("%w: baseline %s records %s in its %s layer without content", core.ErrConflict, m.ID, clip(e.Path), e.Layer)
		}
		c := e.Content
		if _, ok := kindForMode(c.Mode); !ok {
			return fmt.Errorf("%w: baseline %s records the unsupported mode %q for %s", core.ErrConflict, m.ID, clip(c.Mode), clip(e.Path))
		}
		if (c.Kind == kindSymlink) != (c.Mode == "120000") {
			return fmt.Errorf("%w: baseline %s records the mode %q for a %s", core.ErrConflict, m.ID, clip(c.Mode), clip(c.Kind))
		}
		if !validObjectName(c.Digest) {
			return fmt.Errorf("%w: baseline %s records an unusable digest for %s", core.ErrConflict, m.ID, clip(e.Path))
		}
		if c.Size < 0 || c.Size > maxFileBytes {
			return fmt.Errorf("%w: baseline %s records %d bytes for %s", core.ErrConflict, m.ID, c.Size, clip(e.Path))
		}
		if e.Layer == stagedLayer && !oidPattern.MatchString(c.OID) {
			// The index cannot be restored without the object identity of the
			// staged blob, so a staged record without one is incomplete.
			return fmt.Errorf("%w: baseline %s records the staged %s without an object identity", core.ErrConflict, m.ID, clip(e.Path))
		}
		layer[e.Path] = true
	}
	if err := matchLayer(m, stagedLayer, m.Staged); err != nil {
		return err
	}
	if err := matchLayer(m, worktreeLayer, m.Unstaged); err != nil {
		return err
	}
	untracked := make(map[string]bool, len(m.Untracked))
	for _, p := range m.Untracked {
		if untracked[p] {
			return fmt.Errorf("%w: baseline %s lists %s twice as untracked", core.ErrConflict, m.ID, clip(p))
		}
		untracked[p] = true
	}
	return samePaths(m.ID, "untracked", paths[untrackedLayer], untracked)
}

func matchLayer(m Manifest, layer string, changes []Change) error {
	paths := make(map[string]bool, len(changes))
	for _, c := range changes {
		if paths[c.Path] {
			return fmt.Errorf("%w: baseline %s lists %s twice in its %s layer", core.ErrConflict, m.ID, clip(c.Path), layer)
		}
		paths[c.Path] = true
	}
	entries := make(map[string]bool, len(changes))
	for _, e := range m.Entries {
		if e.Layer == layer {
			entries[e.Path] = true
		}
	}
	return samePaths(m.ID, layer, entries, paths)
}

func samePaths(id, layer string, entries, recorded map[string]bool) error {
	for p := range entries {
		if !recorded[p] {
			return fmt.Errorf("%w: baseline %s records %s in its %s layer but not in its change list", core.ErrConflict, id, clip(p), layer)
		}
	}
	for p := range recorded {
		if !entries[p] {
			return fmt.Errorf("%w: baseline %s lists %s in its %s layer without an entry", core.ErrConflict, id, clip(p), layer)
		}
	}
	return nil
}

// manifestDigest covers every recorded field, so a hand-edited manifest is
// refused instead of applied.
func manifestDigest(m Manifest) (string, error) {
	stripped := m
	stripped.Digest = ""
	data, err := json.Marshal(stripped)
	if err != nil {
		return "", fmt.Errorf("gitstate: baseline %s: %w", m.ID, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// worktreeFile is one file read from a working tree without following a link.
type worktreeFile struct {
	kind   string
	data   []byte
	perm   os.FileMode
	exists bool
}

// mode reports the Git index mode that describes the file on disk.
func (f worktreeFile) mode() string {
	if f.kind == kindSymlink {
		return "120000"
	}
	if f.perm&0o111 != 0 {
		return "100755"
	}
	return "100644"
}

// readWorktree reads one checked path. The path is resolved without following a
// link in any component, a link is read as its target text and checked for
// escaping the workspace, and anything that is neither a regular file nor a
// link is refused.
func readWorktree(root, rel string, limit int64) (worktreeFile, error) {
	full, err := joinPath(root, rel)
	if err != nil {
		return worktreeFile{}, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return worktreeFile{}, nil
		}
		return worktreeFile{}, fmt.Errorf("gitstate: %s: %w", clip(rel), err)
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(full)
		if err != nil {
			return worktreeFile{}, fmt.Errorf("gitstate: %s: %w", clip(rel), err)
		}
		if err := checkLinkTarget(rel, target); err != nil {
			return worktreeFile{}, err
		}
		return worktreeFile{kind: kindSymlink, data: []byte(target), exists: true}, nil
	case info.Mode().IsRegular():
		data, err := readBoundedFile(full, limit)
		if err != nil {
			return worktreeFile{}, err
		}
		return worktreeFile{kind: kindFile, data: data, perm: info.Mode().Perm(), exists: true}, nil
	default:
		return worktreeFile{}, fmt.Errorf("%w: %s is neither a regular file nor a link", core.ErrUnsupported, clip(rel))
	}
}

// verifyWorktreePayload re-reads every captured working file and compares it
// with what was stored, so an editor saving during the capture invalidates the
// snapshot instead of producing a baseline that matches no moment in time.
func verifyWorktreePayload(root string, entries []Entry) error {
	for _, e := range entries {
		if e.Layer == stagedLayer || e.Deleted || e.Content == nil {
			continue
		}
		file, err := readWorktree(root, e.Path, maxFileBytes)
		if err != nil {
			return err
		}
		if !file.exists {
			return fmt.Errorf("%w: %s disappeared while it was being captured", core.ErrConflict, clip(e.Path))
		}
		sum := sha256.Sum256(file.data)
		if hex.EncodeToString(sum[:]) != e.Content.Digest {
			return fmt.Errorf("%w: %s changed while it was being captured", core.ErrConflict, clip(e.Path))
		}
	}
	return nil
}

// writeWorktreeFile restores one captured file or link. The write goes through
// a temporary file in the same directory, so an interrupted replay leaves
// either the base content or the captured content, never a partial file.
func writeWorktreeFile(root, rel string, c *Content, data []byte) error {
	full, err := joinPath(root, rel)
	if err != nil {
		return err
	}
	switch c.Kind {
	case kindSymlink:
		if err := checkLinkTarget(rel, string(data)); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
		}
		if info, err := os.Lstat(full); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if target, readErr := os.Readlink(full); readErr == nil && target == string(data) {
					return nil
				}
			}
			if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
			}
		}
		if err := os.Symlink(string(data), full); err != nil {
			return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
		}
		return nil
	case kindFile:
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
		}
		perm := os.FileMode(0o644)
		if c.Mode == "100755" {
			perm = 0o755
		}
		if err := writeFileAtomic(full, data, perm); err != nil {
			return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
		}
		return nil
	}
	return fmt.Errorf("%w: baseline content of %s has the unknown kind %q", core.ErrConflict, clip(rel), clip(c.Kind))
}

// removeWorktreeFile deletes one path a baseline records as deleted. A missing
// file is already the wanted state; a directory is refused rather than removed.
func removeWorktreeFile(root, rel string) error {
	full, err := joinPath(root, rel)
	if err != nil {
		return err
	}
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
	}
	if info.IsDir() {
		return fmt.Errorf("%w: %s is a directory, not the deleted file the baseline records", core.ErrConflict, clip(rel))
	}
	if err := os.Remove(full); err != nil {
		return fmt.Errorf("gitstate: %s: %w", clip(rel), err)
	}
	return nil
}

// checkLinkTarget refuses a link that leaves the workspace: an absolute target,
// a drive-qualified target, or enough parent components to climb above the root.
func checkLinkTarget(rel, target string) error {
	if target == "" || strings.ContainsAny(target, "\x00\r\n") {
		return fmt.Errorf("%w: %s has an unusable link target", core.ErrDenied, clip(rel))
	}
	p := filepath.ToSlash(target)
	if strings.HasPrefix(p, "/") || hasDriveLetter(p) || filepath.IsAbs(filepath.FromSlash(p)) {
		return fmt.Errorf("%w: %s links to the absolute path %s", core.ErrDenied, clip(rel), clip(target))
	}
	depth := 0
	if dir := path.Dir(rel); dir != "." && dir != "/" {
		depth = len(strings.Split(dir, "/"))
	}
	for _, part := range strings.Split(p, "/") {
		switch part {
		case "", ".":
		case "..":
			depth--
			if depth < 0 {
				return fmt.Errorf("%w: %s links outside the workspace", core.ErrDenied, clip(rel))
			}
		default:
			depth++
		}
	}
	return nil
}

// kindForMode maps a Git index mode to the content kind this package stores.
// A submodule (160000) has no supported representation and is refused.
func kindForMode(mode string) (string, bool) {
	switch mode {
	case "100644", "100755":
		return kindFile, true
	case "120000":
		return kindSymlink, true
	}
	return "", false
}

func validObjectName(name string) bool {
	if len(name) != objectNameBytes {
		return false
	}
	for _, c := range name {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// inside reports whether p is root or lies below it.
func inside(p, root string) bool {
	p, root = filepath.Clean(p), filepath.Clean(root)
	if samePath(p, root) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(p), strings.ToLower(strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator)))
}

// newID issues the identifier of one capture. Repeating a capture of the same
// state produces a new baseline, never one that overwrites an older record.
func newID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("gitstate: baseline identifier: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// sortEntries keeps the manifest in a stable order, which makes its digest
// comparable across captures of the same state.
func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Layer != entries[j].Layer {
			return layerRank(entries[i].Layer) < layerRank(entries[j].Layer)
		}
		return entries[i].Path < entries[j].Path
	})
}

// readBoundedFile reads a regular file without following a link and refuses one
// larger than limit.
func readBoundedFile(name string, limit int64) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", core.ErrConflict, name)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%w: %s holds %d bytes, more than the %d allowed", core.ErrLimit, name, info.Size(), limit)
	}
	handle, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	data, err := io.ReadAll(io.LimitReader(handle, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %s grew past the %d bytes allowed", core.ErrLimit, name, limit)
	}
	return data, nil
}

// writeFileAtomic replaces a file in one step, so a reader never sees half of
// it and a failed write leaves the previous content intact.
func writeFileAtomic(target string, data []byte, perm os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(target), ".qh-replay-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	fail := func(err error) error {
		temp.Close()
		os.Remove(name)
		return err
	}
	if _, err := temp.Write(data); err != nil {
		return fail(err)
	}
	if err := temp.Chmod(perm); err != nil {
		return fail(err)
	}
	if err := temp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, target); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// describeOID renders a commit identity for an error message.
func describeOID(oid string) string {
	if oid == "" {
		return "a branch without commits"
	}
	return oid
}
