// Package prompt builds instruction blocks independently of models and storage.
// A configured Builder is safe for concurrent builds when its callbacks are.
package prompt

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

var (
	ErrInvalid    = errors.New("invalid prompt definition")
	ErrDuplicate  = errors.New("duplicate prompt name")
	ErrNotFound   = errors.New("prompt not found")
	ErrMissingVar = errors.New("missing template variable")
)

type Input struct {
	Vars      map[string]string
	ToolNames []string
}

type Layer string

const (
	L1 Layer = "L1"
	L2 Layer = "L2"
	L3 Layer = "L3"
	L4 Layer = "L4"
)

type View interface {
	Var(key string) string
	HasTool(name string) bool
}
type Condition func(View) bool
type Provider func(context.Context, View) (string, error)

type snapshot struct {
	vars  map[string]string
	tools map[string]bool
}

func (v snapshot) Var(key string) string    { return v.vars[key] }
func (v snapshot) HasTool(name string) bool { return v.tools[name] }
func HasTool(name string) Condition         { return func(v View) bool { return v.HasTool(name) } }

type Section struct {
	ID, Content, Source, Version string
	Layer                        Layer
	Order, Priority              int
	Required                     bool
	When                         Condition
	Provider                     Provider
}

type Result struct {
	Instructions []Block
	report       Report
}

type Block struct {
	ID, Source, Version, Content string
	Layer                        Layer
	Priority                     int
	Required                     bool
}

type Report struct {
	Sections []SectionInfo
	Hash     string
}

type SectionInfo struct {
	ID, Source, Version, Status, Reason string
	Layer                               Layer
	Priority                            int
	Required                            bool
}

type BuildError struct {
	SectionID string
	Err       error
}

// Error deliberately leaves raw provider errors to Unwrap, since they may
// contain credentials or other values that must not go into diagnostics.
func (e *BuildError) Error() string {
	message := "provider failed"
	var variable *missingVar
	if errors.As(e.Err, &variable) {
		message = variable.Error()
	} else {
		for _, reason := range []error{ErrInvalid, ErrDuplicate, context.Canceled, context.DeadlineExceeded} {
			if errors.Is(e.Err, reason) {
				message = reason.Error()
				break
			}
		}
	}
	if e.SectionID == "" {
		return message
	}
	return fmt.Sprintf("prompt section %q: %s", e.SectionID, message)
}

func (e *BuildError) Unwrap() error { return e.Err }

type definition struct {
	Section
	template bool
}

type Builder struct {
	defs []definition
}

func New() *Builder { return &Builder{} }

func (b *Builder) System(text string) *Builder { return b.Add("system", text) }
func (b *Builder) Role(text string) *Builder   { return b.Add("role", text) }
func (b *Builder) Rules(items ...string) *Builder {
	return b.Add("rules", List(items...))
}
func (b *Builder) Add(id, text string) *Builder {
	return b.Section(Section{ID: id, Content: text, Required: true})
}
func (b *Builder) Template(id, source string) *Builder {
	return b.append(Section{ID: id, Content: source, Required: true}, true)
}
func (b *Builder) Section(s Section) *Builder { return b.append(s, false) }

func (b *Builder) append(s Section, template bool) *Builder {
	if s.Layer == "" {
		s.Layer = L1
	}
	if s.Source == "" {
		s.Source = "caller"
	}
	b.defs = append(b.defs, definition{s, template})
	return b
}

func (b *Builder) Clone() *Builder {
	return &Builder{defs: slices.Clone(b.defs)}
}

func (b *Builder) Build(ctx context.Context) (Result, error) {
	return b.BuildWith(ctx, Input{})
}

func (b *Builder) validate() error {
	seen := make(map[string]bool, len(b.defs))
	for _, d := range b.defs {
		if strings.TrimSpace(d.ID) == "" ||
			(d.Layer != L1 && d.Layer != L2 && d.Layer != L3 && d.Layer != L4) ||
			(d.Provider != nil && d.Content != "") ||
			(d.Provider == nil && strings.TrimSpace(d.Content) == "") {
			return &BuildError{d.ID, ErrInvalid}
		}
		if seen[d.ID] {
			return &BuildError{d.ID, ErrDuplicate}
		}
		seen[d.ID] = true
	}
	return nil
}

func (d definition) evaluate(ctx context.Context, in snapshot) (string, error) {
	if d.Provider != nil {
		return d.Provider(ctx, in)
	}
	if d.template {
		return Render(d.Content, in.vars)
	}
	return d.Content, nil
}

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (b *Builder) BuildWith(ctx context.Context, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, &BuildError{Err: err}
	}
	if err := b.validate(); err != nil {
		return Result{}, err
	}
	view := snapshot{maps.Clone(in.Vars), make(map[string]bool, len(in.ToolNames))}
	for _, name := range in.ToolNames {
		view.tools[name] = true
	}

	var result Result
	order := make(map[string]int, len(b.defs))
	for _, d := range b.defs {
		info := SectionInfo{ID: d.ID, Source: d.Source, Layer: d.Layer, Version: d.Version, Priority: d.Priority, Required: d.Required}
		enabled := d.When == nil || d.When(view)
		if err := ctx.Err(); err != nil {
			return Result{}, &BuildError{d.ID, err}
		}
		if !enabled {
			info.Status, info.Reason = "skipped", "condition_false"
		} else {
			text, err := d.evaluate(ctx, view)
			if err != nil {
				return Result{}, &BuildError{d.ID, err}
			}
			if err := ctx.Err(); err != nil {
				return Result{}, &BuildError{d.ID, err}
			}
			if strings.TrimSpace(text) == "" {
				if d.Required {
					return Result{}, &BuildError{d.ID, ErrInvalid}
				}
				info.Status, info.Reason = "skipped", "empty"
			} else {
				info.Status = "included"
				if info.Version == "" {
					info.Version = digest([]byte(text))
				}
				order[d.ID] = d.Order
				result.Instructions = append(result.Instructions, Block{
					ID: d.ID, Content: text, Source: d.Source, Version: info.Version,
					Layer: d.Layer, Priority: d.Priority, Required: d.Required,
				})
			}
		}
		result.report.Sections = append(result.report.Sections, info)
	}
	slices.SortStableFunc(result.Instructions, func(a, b Block) int {
		if a.Layer != b.Layer {
			return strings.Compare(string(a.Layer), string(b.Layer))
		}
		return cmp.Compare(order[a.ID], order[b.ID])
	})
	encoded, _ := json.Marshal(result.Instructions) // only strings, ints and bools
	result.report.Hash = digest(encoded)
	return result, nil
}

func (p Result) Text() string {
	items := make([]string, len(p.Instructions))
	for i, block := range p.Instructions {
		items[i] = block.Content
	}
	return Join(items...)
}

func (p Result) Inspect() Report {
	return Report{Sections: slices.Clone(p.report.Sections), Hash: p.report.Hash}
}

type Registry struct {
	mu       sync.RWMutex
	builders map[string]*Builder
}

func NewRegistry() *Registry { return &Registry{} }

func (r *Registry) Register(name string, b *Builder) error {
	if strings.TrimSpace(name) == "" || b == nil {
		return ErrInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.builders == nil {
		r.builders = make(map[string]*Builder)
	}
	if _, exists := r.builders[name]; exists {
		return ErrDuplicate
	}
	r.builders[name] = b.Clone()
	return nil
}

func (r *Registry) Lookup(name string) (*Builder, error) {
	if strings.TrimSpace(name) == "" {
		return nil, ErrInvalid
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.builders[name]
	if !ok {
		return nil, ErrNotFound
	}
	return b.Clone(), nil
}
