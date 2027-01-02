package gitstate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

const (
	// DefaultLogLimit and MaxLogLimit bound a history query; a caller asking
	// for more is refused instead of silently truncated.
	DefaultLogLimit = 50
	MaxLogLimit     = 500

	// maxPathspecs bounds one path filter list.
	maxPathspecs = 512

	// stagedLayer, worktreeLayer and untrackedLayer name where a captured path
	// came from: HEAD to index, index to working files, or neither.
	stagedLayer    = "staged"
	worktreeLayer  = "worktree"
	untrackedLayer = "untracked"
)

var (
	// oidPattern accepts a full frozen commit OID: 40 hex digits for SHA-1 and
	// 64 for SHA-256 repositories. Short OIDs and ref names are refused.
	oidPattern = regexp.MustCompile(`^[0-9a-f]{40}(?:[0-9a-f]{24})?$`)

	// idPattern accepts a baseline identifier issued by Capture.
	idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Change is one repository-relative path in a status layer.
type Change struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// Commit is one entry of the history.
type Commit struct {
	OID     string    `json:"oid"`
	Parents []string  `json:"parents,omitempty"`
	Author  string    `json:"author"`
	Email   string    `json:"email"`
	When    time.Time `json:"when"`
	Subject string    `json:"subject"`
}

// Branch is one local branch.
type Branch struct {
	Name     string `json:"name"`
	OID      string `json:"oid"`
	Current  bool   `json:"current"`
	Upstream string `json:"upstream,omitempty"`
}

// DiffOptions selects the two sides of a rendered diff and the paths it covers.
type DiffOptions struct {
	Staged bool
	Base   string
	Paths  []string
}

// repo is one verified checkout root. Git is always executed in that root, so
// every path Git reports is relative to it.
type repo struct {
	root   string
	common string
	git    handle
}

// open verifies that root is the root of a Git checkout and returns a handle
// that can only address it. A plain directory is reported as invalid, never
// silently treated as an empty repository.
func open(ctx context.Context, root string) (repo, error) {
	if strings.TrimSpace(root) == "" {
		return repo{}, fmt.Errorf("%w: empty checkout root", core.ErrInvalid)
	}
	h, err := newHandle()
	if err != nil {
		return repo{}, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return repo{}, fmt.Errorf("%w: checkout root %s: %v", core.ErrInvalid, root, err)
	}
	// The caller's root may sit behind a link (a temporary directory on some
	// systems does); every path derived from it must not.
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return repo{}, fmt.Errorf("%w: checkout root %s: %v", core.ErrInvalid, abs, err)
	}
	info, err := os.Lstat(real)
	if err != nil || !info.IsDir() {
		return repo{}, fmt.Errorf("%w: %s is not a directory", core.ErrInvalid, abs)
	}
	// A linked worktree has a gitfile. Do not discover a parent repository
	// if the selected directory is plain or the marker disappears mid-call.
	marker, err := os.Lstat(filepath.Join(real, ".git"))
	if err != nil || !marker.IsDir() && !marker.Mode().IsRegular() {
		return repo{}, fmt.Errorf("%w: missing or unsafe Git marker", core.ErrInvalid)
	}
	h.env = append(h.env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(real))
	out, err := h.raw(ctx, real, maxListBytes, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	if err != nil {
		return repo{}, fmt.Errorf("%w: %s is not a Git checkout: %w", core.ErrInvalid, abs, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 2 || !samePath(strings.TrimSuffix(lines[0], "\r"), real) {
		return repo{}, fmt.Errorf("%w: %s is not the root of a Git checkout", core.ErrInvalid, abs)
	}
	common := cleanPath(strings.TrimSuffix(lines[1], "\r"))
	if !filepath.IsAbs(common) {
		return repo{}, core.ErrInvalid
	}
	return repo{root: real, common: common, git: h}, nil
}

// headResult is the resolved HEAD of a checkout. An unborn branch has a name
// but no commit, and a fresh repository has neither.
type headResult struct {
	oid      string
	branch   string
	detached bool
}

// head resolves HEAD without touching the index. An empty OID means the
// repository has no commit yet, which every query supports.
func (r repo) head(ctx context.Context) (headResult, error) {
	var out headResult
	ref, err := r.git.text(ctx, r.root, "symbolic-ref", "--quiet", "HEAD")
	if err == nil {
		name, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok || strings.TrimSpace(name) == "" {
			return headResult{}, fmt.Errorf("%w: %s has an unexpected HEAD reference %q", core.ErrInvalid, r.root, ref)
		}
		out.branch = name
	} else if code, ok := exitCode(err); !ok || code != 1 {
		// symbolic-ref exits 1 on a detached HEAD; anything else is a real
		// failure and must not be mistaken for a detached checkout.
		return headResult{}, err
	} else {
		out.detached = true
	}
	oid, err := r.git.text(ctx, r.root, "rev-parse", "--verify", "--quiet", "--end-of-options", "HEAD^{commit}")
	if err == nil {
		if !oidPattern.MatchString(oid) {
			return headResult{}, fmt.Errorf("%w: %s reported an unexpected HEAD identity %q", core.ErrInvalid, r.root, oid)
		}
		out.oid = oid
		return out, nil
	}
	if code, ok := exitCode(err); ok && code == 1 {
		// No commit yet. An unborn branch still reports its name above.
		return out, nil
	}
	return headResult{}, err
}

// resolveCommit pins a caller-supplied revision to a full commit OID. The
// revision is fenced by --end-of-options so it can never be read as an option.
func (r repo) resolveCommit(ctx context.Context, revision string) (string, error) {
	if strings.TrimSpace(revision) == "" || strings.ContainsAny(revision, "\x00\r\n") {
		return "", fmt.Errorf("%w: %q is not a usable revision", core.ErrInvalid, revision)
	}
	oid, err := r.git.text(ctx, r.root, "rev-parse", "--verify", "--quiet", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%w: %s does not resolve to a commit of %s: %w", core.ErrInvalid, revision, r.root, err)
	}
	if !oidPattern.MatchString(oid) {
		return "", fmt.Errorf("%w: %s resolved to the unexpected identity %q", core.ErrInvalid, revision, oid)
	}
	return oid, nil
}

// snapshot is one full read of the checkout: both change layers, the untracked
// list and any unmerged path.
type snapshot struct {
	head      headResult
	staged    []Change
	unstaged  []Change
	untracked []string
	conflicts []string
}

// clean reports whether the checkout holds nothing that a replay could
// overwrite.
func (s snapshot) clean() bool {
	return len(s.staged) == 0 && len(s.unstaged) == 0 && len(s.untracked) == 0 && len(s.conflicts) == 0
}

// digest is a stable summary of the snapshot, used to prove that the source
// did not move while a baseline was being captured.
func (s snapshot) digest() string {
	var b strings.Builder
	b.WriteString(s.head.oid)
	b.WriteString("|")
	b.WriteString(s.head.branch)
	b.WriteString("|")
	for _, c := range s.staged {
		b.WriteString("S:" + c.Status + ":" + c.Path + "|")
	}
	for _, c := range s.unstaged {
		b.WriteString("W:" + c.Status + ":" + c.Path + "|")
	}
	for _, p := range s.untracked {
		b.WriteString("U:" + p + "|")
	}
	for _, p := range s.conflicts {
		b.WriteString("C:" + p + "|")
	}
	return b.String()
}

// status reads both layers with rename detection disabled, so every path is
// reported once with its own code. Managed paths (Git's own administration
// directory and the workspace pool) are dropped: they belong to the product,
// not to the user's work.
//
// The output is parsed untrimmed on purpose: a porcelain entry begins with two
// state columns, so an unstaged change reads " M path" and trimming the answer
// would destroy the first entry. Paths are never unquoted or re-split here, so a
// name holding a space or a newline survives intact.
func (r repo) status(ctx context.Context) (snapshot, error) {
	data, err := r.git.raw(ctx, r.root, maxListBytes,
		"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignored=no")
	if err != nil {
		return snapshot{}, err
	}
	snap := snapshot{}
	for _, token := range strings.Split(string(data), "\x00") {
		if token == "" {
			continue
		}
		if len(token) < 4 || token[2] != ' ' {
			return snapshot{}, fmt.Errorf("%w: %s reported an unreadable status entry %q", core.ErrInvalid, r.root, clip(token))
		}
		x, y, raw := token[0], token[1], token[3:]
		p, err := reportedPath(raw)
		if err != nil {
			return snapshot{}, err
		}
		if managed(p) {
			continue
		}
		switch {
		case x == '?' && y == '?':
			snap.untracked = append(snap.untracked, p)
			continue
		case x == '!' || y == '!':
			continue
		case x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D'):
			snap.conflicts = append(snap.conflicts, p)
			continue
		}
		if name, ok := layerCode(x); ok {
			snap.staged = append(snap.staged, Change{Path: p, Status: name})
		} else if x != ' ' && x != '?' {
			return snapshot{}, fmt.Errorf("%w: %s reported the unknown index state %q for %s", core.ErrInvalid, r.root, string(x), p)
		}
		if name, ok := layerCode(y); ok {
			snap.unstaged = append(snap.unstaged, Change{Path: p, Status: name})
		} else if y != ' ' && y != '?' {
			return snapshot{}, fmt.Errorf("%w: %s reported the unknown working state %q for %s", core.ErrInvalid, r.root, string(y), p)
		}
	}
	sortChanges(snap.staged)
	sortChanges(snap.unstaged)
	sort.Strings(snap.untracked)
	sort.Strings(snap.conflicts)
	snap.head, err = r.head(ctx)
	if err != nil {
		return snapshot{}, err
	}
	return snap, nil
}

// layerCode names one side of a porcelain status pair.
func layerCode(code byte) (string, bool) {
	switch code {
	case 'A':
		return "added", true
	case 'M':
		return "modified", true
	case 'D':
		return "deleted", true
	case 'T':
		return "typechange", true
	}
	return "", false
}

func sortChanges(list []Change) {
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
}

// diff renders the requested comparison. Both sides are pinned: an empty base
// with Staged compares the index against HEAD (against the empty tree when the
// branch has no commit yet), an empty base without Staged compares the working
// files against the index, and a non-empty base compares against that commit.
func (r repo) diff(ctx context.Context, opts DiffOptions) (string, error) {
	paths, err := r.pathspecs(opts.Paths)
	if err != nil {
		return "", err
	}
	args := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-relative"}
	if opts.Staged {
		args = append(args, "--cached")
	}
	if strings.TrimSpace(opts.Base) != "" {
		oid, err := r.resolveCommit(ctx, opts.Base)
		if err != nil {
			return "", err
		}
		args = append(args, oid)
	}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	data, err := r.git.raw(ctx, r.root, maxDiffBytes, args...)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// log reads at most limit commits from HEAD. A repository without commits has
// an empty history, not an error.
func (r repo) log(ctx context.Context, limit int) ([]Commit, error) {
	if limit <= 0 {
		limit = DefaultLogLimit
	}
	if limit > MaxLogLimit {
		return nil, fmt.Errorf("%w: log limit %d exceeds %d", core.ErrLimit, limit, MaxLogLimit)
	}
	h, err := r.head(ctx)
	if err != nil {
		return nil, err
	}
	if h.oid == "" {
		return nil, nil
	}
	// Every field ends with a NUL, including the last one, so the newline Git
	// writes between commits belongs to the next record's first token. A commit
	// can never contain a NUL, so the fields are grouped by position.
	data, err := r.git.raw(ctx, r.root, maxListBytes, "log",
		"-n", strconv.Itoa(limit),
		"--no-color", "--no-show-signature", "--no-notes", "--no-relative",
		"--format=%H%x00%P%x00%an%x00%ae%x00%aI%x00%s%x00")
	if err != nil {
		return nil, err
	}
	tokens := strings.Split(string(data), "\x00")
	commits := make([]Commit, 0, limit)
	for i := 0; i+5 < len(tokens); i += 6 {
		oid := strings.TrimLeft(tokens[i], "\r\n")
		if !oidPattern.MatchString(oid) {
			return nil, fmt.Errorf("%w: %s reported the unexpected commit identity %q", core.ErrInvalid, r.root, clip(oid))
		}
		when, err := time.Parse(time.RFC3339, strings.TrimSpace(tokens[i+4]))
		if err != nil {
			return nil, fmt.Errorf("%w: %s reported an unreadable commit date %q", core.ErrInvalid, r.root, clip(tokens[i+4]))
		}
		entry := Commit{
			OID:     oid,
			Author:  strings.TrimSpace(tokens[i+2]),
			Email:   strings.TrimSpace(tokens[i+3]),
			When:    when,
			Subject: strings.TrimRight(tokens[i+5], "\r\n"),
		}
		if parents := strings.Fields(tokens[i+1]); len(parents) > 0 {
			for _, p := range parents {
				if !oidPattern.MatchString(p) {
					return nil, fmt.Errorf("%w: %s reported the unexpected parent identity %q", core.ErrInvalid, r.root, clip(p))
				}
			}
			entry.Parents = parents
		}
		commits = append(commits, entry)
	}
	return commits, nil
}

// branches lists the local branches. An unborn branch has no ref yet, so it is
// reported by the status query and not here.
func (r repo) branches(ctx context.Context) ([]Branch, error) {
	// The format uses Git's own %00 escape: a literal NUL byte would terminate
	// the format string inside Git's argument parser. The answer is untrimmed
	// because the first field is the one-character HEAD marker, which is a space
	// for every branch except the current one.
	data, err := r.git.raw(ctx, r.root, maxListBytes, "for-each-ref",
		"--format=%(HEAD)%00%(objectname)%00%(refname:short)%00%(upstream:short)",
		"refs/heads")
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	list := make([]Branch, 0, 16)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\x00")
		if len(fields) != 4 {
			return nil, fmt.Errorf("%w: %s reported an unreadable branch entry %q", core.ErrInvalid, r.root, clip(line))
		}
		oid := strings.TrimSpace(fields[1])
		if !oidPattern.MatchString(oid) {
			return nil, fmt.Errorf("%w: %s reported the unexpected branch identity %q", core.ErrInvalid, r.root, clip(oid))
		}
		name := strings.TrimSpace(fields[2])
		if name == "" {
			return nil, fmt.Errorf("%w: %s reported a branch without a name", core.ErrInvalid, r.root)
		}
		list = append(list, Branch{
			Name:     name,
			OID:      oid,
			Current:  strings.TrimSpace(fields[0]) == "*",
			Upstream: strings.TrimSpace(fields[3]),
		})
	}
	return list, nil
}

// indexEntry is one stage-0 index record.
type indexEntry struct {
	mode string
	oid  string
}

// indexEntries reads the stage-0 index records of the named paths in one call.
// A path that is not in the index is simply absent from the result.
func (r repo) indexEntries(ctx context.Context, paths []string) (map[string]indexEntry, error) {
	if len(paths) == 0 {
		return map[string]indexEntry{}, nil
	}
	args := make([]string, 0, len(paths)+4)
	args = append(args, "ls-files", "-s", "-z", "--")
	args = append(args, paths...)
	data, err := r.git.raw(ctx, r.root, maxListBytes, args...)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]indexEntry, len(paths))
	for _, token := range strings.Split(string(data), "\x00") {
		if token == "" {
			continue
		}
		meta, raw, ok := strings.Cut(token, "\t")
		if !ok {
			return nil, fmt.Errorf("%w: %s reported an unreadable index entry %q", core.ErrInvalid, r.root, clip(token))
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return nil, fmt.Errorf("%w: %s reported an unreadable index entry %q", core.ErrInvalid, r.root, clip(token))
		}
		// A conflicted path has several stages; the caller refuses those long
		// before reading entries, so anything but stage 0 is a hard failure.
		if fields[2] != "0" {
			return nil, fmt.Errorf("%w: %s holds the unmerged index stage %s for %s", core.ErrConflict, r.root, fields[2], clip(raw))
		}
		if !oidPattern.MatchString(fields[1]) {
			return nil, fmt.Errorf("%w: %s holds the unexpected object identity %q", core.ErrInvalid, r.root, clip(fields[1]))
		}
		p, err := reportedPath(raw)
		if err != nil {
			return nil, err
		}
		entries[p] = indexEntry{mode: fields[0], oid: fields[1]}
	}
	return entries, nil
}

// blob reads the content of one object of the repository. The content is
// returned untrimmed; a missing object is an error, never an empty file.
func (r repo) blob(ctx context.Context, oid string, limit int64) ([]byte, error) {
	if !oidPattern.MatchString(oid) {
		return nil, fmt.Errorf("%w: %q is not an object identity", core.ErrInvalid, oid)
	}
	data, err := r.git.raw(ctx, r.root, limit, "cat-file", "blob", oid)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ensureBlob makes the stored content available as a Git blob and returns its
// identity. An object the repository already holds is reused; otherwise the
// content is written, which also proves that the stored bytes really are the
// object the baseline recorded.
func (r repo) ensureBlob(ctx context.Context, oid string, content []byte) (string, error) {
	if oid != "" {
		if !oidPattern.MatchString(oid) {
			return "", fmt.Errorf("%w: %q is not an object identity", core.ErrInvalid, oid)
		}
		if _, err := r.git.text(ctx, r.root, "cat-file", "-e", oid); err == nil {
			return oid, nil
		} else if code, ok := exitCode(err); !ok || code != 128 {
			return "", err
		}
	}
	out, err := r.git.send(ctx, r.root, content, "hash-object", "-w", "-t", "blob", "--stdin")
	if err != nil {
		return "", err
	}
	got := strings.TrimSpace(out)
	if !oidPattern.MatchString(got) {
		return "", fmt.Errorf("%w: %s reported the unexpected object identity %q", core.ErrInvalid, r.root, clip(got))
	}
	if oid != "" && got != oid {
		return "", fmt.Errorf("%w: the stored content hashes to %s instead of the recorded %s", core.ErrConflict, got, oid)
	}
	return got, nil
}

// treePaths lists every path a commit's tree holds. A replay uses it to tell a
// path it may replace from one it would be creating over somebody else's file.
func (r repo) treePaths(ctx context.Context, oid string) (map[string]bool, error) {
	if !oidPattern.MatchString(oid) {
		return nil, fmt.Errorf("%w: %q is not a commit identity", core.ErrInvalid, oid)
	}
	data, err := r.git.raw(ctx, r.root, maxListBytes, "ls-tree", "-r", "-z", "--name-only", oid)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool, 256)
	for _, token := range strings.Split(string(data), "\x00") {
		if token == "" {
			continue
		}
		p, err := reportedPath(token)
		if err != nil {
			return nil, err
		}
		paths[p] = true
	}
	return paths, nil
}

// updateIndex replaces index records in one call. The input is the
// NUL-terminated --index-info format, so a path can never be split by the
// parser or read as an option.
func (r repo) updateIndex(ctx context.Context, input []byte) error {
	if len(input) == 0 {
		return nil
	}
	_, err := r.git.send(ctx, r.root, input, "update-index", "-z", "--index-info")
	return err
}

// reportedPath normalizes a path Git itself reported. It keeps the name exactly
// as Git spelled it, including spaces, unusual characters and newlines, and only
// refuses what Git can never legitimately report: an absolute path, a parent
// traversal or an empty component. A path this lenient stays safe because it is
// only ever compared and reported; anything written to disk passes checkRel.
func reportedPath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: %q is not a usable path", core.ErrDenied, clip(raw))
	}
	p := filepath.ToSlash(raw)
	if strings.HasPrefix(p, "/") || hasDriveLetter(p) || filepath.IsAbs(filepath.FromSlash(p)) {
		return "", fmt.Errorf("%w: %s is not a repository-relative path", core.ErrDenied, clip(raw))
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%w: %s is not a clean repository path", core.ErrDenied, clip(raw))
		}
	}
	return p, nil
}

// relPath checks a caller-supplied or Git-reported path and returns it in the
// repository-relative, slash-separated form this package works with. Callers
// name literal paths, so anything ambiguous is refused rather than repaired.
func (r repo) relPath(raw string) (string, error) {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("%w: %q is not a usable path", core.ErrDenied, clip(raw))
	}
	p := filepath.ToSlash(raw)
	if filepath.IsAbs(filepath.FromSlash(p)) || strings.HasPrefix(p, "/") || hasDriveLetter(p) {
		abs := filepath.Clean(filepath.FromSlash(p))
		// The checkout root is resolved, so resolve the candidate too: a link
		// or a short name on the way must not make an inside path look foreign.
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		rel, err := filepath.Rel(r.root, abs)
		if err != nil {
			return "", fmt.Errorf("%w: %s is outside the checkout %s", core.ErrDenied, clip(raw), r.root)
		}
		p = filepath.ToSlash(rel)
	}
	if err := checkRel(p); err != nil {
		return "", err
	}
	return p, nil
}

// pathspecs validates a caller-supplied path filter. Paths inside Git's own
// administration directory or the workspace pool are refused: they are never
// part of the user's work.
func (r repo) pathspecs(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, nil
	}
	if len(list) > maxPathspecs {
		return nil, fmt.Errorf("%w: %d paths exceed the limit of %d", core.ErrLimit, len(list), maxPathspecs)
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		p, err := r.relPath(raw)
		if err != nil {
			return nil, err
		}
		if managed(p) {
			return nil, fmt.Errorf("%w: %s is a managed path", core.ErrDenied, p)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// hasDriveLetter reports whether a slash-separated path carries a Windows drive
// prefix, which would otherwise look relative.
func hasDriveLetter(p string) bool {
	return len(p) > 1 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
}

// clip shortens a diagnostic value so a hostile or binary path never floods the
// error message.
func clip(value string) string {
	const max = 120
	if len(value) > max {
		return value[:max] + "..."
	}
	return value
}
