package approval

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
)

// Host-selected metadata. Model replies can only name a short evidence ID.
type Selector struct {
	Type   string `json:"type"`
	Target string `json:"target"`
}

type Detail struct {
	Selector
	Analysis    *ScriptAnalysis `json:"analysis,omitempty"`
	preview     string
	ID          string `json:"id,omitempty"`
	Text        string `json:"text,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
	Redacted    bool   `json:"redacted,omitempty"`
}

type Sources struct {
	Incomplete bool
	Versions   map[string]string
	Digest     string
	Items      []Detail
}

// ReadFile is a host-checked, bounded read of an ordinary workspace file.
// Version identifies the whole file even if the returned page is truncated.
type ReadFile func(context.Context, string) (Page, error)

type Page struct {
	Content, Version string
	Truncated        bool
}

// Only static entry points identified by the command and its package scripts
// can be read. Never copy an entire manifest, environment or module graph.
func Collect(ctx context.Context, op Operation, read ReadFile) Sources {
	var sources Sources
	if read == nil || len(op.Probes) == 0 {
		return sources
	}
	var versions []string
	seen := make(map[Probe]bool)
	pages := make(map[string]Page)
	probes := slices.Clone(op.Probes)
	for len(probes) > 0 && len(sources.Items) < 4 && ctx.Err() == nil {
		p := probes[0]
		probes = probes[1:]
		if seen[p] || !safePath(p.Path) {
			continue
		}
		seen[p] = true
		detail := Detail{Selector: Selector{Type: p.Kind, Target: p.Path}}
		if p.Script != "" {
			detail.Target = p.Script
		}
		page, ok := pages[p.Path]
		if !ok {
			var err error
			page, err = read(ctx, p.Path)
			if err != nil {
				page = Page{}
			}
			pages[p.Path] = page
		}
		versions = append(versions, p.Path, page.Version)
		if page.Version != "" {
			if sources.Versions == nil {
				sources.Versions = make(map[string]string)
			}
			sources.Versions[p.Path] = page.Version
		}
		switch {
		case page.Version == "":
			detail.Unavailable = true
		case p.Kind == "script_definition":
			var pkg struct {
				Scripts map[string]string `json:"scripts"`
			}
			if page.Truncated || json.Unmarshal([]byte(page.Content), &pkg) != nil || pkg.Scripts[p.Script] == "" {
				detail.Unavailable = true
				break
			}
			scripts := map[string]string{}
			for _, key := range []string{"pre" + p.Script, p.Script, "post" + p.Script} {
				cmd, ok := pkg.Scripts[key]
				if !ok {
					continue
				}
				safe, masked := redact(cmd)
				scripts[key] = safe
				if masked {
					detail.Redacted = true
					continue
				}
				next := shellHints(cmd, filepath.Dir(p.Path), command{})
				for _, probe := range next.Probes {
					if !seen[probe] && !slices.Contains(probes, probe) {
						probes = append(probes, probe)
					}
				}
			}
			detail.Text = string(raw(scripts))
		case p.Kind == "module":
			for line := range strings.SplitSeq(page.Content, "\n") {
				if strings.HasPrefix(line, "module ") || strings.HasPrefix(line, "go ") {
					detail.Text += line + "\n"
				}
			}
			detail.Truncated = page.Truncated
		default:
			detail.Text, detail.Truncated = page.Content, page.Truncated
		}
		if !detail.Unavailable {
			if p.Kind != "script_definition" {
				detail.Text, detail.Redacted = redact(detail.Text)
			}
			if p.Kind == "source" || p.Kind == "test_entry" {
				describeScript(p.Path, &detail)
			} else {
				text, cut := Clip(detail.Text, detailBytes)
				detail.Text, detail.Truncated = text, cut || detail.Truncated
			}
		}
		if detail.Unavailable || detail.Redacted || detail.Truncated {
			sources.Incomplete = true
		}
		sources.Items = append(sources.Items, detail)
	}
	if len(probes) > 0 {
		sources.Incomplete = true
	}
	if len(versions) > 0 {
		sources.Digest = digest(raw([]any{versions, sources.Items, sources.Incomplete}))
	}
	return sources
}
