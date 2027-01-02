package checkpoint

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"
)

// A skipped path is unknown, not absent. Protect descendants too when an
// ignored directory was represented by a single marker on either side.
type omittedPaths map[string]bool

func pathKey(p string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

func omissions(trees ...tree) omittedPaths {
	var paths omittedPaths
	for _, t := range trees {
		for p, e := range t {
			if e.omitted() {
				if paths == nil {
					paths = make(omittedPaths)
				}
				paths[pathKey(p)] = true
			}
		}
	}
	return paths
}

func (m omittedPaths) contains(p string) bool {
	if len(m) == 0 {
		return false
	}
	for k := pathKey(p); k != "."; k = path.Dir(k) {
		if m[k] {
			return true
		}
	}
	return false
}

func diff(a, b tree) []Change {
	var out []Change
	skip := omissions(a, b)
	for p, x := range a {
		y := b[p]
		if x == y || skip.contains(p) {
			continue
		}
		kind := "modify"
		if y.Hash == "" {
			kind = "delete"
		}
		out = append(out, Change{p, x.Hash, y.Hash, kind, x.Mode, y.Mode})
	}
	for p, y := range b {
		if _, ok := a[p]; !ok && !skip.contains(p) {
			out = append(out, Change{p, "", y.Hash, "add", 0, y.Mode})
		}
	}
	slices.SortFunc(out, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// Project selects verified changes without materializing either snapshot.
// This also keeps the pre-action coverage markers and any untouched files.
func (s *Store) Project(ctx context.Context, before, after string, changes []Change) (Snapshot, error) {
	base, err := s.load(before)
	if err != nil {
		return Snapshot{}, err
	}
	want, err := s.load(after)
	if err != nil {
		return Snapshot{}, err
	}
	out := maps.Clone(base)
	for _, c := range changes {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		if e, ok := want[c.Path]; ok {
			out[c.Path] = e
		} else {
			delete(out, c.Path)
		}
	}
	if !slices.Equal(diff(base, out), changes) {
		return Snapshot{}, fmt.Errorf("checkpoint projection mismatch")
	}
	return s.save(out)
}
func (s *Store) changes(ctx context.Context, a, b string) ([]Change, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	x, err := s.load(a)
	if err != nil {
		return nil, err
	}
	y, err := s.load(b)
	if err != nil {
		return nil, err
	}
	return diff(x, y), ctx.Err()
}
func (s *Store) plan(ctx context.Context, before, after, current string) (Plan, tree, error) {
	var p Plan
	if err := ctx.Err(); err != nil {
		return p, nil, err
	}
	base, err := s.load(before)
	if err != nil {
		return p, nil, err
	}
	want, err := s.load(after)
	if err != nil {
		return p, nil, err
	}
	live, err := s.load(current)
	if err != nil {
		return p, nil, err
	}
	p = Plan{Before: before, After: after, Current: current, Changes: diff(base, want)}
	out := maps.Clone(live)
	skip := omissions(live)
	for _, c := range p.Changes {
		if err := ctx.Err(); err != nil {
			return Plan{}, nil, err
		}
		k := c.Path
		if skip.contains(k) {
			return Plan{}, nil, fmt.Errorf("checkpoint does not cover %s", k)
		}
		a, b, x := base[k], want[k], live[k]
		switch {
		case x == b:
			continue
		case x == a:
			if b.Hash == "" {
				delete(out, k)
			} else {
				out[k] = b
			}
			continue
		case a.Hash == "" && b.Hash == directory && x.Hash == directory:
			continue
		case a.Hash == "" || b.Hash == "" || x.Hash == "":
			p.Conflicts = append(p.Conflicts, Conflict{k, "concurrent addition or deletion"})
			continue
		}
		if b.Mode == a.Mode {
			b.Mode = x.Mode
		} else if x.Mode != a.Mode && x.Mode != b.Mode {
			p.Conflicts = append(p.Conflicts, Conflict{k, "incompatible permissions"})
			continue
		}
		switch {
		case b.Hash == a.Hash:
			b.Hash = x.Hash
		case x.Hash == a.Hash || x.Hash == b.Hash:
		case a.Hash == directory || b.Hash == directory || x.Hash == directory:
			p.Conflicts = append(p.Conflicts, Conflict{k, "incompatible file types"})
			continue
		default:
			h, err := s.merge(a.Hash, b.Hash, x.Hash)
			if err != nil {
				return Plan{}, nil, err
			}
			if h == "" {
				p.Conflicts = append(p.Conflicts, Conflict{k, "overlapping or binary edits"})
				continue
			}
			b.Hash = h
		}
		out[k] = b
	}
	// Preserve independently added descendants during a directory deletion.
	for k := range out {
		for parent := path.Dir(k); parent != "." && out[parent].Hash == "" && live[parent].Hash == directory; parent = path.Dir(parent) {
			out[parent] = live[parent]
		}
	}
	return p, out, nil
}

type edit struct {
	start, end int
	text       string
}

// Compute line edits with bounded LCS memory, retaining terminators verbatim.
func edits(a, b []string) ([]edit, bool) {
	offset := 0
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		offset++
		a = a[1:]
		b = b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a = a[:len(a)-1]
		b = b[:len(b)-1]
	}
	n, m := len(a), len(b)
	w := m + 1
	if n+1 > 4_000_000/w {
		return nil, false
	}
	dp := make([]int32, (n+1)*w)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			k := i*w + j
			if a[i] == b[j] {
				dp[k] = 1 + dp[k+w+1]
			} else {
				dp[k] = max(dp[k+1], dp[k+w])
			}
		}
	}
	var out []edit
	for i, j := 0, 0; i < n || j < m; {
		if i < n && j < m && a[i] == b[j] {
			i++
			j++
			continue
		}
		start, first := i, j
		for (i < n || j < m) && !(i < n && j < m && a[i] == b[j]) {
			if j == m || i < n && dp[(i+1)*w+j] >= dp[i*w+j+1] {
				i++
			} else {
				j++
			}
		}
		out = append(out, edit{offset + start, offset + i, strings.Join(b[first:j], "")})
	}
	return out, true
}
func (s *Store) merge(a, b, c string) (string, error) {
	var lines [3][]string
	for i, id := range []string{a, b, c} {
		data, err := s.get("blob-", id)
		if err != nil {
			return "", err
		}
		if len(data) > 2<<20 || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.Count(data, []byte("\n")) > 100000 {
			return "", nil
		}
		lines[i] = strings.SplitAfter(string(data), "\n")
		if lines[i][len(lines[i])-1] == "" {
			lines[i] = lines[i][:len(lines[i])-1]
		}
	}
	left, ok := edits(lines[0], lines[1])
	if !ok {
		return "", nil
	}
	right, ok := edits(lines[0], lines[2])
	if !ok {
		return "", nil
	}
	all := append(left, right...)
	slices.SortFunc(all, func(x, y edit) int {
		if x.start == y.start {
			return x.end - y.end
		}
		return x.start - y.start
	})
	var out strings.Builder
	pos := 0
	for i, e := range all {
		if i > 0 && e == all[i-1] {
			continue
		}
		if e.start < pos || i > 0 && e.start == all[i-1].start && e.end == e.start {
			return "", nil
		}
		out.WriteString(strings.Join(lines[0][pos:e.start], ""))
		out.WriteString(e.text)
		pos = e.end
	}
	out.WriteString(strings.Join(lines[0][pos:], ""))
	return s.put("blob-", []byte(out.String()))
}

func (s *Store) resolve(p Plan, out tree, resolutions map[string][]byte) error {
	if len(resolutions) != len(p.Conflicts) {
		return fmt.Errorf("expected %d conflict resolutions", len(p.Conflicts))
	}
	for _, c := range p.Conflicts {
		data, ok := resolutions[c.Path]
		if !ok {
			return fmt.Errorf("missing resolution for %s", c.Path)
		}
		if data == nil {
			delete(out, c.Path)
			continue
		}
		e, exists := out[c.Path]
		if !exists || e.Hash == directory {
			e.Mode = 0600
			if runtime.GOOS == "windows" {
				e.Mode = 0666
			}
		}
		h, err := s.put("blob-", data)
		if err != nil {
			return err
		}
		e.Hash = h
		out[c.Path] = e
	}
	return out.validate()
}
