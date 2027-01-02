package core

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	FileSearchLimit         = 30
	MaxFileSearchQueryBytes = 2048
	maxFileIndexBytes       = 8 << 20
)

type FileSearchResult struct {
	Items     []string `json:"items"`
	Truncated bool     `json:"truncated,omitempty"`
}

type indexedFile struct {
	name, folded string
}

// LocalFileIndex holds only names from a single pinned root. Its owner keeps
// the root open for the lifetime of the index. Concurrent searches are safe.
type LocalFileIndex struct {
	root      *os.Root
	excluded  []string
	files     []indexedFile
	truncated bool
}

// WalkDir normally buffers every entry of a directory before visiting any of
// them. Bound that buffer across the walk, including entries skipped by glob.
type fileIndexFS struct {
	fs.FS
	ctx       context.Context
	remaining int
	truncated bool
}

func (s *fileIndexFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if s.truncated {
		return nil, nil
	}
	f, err := s.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dir, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, ErrDenied
	}
	var entries []fs.DirEntry
	for {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		// Read one extra at the boundary to distinguish an exact fit.
		batch, err := dir.ReadDir(min(256, s.remaining+1))
		if len(batch) > s.remaining {
			entries = append(entries, batch[:s.remaining]...)
			s.truncated = true
			break
		}
		entries = append(entries, batch...)
		s.remaining -= len(batch)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// IndexLocalFiles uses the glob walk without its output pagination. The entry
// limit on the walk and a separate byte limit bound even deep directory trees.
func IndexLocalFiles(ctx context.Context, root *os.Root, excluded ...string) (*LocalFileIndex, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reserved, err := reserveLocalPaths(root, excluded)
	if err != nil {
		return nil, err
	}
	index := &LocalFileIndex{root: root, excluded: slices.Clone(excluded)}
	remaining := maxFileIndexBytes
	w := searchWalk{reader: localReader{root: root}, reserved: reserved}
	dirs := &fileIndexFS{FS: w.reader, ctx: ctx, remaining: maxSearchEntries}
	err = w.walk(ctx, dirs, "glob", ".", func(p string, d fs.DirEntry) error {
		if !d.Type().IsRegular() || !fs.ValidPath(p) || strings.ContainsAny(p, "\\:") {
			return nil
		}
		folded := strings.ToLower(p)
		remaining -= len(p) + len(folded)
		if remaining < 0 {
			index.truncated = true
			return fs.SkipAll
		}
		index.files = append(index.files, indexedFile{p, folded})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	index.truncated = index.truncated || dirs.truncated || w.incomplete != ""
	return index, nil
}

type fileMatch struct {
	indexedFile
	class, gaps, depth int
}

func compareFileMatch(a, b fileMatch) int {
	return cmp.Or(cmp.Compare(a.class, b.class), cmp.Compare(a.gaps, b.gaps),
		cmp.Compare(a.depth, b.depth), cmp.Compare(len(a.folded), len(b.folded)),
		strings.Compare(a.folded, b.folded), strings.Compare(a.name, b.name))
}

// Test contiguous matches first so an earlier, sparse subsequence cannot
// hide a better match later in the same name. Query characters are literal.
func fileMatchRank(text, query string, letters []rune) (class, gaps int) {
	switch {
	case text == query:
		return 0, 0
	case strings.HasPrefix(text, query):
		return 1, 0
	case strings.Contains(text, query):
		return 2, 0
	}
	next := 0
	for _, r := range text {
		if r == letters[next] {
			next++
			if next == len(letters) {
				return 3, gaps
			}
		} else if next > 0 {
			gaps++
		}
	}
	return -1, 0
}

// Search ranks the whole bounded index, retaining only the best page. A cached
// name conveys no authority, so check it against today's links and exclusions.
func (index *LocalFileIndex) Search(ctx context.Context, query string) (FileSearchResult, error) {
	if len(query) > MaxFileSearchQueryBytes {
		return FileSearchResult{}, ErrLimit
	}
	if !utf8.ValidString(query) {
		return FileSearchResult{}, ErrInvalid
	}
	query = strings.ToLower(strings.ReplaceAll(query, `\`, "/"))
	letters := []rune(query)
	out := FileSearchResult{Items: []string{}, Truncated: index.truncated}
	best := make([]fileMatch, 0, FileSearchLimit+1)
	for _, file := range index.files {
		if err := ctx.Err(); err != nil {
			return FileSearchResult{}, err
		}
		m := fileMatch{indexedFile: file}
		base := path.Base(file.folded)
		if query == "" {
			// Prefer visible, shallow files and the workspace readme.
			if strings.HasPrefix(file.folded, ".") || strings.Contains(file.folded, "/.") {
				m.class = 2
			} else if file.folded != "readme" && file.folded != "readme.md" {
				m.class = 1
			}
		} else {
			m.class, m.gaps = fileMatchRank(base, query, letters)
			if m.class < 0 {
				if base == file.folded {
					continue
				}
				m.class, m.gaps = fileMatchRank(file.folded, query, letters)
				if m.class < 0 {
					continue
				}
				m.class += 4 // A basename hit wins over a directory-only hit.
			}
		}
		m.depth = strings.Count(file.folded, "/")
		if len(best) == FileSearchLimit {
			out.Truncated = true
			if compareFileMatch(m, best[len(best)-1]) >= 0 {
				continue
			}
		}
		pos, _ := slices.BinarySearchFunc(best, m, compareFileMatch)
		best = slices.Insert(best, pos, m)
		best = best[:min(len(best), FileSearchLimit)]
	}
	reserved, err := reserveLocalPaths(index.root, index.excluded)
	if err != nil {
		return FileSearchResult{}, err
	}
	for _, m := range best {
		if err := ctx.Err(); err != nil {
			return FileSearchResult{}, err
		}
		if !reserved.allowed(index.root, m.name) {
			continue
		}
		info, err := index.root.Lstat(m.name)
		if err == nil && info.Mode().IsRegular() {
			out.Items = append(out.Items, m.name)
		}
	}
	return out, ctx.Err()
}
