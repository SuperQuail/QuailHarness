package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const MaxToolBytes = 4 << 20

type fileArgs struct {
	Path, Pattern, Include, Cursor string
	IgnoreCase                     bool `json:"ignore_case"`
	Start, End, Depth, Context     int
	Region                         []int
	Exclude                        []string
	Content, Baseline              string
	Expected                       string `json:"expected_version"`
	Edits                          []struct {
		Old, New   string
		ReplaceAll bool `json:"replace_all"`
	}
	From, To  string
	Overwrite bool
	CellID    string `json:"cell_id"`
	Patch     string
	Baselines map[string]string
}

func localTool(ctx context.Context, root string, call ToolCall) (json.RawMessage, error) {
	return RunLocalTool(ctx, root, nil, call)
}

func RunLocalTool(ctx context.Context, root string, workspace os.FileInfo, call ToolCall) (json.RawMessage, error) {
	return RunLocalToolExcept(ctx, root, workspace, call)
}

// RunLocalToolExcept reserves host-selected relative subtrees. The exclusions
// apply to direct paths, patch targets and traversal, independent of model args.
func RunLocalToolExcept(ctx context.Context, root string, workspace os.FileInfo, call ToolCall, excluded ...string) (json.RawMessage, error) {
	return runLocalTool(ctx, root, workspace, call, false, excluded)
}

func runLocalTool(ctx context.Context, root string, workspace os.FileInfo, call ToolCall, automatic bool, excluded []string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := call.Tool.Name
	def, ok := BuiltinTool(name)
	if !ok || ManagedTool(name) || name == "exec_command" {
		return nil, ErrUnsupported
	}
	if call.Tool.Version != "" && call.Tool != def.Ref {
		return nil, ErrConflict
	}
	if root == "" {
		return nil, ErrDenied
	}
	if err := ValidateToolArgs(def, call.Args); err != nil {
		return nil, err
	}
	call, err := NormalizeLocalFileCall(root, call)
	if err != nil {
		return nil, err
	}
	var input fileArgs
	if err := json.Unmarshal(call.Args, &input); err != nil {
		return nil, ErrInvalid
	}
	for _, v := range []string{input.Path, input.From, input.To} {
		if v != "" && !localPath(v) {
			return nil, ErrDenied
		}
	}
	if input.Path == "" {
		input.Path = "."
	}
	if automatic && !automaticReadTarget(call.Tool, input.Path) {
		return nil, ErrDenied
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, ErrDenied
	}
	defer r.Close()
	if workspace != nil {
		current, err := r.Stat(".")
		if err != nil || !os.SameFile(workspace, current) {
			return nil, ErrDenied
		}
	}
	reserved, err := reserveLocalPaths(r, excluded)
	if err != nil {
		return nil, err
	}
	if len(reserved) > 0 {
		for _, p := range []string{input.Path, input.From, input.To} {
			if p != "" && !reserved.allowed(r, p) {
				return nil, ErrDenied
			}
		}
		// applyLocalPatch requires a baseline for every path before writing.
		for p := range input.Baselines {
			if !reserved.allowed(r, p) {
				return nil, ErrDenied
			}
		}
	}
	reader := localReader{root: r, automatic: automatic}
	var value any
	switch name {
	case "list_dir", "grep", "glob":
		value, err = searchFiles(ctx, reader, name, input, reserved)
	case "read_file", "read_image":
		var data []byte
		data, _, err = reader.read(input.Path)
		if err == nil {
			if name == "read_image" {
				value, err = localImage(input, data)
			} else {
				value, err = localText(input, data)
			}
		}
	default:
		unlock, lockErr := lockLocalTargets(ctx, root, input)
		if lockErr != nil {
			return nil, lockErr
		}
		defer unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		value, err = changeLocal(ctx, r, name, call.Baseline, input)
	}
	if err != nil {
		return nil, localToolError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if len(data) > MaxToolBytes {
		return nil, ErrLimit
	}
	return data, err
}

func localToolError(err error) error {
	// A failed rollback can carry both an uncertain outcome and a filesystem error.
	var detail *FileToolError
	switch {
	case errors.Is(err, ErrOutcomeUnknown), errors.As(err, &detail):
		return err
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case errors.Is(err, fs.ErrExist):
		return ErrConflict
	case errors.Is(err, fs.ErrPermission):
		return ErrDenied
	}
	return err
}

func localPath(p string) bool {
	if !filepath.IsLocal(p) || strings.ContainsAny(p, ":\x00") {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

func revision(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func readLocal(r *os.Root, p string) ([]byte, fs.FileMode, error) {
	return localReader{root: r}.read(p)
}

type localReader struct {
	root      *os.Root
	automatic bool
}

func (reader localReader) open(p string, allowDir bool) (*os.File, os.FileInfo, error) {
	if !localPath(p) {
		return nil, nil, ErrDenied
	}
	r := reader.root
	if reader.automatic {
		var err error
		r, p, err = automaticReadParent(r, p)
		if err != nil {
			return nil, nil, err
		}
		if r != reader.root {
			defer r.Close()
		}
	}
	info, err := r.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, ErrDenied
	}
	if !info.Mode().IsRegular() && !(allowDir && info.IsDir()) || reader.automatic && !ordinaryEntry(info) {
		return nil, nil, ErrDenied
	}
	if !allowDir && info.Size() > MaxToolBytes {
		return nil, nil, ErrLimit
	}
	f, err := r.Open(p)
	if err != nil {
		return nil, nil, ErrDenied
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || actual.Mode().Type() != info.Mode().Type() ||
		reader.automatic && !ordinaryHandle(f, actual) {
		f.Close()
		return nil, nil, ErrDenied
	}
	return f, actual, nil
}

func (reader localReader) read(p string) ([]byte, fs.FileMode, error) {
	f, actual, err := reader.open(p, false)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxToolBytes+1))
	if len(b) > MaxToolBytes {
		return nil, 0, ErrLimit
	}
	return b, actual.Mode().Perm(), err
}

// RenderFileRead applies the normal file tool format and limits to a file
// already opened and authorized by the host. It performs no path lookup.
func RenderFileRead(call ToolCall, data []byte) (json.RawMessage, error) {
	def, ok := BuiltinTool(call.Tool.Name)
	if !ok || def.Ref != call.Tool || call.Tool.Name != "read_file" && call.Tool.Name != "read_image" {
		return nil, ErrInvalid
	}
	if err := ValidateToolArgs(def, call.Args); err != nil {
		return nil, err
	}
	if len(data) > MaxToolBytes {
		return nil, ErrLimit
	}
	var in fileArgs
	if json.Unmarshal(call.Args, &in) != nil {
		return nil, ErrInvalid
	}
	var value any
	var err error
	if call.Tool.Name == "read_file" {
		value, err = localText(in, data)
	} else {
		value, err = localImage(in, data)
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(value)
	if len(raw) > MaxToolBytes {
		return nil, ErrLimit
	}
	return raw, err
}

// TextRange is for artifacts, which have independent range and size limits.
func TextRange(data []byte, start, end int) (any, error) {
	start, end, total, err := textLines(data, start, end)
	if err != nil {
		return nil, err
	}
	begin := 0
	for i := 1; i < start; i++ {
		begin = lineEnd(data, begin) + 1
	}
	pos := begin
	for i := start; i <= end; i++ {
		pos = min(len(data), lineEnd(data, pos)+1)
	}
	return map[string]any{"path": "", "start": start, "end": end, "total": total, "version": revision(data), "content": string(data[begin:pos])}, nil
}

func textLines(b []byte, start, end int) (int, int, int, error) {
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return 0, 0, 0, ErrInvalid
	}
	total := bytes.Count(b, []byte("\n"))
	if len(b) == 0 || b[len(b)-1] != '\n' {
		total++
	}
	start = max(1, start)
	if end == 0 || end > total {
		end = total
	}
	if start > end {
		return 0, 0, 0, ErrInvalid
	}
	return start, end, total, nil
}

func localImage(in fileArgs, b []byte) (any, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, ErrInvalid
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > 8<<20 {
		return nil, ErrLimit
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, ErrInvalid
	}
	rect := img.Bounds()
	if v := in.Region; len(v) == 4 {
		if v[2] < 1 || v[3] < 1 || v[0] > cfg.Width-v[2] || v[1] > cfg.Height-v[3] {
			return nil, ErrInvalid
		}
		rect = image.Rect(v[0], v[1], v[0]+v[2], v[1]+v[3])
	}
	crop := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	draw.Draw(crop, crop.Bounds(), img, rect.Min, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, crop); err != nil {
		return nil, err
	}
	return map[string]any{"width": rect.Dx(), "height": rect.Dy(), "mime": "image/png", "data": buf.Bytes(), "version": revision(b)}, nil
}

// Match path segments with ** as a zero-or-more directory wildcard.
func matchLocal(pattern, name string) (bool, error) {
	parts := strings.Split(name, "/")
	prev := make([]bool, len(parts)+1)
	prev[0] = true
	for _, segment := range strings.Split(pattern, "/") {
		next := make([]bool, len(prev))
		if segment == "**" {
			next[0] = prev[0]
		}
		for i, part := range parts {
			if segment == "**" {
				next[i+1] = next[i] || prev[i+1]
				continue
			}
			ok, err := path.Match(segment, part)
			if err != nil {
				return false, ErrInvalid
			}
			next[i+1] = prev[i] && ok
		}
		prev = next
	}
	return prev[len(parts)], nil
}

// The walk uses the actual names returned by ReadDir. Direct lookups can
// additionally resolve through aliases, so verify each component by identity.
type reservedPaths map[string]os.FileInfo

func reserveLocalPaths(r *os.Root, paths []string) (reservedPaths, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	reserved := make(reservedPaths, len(paths))
	for _, p := range paths {
		if !localPath(p) || filepath.Clean(p) == "." {
			return nil, ErrInvalid
		}
		fi, err := r.Lstat(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, ErrDenied
		}
		reserved[filepath.ToSlash(filepath.Clean(p))] = fi
	}
	return reserved, nil
}

func (paths reservedPaths) contains(p string, info os.FileInfo) bool {
	for name, fi := range paths {
		if strings.EqualFold(name, p) || info != nil && fi != nil && os.SameFile(info, fi) {
			return true
		}
	}
	return false
}

func (paths reservedPaths) allowed(r *os.Root, p string) bool {
	if !localPath(p) {
		return false
	}
	prefix := ""
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(p)), "/") {
		prefix = path.Join(prefix, part)
		fi, err := r.Lstat(prefix)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if paths.contains(prefix, fi) || fi != nil && fi.Mode()&fs.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

const (
	maxSearchBytes   = 12000
	maxSearchEntries = 25000
	maxGrepRunes     = 400
)

// Filter traversal, not access: the walk root itself is never skipped.
// Generic names like build can also name source packages (e.g. cmd/build).
func skipSearchDir(r *os.Root, p string) bool {
	switch path.Base(p) {
	case ".git", ".hg", ".svn", ".alma-snapshots", "node_modules", ".venv", "__pycache__",
		".cache", ".pytest_cache", ".mypy_cache", ".gradle", ".next", ".nuxt", ".turbo", ".svelte-kit":
		return true
	case "build", "dist", "target", "vendor", "venv":
		parent := path.Dir(p)
		if parent == "." {
			return true
		}
		for _, manifest := range []string{"package.json", "go.mod", "Cargo.toml", "pom.xml", "build.gradle", "build.gradle.kts", "pyproject.toml"} {
			if info, err := r.Lstat(path.Join(parent, manifest)); err == nil && info.Mode().IsRegular() {
				return true
			}
		}
	}
	return false
}

// Clip a single contiguous window, not each context line. Anchor it on the
// first match and count at most a window of runes even on minified input.
func grepHit(p string, data []byte, line, begin, end, context int, match []int) map[string]any {
	lo, hi := begin, end
	for range context {
		if lo > 0 {
			lo = bytes.LastIndexByte(data[:lo-1], '\n') + 1
		}
		if hi < len(data) {
			hi = lineEnd(data, hi+1)
		}
	}
	at := begin + match[0]
	// Keep the full match whenever it fits, then share the remaining space.
	left, right := at, at
	remaining := maxGrepRunes
	for remaining > 0 && (left > lo || right < hi) {
		if right < hi {
			_, n := utf8.DecodeRune(data[right:])
			right += n
			remaining--
		}
		if remaining > 0 && left > lo && right >= begin+match[1] {
			_, n := utf8.DecodeLastRune(data[:left])
			left -= n
			remaining--
		}
	}
	start := line - bytes.Count(data[left:at], []byte("\n"))
	hit := map[string]any{"path": p, "line": line, "start": start, "content": string(data[left:right])}
	if left > lo || right < hi {
		hit["truncated"] = true
		hit["match_byte"] = at
	}
	return hit
}

func lineEnd(data []byte, begin int) int {
	if i := bytes.IndexByte(data[begin:], '\n'); i >= 0 {
		return begin + i
	}
	return len(data)
}

// A bare include/exclude pattern matches filenames at every depth. A pattern
// with a slash matches the path relative to the search directory.
func searchMatch(pattern, rel string) bool {
	if !strings.Contains(pattern, "/") {
		rel = path.Base(rel)
	}
	ok, _ := matchLocal(pattern, rel) // Validated before walking, even for an empty tree.
	return ok
}

// searchWalk applies the same directory, link, exclusion and scan boundaries to
// paged file tools and to a host collecting names for an in-memory search.
type searchWalk struct {
	reader     localReader
	reserved   reservedPaths
	incomplete string
}

func (w *searchWalk) walk(ctx context.Context, walkFS fs.FS, name, base string, visit func(string, fs.DirEntry) error) error {
	reader, reserved := w.reader, w.reserved
	r := reader.root
	// WalkDir uses Stat on its root. Reject a direct link before it can be
	// followed. The restricted reader performs this check for every Open.
	var info os.FileInfo
	if reader.automatic {
		walkFS = reader
	} else {
		var err error
		info, err = r.Lstat(base)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
			return ErrDenied
		}
	}
	visited := 0
	return fs.WalkDir(walkFS, base, func(p string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if p != base {
				w.incomplete = "Some entries could not be read."
				return nil
			}
			if errors.Is(walkErr, fs.ErrNotExist) || errors.Is(walkErr, ErrNotFound) {
				return ErrNotFound
			}
			return ErrDenied
		}
		if p == base {
			if info != nil && d.IsDir() != info.IsDir() {
				return ErrDenied
			}
			if d.IsDir() {
				return nil
			}
			if name != "grep" {
				return &FileToolError{Cause: ErrInvalid, Code: "not_directory", Next: "Set path to a directory."}
			}
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if reader.automatic && !automaticReadPath(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if len(reserved) > 0 || reader.automatic && d.IsDir() {
			// Check identity too, including hard links to reserved files.
			fi, err := d.Info()
			if err != nil || reserved.contains(p, fi) || reader.automatic && !ordinaryEntry(fi) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if name != "list_dir" && d.IsDir() && skipSearchDir(r, p) {
			return fs.SkipDir
		}
		visited++
		if visited > maxSearchEntries {
			w.incomplete = "Reached the 25000 entry scan limit. Narrow the path."
			return fs.SkipAll
		}
		return visit(p, d)
	})
}

func searchFiles(ctx context.Context, reader localReader, name string, in fileArgs, reserved reservedPaths) (any, error) {
	base := filepath.ToSlash(filepath.Clean(in.Path))
	if in.Depth == 0 {
		in.Depth = 1
	}
	if len(in.Pattern) > 2048 || len(in.Exclude) > 128 {
		return nil, ErrLimit
	}
	filter := in.Include
	if name == "glob" {
		filter = in.Pattern
	}
	for _, pattern := range append([]string{filter}, in.Exclude...) {
		if len(pattern) > 2048 {
			return nil, ErrLimit
		}
		if _, err := matchLocal(pattern, ""); err != nil {
			return nil, &FileToolError{Cause: ErrInvalid, Code: "invalid_pattern", Next: "Use a valid glob pattern."}
		}
	}
	var re *regexp.Regexp
	if name == "grep" {
		if in.IgnoreCase {
			in.Pattern = "(?i)" + in.Pattern
		}
		var err error
		re, err = regexp.Compile(in.Pattern)
		if err != nil {
			return nil, &FileToolError{Cause: ErrInvalid, Code: "invalid_pattern", Next: "Use a valid Go regular expression."}
		}
	}
	skip := 0
	if in.Cursor != "" {
		var err error
		skip, err = strconv.Atoi(in.Cursor)
		if err != nil || skip < 0 {
			return nil, &FileToolError{Cause: ErrInvalid, Code: "invalid_cursor", Next: "Copy next from the previous page."}
		}
	}
	w := searchWalk{reader: reader, reserved: reserved}
	items := []any{}
	next := ""
	// Reserve space for the envelope, cursor and any scan-limit message.
	used, hits, read := 192, 0, 0
	add := func(item any) error {
		hits++
		if hits <= skip {
			return nil
		}
		b, err := json.Marshal(item)
		if err != nil {
			return err
		}
		used += len(b) + 1 // Include commas and JSON escaping.
		if len(items) >= 100 || used > maxSearchBytes {
			if len(items) == 0 {
				w.incomplete = "One result exceeds the page limit. Narrow the path or pattern."
			} else {
				next = strconv.Itoa(hits - 1)
			}
			return fs.SkipAll
		}
		items = append(items, item)
		return nil
	}
	err := w.walk(ctx, reader.root.FS(), name, base, func(p string, d fs.DirEntry) error {
		// For a single file, p itself is the workspace-relative name.
		rel := strings.TrimPrefix(p, base+"/")
		for _, exclude := range in.Exclude {
			if searchMatch(exclude, rel) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if name == "list_dir" {
			if !d.IsDir() && !reader.listable(p) {
				return nil
			}
			if err := add(map[string]any{"path": p, "directory": d.IsDir()}); err != nil {
				return err
			}
			if d.IsDir() && 1+strings.Count(rel, "/") >= in.Depth {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if name == "glob" {
			matched, err := matchLocal(in.Pattern, rel)
			if err != nil {
				return err
			}
			if matched && reader.listable(p) {
				return add(p)
			}
			return nil
		}
		if in.Include != "" && !searchMatch(in.Include, rel) {
			return nil
		}
		b, _, err := reader.read(p)
		if err != nil {
			if errors.Is(err, ErrLimit) {
				w.incomplete = "Skipped files over 4 MiB."
			} else if p == base {
				return err
			} else {
				w.incomplete = "Some files could not be read."
			}
			return nil
		}
		read += len(b)
		if read > 32<<20 {
			w.incomplete = "Reached the 32 MiB scan limit. Narrow the path."
			return fs.SkipAll
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			if p == base {
				w.incomplete = "The file is not UTF-8 text."
			}
			return nil
		}
		// Do not allocate an index for every line or join unbounded context.
		for line, begin := 1, 0; begin < len(b); line++ {
			if line%256 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			end := lineEnd(b, begin)
			text := b[begin:end]
			if end < len(b) {
				text = bytes.TrimSuffix(text, []byte("\r"))
			}
			if m := re.FindIndex(text); m != nil {
				if hits < skip {
					hits++
				} else if err := add(grepHit(p, b, line, begin, end, in.Context, m)); err != nil {
					return err
				}
			}
			begin = end + 1
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page := map[string]any{"items": items, "next": next, "truncated": next != "" || w.incomplete != ""}
	if w.incomplete != "" {
		page["incomplete"] = w.incomplete
	}
	return page, nil
}

func changeLocal(ctx context.Context, r *os.Root, name, baseline string, in fileArgs) (any, error) {
	switch name {
	case "move_path":
		info, err := r.Lstat(in.From)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, ErrDenied
		}
		if baseline != "" {
			// Check the approved source while both move paths are locked.
			b, _, err := readLocal(r, in.From)
			if err != nil {
				return nil, err
			}
			if revision(b) != baseline {
				return nil, fileChangedError(in.From)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if !in.Overwrite {
			if err := r.Link(in.From, in.To); err != nil {
				return nil, err
			}
			if err := finishLocalMove(r, info, in.From, in.To); err != nil {
				return nil, err
			}
		} else if err := r.Rename(in.From, in.To); err != nil {
			return nil, err
		}
		return map[string]any{"from": in.From, "to": in.To}, nil
	case "apply_patch":
		if in.Patch == "" {
			return nil, ErrUnsupported
		}
		return applyLocalPatch(ctx, r, in)
	}
	for _, v := range []string{in.Baseline, in.Expected} {
		if v == "" {
			continue
		}
		if baseline != "" && v != baseline {
			return nil, fileChangedError(in.Path)
		}
		baseline = v
	}
	if baseline == "" {
		return nil, ErrVersionRequired
	}
	b, mode, err := readLocal(r, in.Path)
	if err != nil {
		if name != "write_file" || baseline != "absent" || !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		mode = 0600
	} else if revision(b) != baseline {
		return nil, fileChangedError(in.Path)
	}
	data := []byte(in.Content)
	switch name {
	case "delete_path":
		if err := r.Remove(in.Path); err != nil {
			return nil, err
		}
		return map[string]any{"path": in.Path, "deleted": true, "recoverable": false, "previous_version": baseline}, nil
	case "write_file":
	case "edit_file":
		data, err = editLocalText(ctx, b, in)
		if err != nil {
			return nil, err
		}
	case "edit_notebook":
		var doc map[string]json.RawMessage
		var cells []map[string]json.RawMessage
		if json.Unmarshal(b, &doc) != nil || json.Unmarshal(doc["cells"], &cells) != nil {
			return nil, ErrInvalid
		}
		found := false
		for _, cell := range cells {
			var id string
			if json.Unmarshal(cell["id"], &id) == nil && id == in.CellID {
				if found {
					return nil, ErrConflict
				}
				found = true
				cell["source"], err = json.Marshal(in.Content)
				if err != nil {
					return nil, err
				}
			}
		}
		if !found {
			return nil, ErrNotFound
		}
		doc["cells"], err = json.Marshal(cells)
		if err != nil {
			return nil, err
		}
		data, err = json.MarshalIndent(doc, "", " ")
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrUnsupported
	}
	if err := replaceLocal(ctx, r, in.Path, mode, data, baseline); err != nil {
		return nil, err
	}
	return map[string]any{"path": in.Path, "previous_version": baseline, "version": revision(data), "bytes": len(data), "edits": len(in.Edits)}, nil
}

// The destination already exists after Link. Check both names before removing
// the source. Never undo by unlinking the destination: os.Root has no atomic
// identity-conditional remove, and another process may have replaced it.
func finishLocalMove(r interface {
	Lstat(string) (os.FileInfo, error)
	Remove(string) error
}, source os.FileInfo, from, to string) error {
	for _, name := range []string{to, from} {
		current, err := r.Lstat(name)
		if err != nil || !os.SameFile(source, current) {
			return errors.Join(ErrOutcomeUnknown, err)
		}
	}
	if err := r.Remove(from); err != nil {
		return errors.Join(ErrOutcomeUnknown, err)
	}
	return nil
}

// Stage in the destination directory. Link implements create-if-absent and
// rename replaces a hard link without modifying any of its other names.
func replaceLocal(ctx context.Context, r *os.Root, p string, mode fs.FileMode, data []byte, baseline string) error {
	if len(data) > MaxToolBytes {
		return ErrLimit
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	temp := filepath.Join(filepath.Dir(p), ".quail-"+rand.Text())
	f, err := r.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	defer r.Remove(temp)
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if baseline == "absent" {
		err := r.Link(temp, p)
		if errors.Is(err, fs.ErrExist) {
			return fileChangedError(p)
		}
		return err
	}
	b, _, err := readLocal(r, p)
	if err != nil {
		return err
	}
	if revision(b) != baseline {
		return fileChangedError(p)
	}
	return r.Rename(temp, p)
}
