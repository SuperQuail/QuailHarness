package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// Host APIs trust the embedding application. Tool calls derive their boundary
// from the stored task, never from a scope supplied by the model.
type resourceOwner struct {
	Scope, SessionID, TaskID string
}

func owner(t taskRow) resourceOwner { return resourceOwner{t.Scope, t.SessionID, t.ID} }

func (o resourceOwner) visible(t taskRow, id, ref string) bool {
	if o.Scope != t.Scope || o.Scope == "" && (o.SessionID == "" || o.SessionID != t.SessionID) {
		return false
	}
	return t.ParentID == "" && t.InstanceID == "" || t.ID == o.TaskID ||
		slices.Contains(t.Refs, id) || ref != "" && slices.Contains(t.Refs, ref)
}

type memoryRow struct {
	Memory
	TaskID, SessionID, Retention string
	Sources                      []string
	Version                      int64
	ExpiresAt                    *time.Time
}

func (m memoryRow) visible(t taskRow) bool {
	if m.ExpiresAt != nil && !now().Before(*m.ExpiresAt) {
		return false
	}
	switch m.Retention {
	case "session":
		if m.SessionID == "" || m.SessionID != t.SessionID {
			return false
		}
	case "task":
		if m.TaskID == "" || m.TaskID != t.ID {
			return false
		}
	}
	return (resourceOwner{m.Scope, m.SessionID, m.TaskID}).visible(t, m.ID, "")
}

func (m *memoryRow) applyRetention() error {
	switch m.Retention {
	case "", "project":
		return nil
	case "session":
		if m.SessionID == "" {
			return core.ErrInvalid
		}
		return nil
	case "task":
		if m.TaskID == "" {
			return core.ErrInvalid
		}
		return nil
	}
	start := now()
	expiry, err := time.Parse(time.RFC3339Nano, m.Retention)
	if err != nil {
		d, err := time.ParseDuration(m.Retention)
		if err != nil || d <= 0 {
			return core.ErrInvalid
		}
		expiry = start.Add(d)
	}
	if !start.Before(expiry) {
		return core.ErrInvalid
	}
	expiry = expiry.UTC()
	m.ExpiresAt = &expiry
	return nil
}

func removeMemory(tx Transaction, m memoryRow) error {
	if m.SessionID != "" {
		if err := put(tx, "forgotten_memory", m.ID, resourceOwner{m.Scope, m.SessionID, m.TaskID}); err != nil {
			return err
		}
	}
	return tx.Delete("memory", m.ID)
}

// PurgeExpiredMemory removes expired memory versions and source references.
// Call it periodically for idle installations. Searches and model reads also
// perform lazy cleanup. Historical messages follow their own retention policy.
func (e *Engine) PurgeExpiredMemory(ctx context.Context) (int, error) {
	count := 0
	err := e.update(ctx, func(tx Transaction) error {
		items, err := rows[memoryRow](tx, "memory")
		if err != nil {
			return err
		}
		cutoff := now()
		for _, m := range items {
			expired := m.ExpiresAt != nil && !cutoff.Before(*m.ExpiresAt)
			if m.Retention == "task" {
				owner, err := get[taskRow](tx, "tasks", m.TaskID)
				if err != nil && !errors.Is(err, core.ErrNotFound) {
					return err
				}
				expired = expired || err != nil || terminal(owner.State)
			}
			if !expired {
				continue
			}
			if err = removeMemory(tx, m); err != nil {
				return err
			}
			count++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s memoryService) Save(ctx context.Context, item Memory, opts ...Option) (Memory, error) {
	if strings.TrimSpace(item.Scope) == "" || item.ID != "" {
		return Memory{}, core.ErrInvalid
	}
	m, err := s.save(ctx, memoryRow{Memory: item, Sources: []string{item.Source}}, opts)
	return m.Memory, err
}

func (s memoryService) save(ctx context.Context, input memoryRow, opts []Option) (memoryRow, error) {
	if strings.TrimSpace(input.Text) == "" || len(input.Sources) == 0 {
		return memoryRow{}, core.ErrInvalid
	}
	for _, src := range input.Sources {
		if strings.TrimSpace(src) == "" {
			return memoryRow{}, core.ErrInvalid
		}
	}
	// Store only the ID in the replay receipt. Forget must also prevent a
	// duplicate Save from returning a stale copy of the original text.
	id, err := mutate(ctx, s.Engine, "memory.save", input, opts, func(tx Transaction, _ Option) (string, error) {
		if err := input.applyRetention(); err != nil {
			return "", err
		}
		input.ID = uid()
		input.Version = 1
		input.Source = input.Sources[0]
		return input.ID, put(tx, "memory", input.ID, input)
	})
	if err != nil {
		return memoryRow{}, err
	}
	return read[memoryRow](ctx, s.Engine, "memory", id)
}

func (s memoryService) Search(ctx context.Context, scope, query string) ([]Memory, error) {
	if strings.TrimSpace(scope) == "" {
		return nil, core.ErrInvalid
	}
	rows, err := s.search(ctx, taskRow{Scope: scope}, query)
	if err != nil {
		return nil, err
	}
	out := make([]Memory, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.Memory)
	}
	return out, nil
}

func (s memoryService) search(ctx context.Context, t taskRow, query string) ([]memoryRow, error) {
	items, err := list[memoryRow](ctx, s.Engine, "memory")
	if err != nil {
		return nil, err
	}
	cutoff := now()
	needsPurge := false
	for _, m := range items {
		if m.ExpiresAt != nil && !cutoff.Before(*m.ExpiresAt) || m.Retention == "task" {
			needsPurge = true
			break
		}
	}
	if needsPurge {
		if _, err := s.PurgeExpiredMemory(ctx); err != nil {
			return nil, err
		}
		items, err = list[memoryRow](ctx, s.Engine, "memory")
		if err != nil {
			return nil, err
		}
	}
	query = strings.ToLower(query)
	return slices.DeleteFunc(items, func(m memoryRow) bool {
		return !m.visible(t) || !strings.Contains(strings.ToLower(m.Text), query)
	}), nil
}

func (s memoryService) Forget(ctx context.Context, id string, opts ...Option) (Receipt, error) {
	return s.forget(ctx, nil, id, opts)
}

func (s memoryService) forget(ctx context.Context, t *taskRow, id string, opts []Option) (Receipt, error) {
	return mutate(ctx, s.Engine, "memory.forget", id, opts, func(tx Transaction, o Option) (Receipt, error) {
		m, err := get[memoryRow](tx, "memory", id)
		if err != nil {
			return Receipt{}, err
		}
		if t != nil && !m.visible(*t) {
			return Receipt{}, core.ErrDenied
		}
		if o.version != 0 && o.version != m.Version {
			return Receipt{}, core.ErrConflict
		}
		return receipt(id, "Forgotten", m.Version+1), removeMemory(tx, m)
	})
}

type artifactRow struct {
	Artifact
	resourceOwner
	Name, Kind string
	RetainedBy []string
}

func (a artifactRow) accessible(t taskRow) bool {
	if a.Scope == "" && slices.Contains(a.RetainedBy, t.SessionID) {
		a.SessionID = t.SessionID
	}
	return a.visible(t, a.ID, a.Ref)
}

// Publish records immutable bytes for the task's scope. Re-publishing the same
// name creates a new ID, so existing references always select the same content.
func (e *Engine) Publish(ctx context.Context, taskID, name string, data []byte) (Artifact, error) {
	if strings.TrimSpace(name) == "" || taskID == "" {
		return Artifact{}, core.ErrInvalid
	}
	if len(data) > core.MaxToolBytes {
		return Artifact{}, core.ErrLimit
	}
	id := uid()
	artifact := Artifact{ID: id, Digest: digest(data), Ref: id + "@v1", Version: 1}
	err := e.update(ctx, func(tx Transaction) error {
		t, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		kind := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
		if kind == "md" || kind == "txt" || kind == "" {
			kind = "report"
		}
		if err := put(tx, "artifacts", id, artifactRow{Artifact: artifact, resourceOwner: owner(t), Name: name, Kind: kind}); err != nil {
			return err
		}
		return tx.Put("artifact_data", id, data)
	})
	if err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

func artifactByRef(r Reader, ref string) (artifactRow, error) {
	id, _, versioned := strings.Cut(ref, "@")
	a, err := get[artifactRow](r, "artifacts", id)
	if err != nil {
		return artifactRow{}, err
	}
	if versioned && ref != a.Ref {
		return artifactRow{}, core.ErrNotFound
	}
	return a, nil
}

func validateArtifact(r Reader, ref, scope, sessionID string) error {
	a, err := artifactByRef(r, ref)
	if err != nil {
		return err
	}
	if !a.accessible(taskRow{Scope: scope, SessionID: sessionID}) {
		return core.ErrDenied
	}
	return nil
}

func (s artifactsService) Get(ctx context.Context, id string) (Artifact, error) {
	a, err := read[artifactRow](ctx, s.Engine, "artifacts", id)
	return a.Artifact, err
}

func (s artifactsService) Read(ctx context.Context, ref string) ([]byte, error) {
	_, data, err := s.readArtifact(ctx, nil, ref, 0)
	return data, err
}

func (s artifactsService) readArtifact(ctx context.Context, t *taskRow, ref string, version int64) (artifactRow, []byte, error) {
	var a artifactRow
	var data []byte
	err := s.store.View(ctx, func(r Reader) error {
		var err error
		a, err = artifactByRef(r, ref)
		if err != nil {
			return err
		}
		if t != nil && !a.accessible(*t) {
			return core.ErrDenied
		}
		if version != 0 && version != a.Version {
			return core.ErrNotFound
		}
		data, err = r.Get("artifact_data", a.ID)
		if err != nil {
			return err
		}
		if digest(data) != a.Digest {
			return core.ErrConflict
		}
		return nil
	})
	if err != nil {
		return artifactRow{}, nil, err
	}
	return a, data, nil
}

func (s extensionsService) catalog(ctx context.Context, taskID string) ([]Skill, error) {
	if s.cfg.Extensions == nil {
		return nil, core.ErrUnsupported
	}
	if _, err := read[taskRow](ctx, s.Engine, "tasks", taskID); err != nil {
		return nil, err
	}
	items, err := s.cfg.Extensions.Skills(ctx, taskID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(items))
	for _, skill := range items {
		if skill.Name == "" || skill.Version == "" {
			return nil, core.ErrInvalid
		}
		if seen[skill.Name] {
			return nil, core.ErrConflict
		}
		seen[skill.Name] = true
	}
	if len(items) > 0 {
		if err = s.update(ctx, func(tx Transaction) error { return persistSkills(tx, items) }); err != nil {
			return nil, err
		}
	}
	return slices.Clone(items), nil
}

type skillRecord struct {
	Name, Version, Digest string
}

// The catalog is scoped to a task. Missing entries revoke that task's access
// at the next prompt build, without disabling the skill for every other task.
func persistSkills(tx Transaction, items []Skill) error {
	for _, skill := range items {
		id := digest(raw([]string{skill.Name, skill.Version}))
		hash := digest([]byte(skill.Body))
		existing, err := get[skillRecord](tx, "skills", id)
		if err == nil {
			if existing.Digest != hash {
				return errors.Join(core.ErrConflict, core.ErrDenied)
			}
			continue
		}
		if !errors.Is(err, core.ErrNotFound) {
			return err
		}
		if err = put(tx, "skills", id, skillRecord{Name: skill.Name, Version: skill.Version, Digest: hash}); err != nil {
			return err
		}
	}
	return nil
}

func (s extensionsService) Skills(ctx context.Context, taskID string) ([]Skill, error) {
	items, err := s.catalog(ctx, taskID)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Body = ""
	}
	return items, nil
}

func (s extensionsService) LoadSkill(ctx context.Context, taskID, name string, opts ...Option) (Skill, error) {
	items, err := s.catalog(ctx, taskID)
	if err != nil {
		return Skill{}, err
	}
	i := slices.IndexFunc(items, func(v Skill) bool { return v.Name == name })
	if i < 0 {
		return Skill{}, core.ErrNotFound
	}
	skill := items[i]
	if skill.Body == "" {
		return Skill{}, core.ErrInvalid
	}
	// Recheck authorization against the live catalog even on a keyed replay.
	// Receipts pin the selected content without retaining another copy of it.
	_, err = mutate(ctx, s.Engine, "skill.load", []string{taskID, name, skill.Version, digest([]byte(skill.Body))}, opts, func(tx Transaction, _ Option) (string, error) {
		t, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return "", err
		}
		for i, loaded := range t.Skills {
			if loaded.Name != name {
				continue
			}
			if loaded.Version == skill.Version && loaded.Body != skill.Body {
				return "", core.ErrConflict
			}
			t.Skills[i] = skill
			return taskID, put(tx, "tasks", taskID, t)
		}
		t.Skills = append(t.Skills, skill)
		return taskID, put(tx, "tasks", taskID, t)
	})
	if err != nil {
		return Skill{}, err
	}
	return skill, nil
}

func (s extensionsService) Servers(ctx context.Context, scope string) ([]Server, error) {
	if s.cfg.Extensions == nil {
		return nil, core.ErrUnsupported
	}
	servers, err := s.cfg.Extensions.Servers(ctx, scope)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	names := map[string]bool{}
	for _, server := range servers {
		if strings.TrimSpace(server.ID) == "" {
			return nil, core.ErrInvalid
		}
		name := server.Name
		if name == "" {
			name = server.ID
		}
		if seen[server.ID] || names[name] {
			return nil, core.ErrConflict
		}
		seen[server.ID], names[name] = true, true
	}
	return slices.Clone(servers), nil
}

// NodeConnector authenticates the remote node and reports its negotiated
// identity and capabilities. The engine never interprets a credential ref.
type NodeConnector interface {
	Connect(context.Context, NodeConfig) (Node, error)
	Disconnect(context.Context, string) error
}

// Reserve the key before calling a host adapter. The adapter can call the
// engine, so it cannot run inside a Store transaction. An incomplete attempt
// stays reserved and will never silently repeat the external action.
func externalAction[T any](ctx context.Context, e *Engine, kind string, input any, opts []Option,
	invoke func() (T, error), save func(Transaction, T) error) (T, error) {
	var zero T
	if e.ctx.Err() != nil {
		return zero, context.Canceled
	}
	o, err := options(opts)
	if err != nil {
		return zero, err
	}
	token := uid()
	if o.key != "" {
		prior, err := mutate(ctx, e, kind, input, opts, func(Transaction, Option) (string, error) { return token, nil })
		if err != nil {
			return zero, err
		}
		if prior != token {
			v, err := read[T](ctx, e, "external_results", prior)
			if errors.Is(err, core.ErrNotFound) {
				return zero, core.ErrBusy
			}
			return v, err
		}
	}
	v, err := invoke()
	if err != nil {
		return zero, err
	}
	if save == nil && o.key == "" {
		return v, nil
	}
	err = e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		if save != nil {
			if err := save(tx, v); err != nil {
				return err
			}
		}
		if o.key != "" {
			return put(tx, "external_results", token, v)
		}
		return nil
	})
	if err != nil {
		return zero, err
	}
	return v, nil
}

func (s extensionsService) Refresh(ctx context.Context, id string, opts ...Option) (Receipt, error) {
	if s.cfg.Extensions == nil {
		return Receipt{}, core.ErrUnsupported
	}
	if id == "" {
		return Receipt{}, core.ErrInvalid
	}
	return externalAction(ctx, s.Engine, "extension.refresh", id, opts, func() (Receipt, error) {
		server, err := s.cfg.Extensions.Refresh(ctx, id)
		if err != nil {
			return Receipt{}, err
		}
		if server.ID != id {
			return Receipt{}, core.ErrConflict
		}
		return receipt(id, "Succeeded", 1), nil
	}, nil)
}

func (s nodesService) Connect(ctx context.Context, cfg NodeConfig, opts ...Option) (Node, error) {
	if s.cfg.Nodes == nil {
		return Node{}, core.ErrUnsupported
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.TrimSpace(cfg.Name) == "" {
		return Node{}, core.ErrInvalid
	}
	return externalAction(ctx, s.Engine, "node.connect", cfg, opts, func() (Node, error) {
		node, err := s.cfg.Nodes.Connect(ctx, cfg)
		if err != nil {
			return Node{}, err
		}
		if strings.TrimSpace(node.ID) == "" || node.ID == localNodeID {
			return Node{}, core.ErrInvalid
		}
		if node.Name == "" {
			node.Name = cfg.Name
		}
		if node.State == "" {
			node.State = "Connected"
		}
		node.Capabilities = slices.Clone(node.Capabilities)
		return node, nil
	}, func(tx Transaction, node Node) error {
		return put(tx, "nodes", node.ID, node)
	})
}

func (s nodesService) List(ctx context.Context, p Page) (PageOf[Node], error) {
	items, err := list[Node](ctx, s.Engine, "nodes")
	if err != nil {
		return PageOf[Node]{}, err
	}
	return pageOf(items, p)
}

func (s nodesService) Disconnect(ctx context.Context, id string, opts ...Option) (Receipt, error) {
	if s.cfg.Nodes == nil {
		return Receipt{}, core.ErrUnsupported
	}
	return externalAction(ctx, s.Engine, "node.disconnect", id, opts, func() (Receipt, error) {
		n, err := read[Node](ctx, s.Engine, "nodes", id)
		if err != nil {
			return Receipt{}, err
		}
		if n.State != "Disconnected" {
			if err := s.cfg.Nodes.Disconnect(ctx, id); err != nil {
				return Receipt{}, err
			}
		}
		return receipt(id, "Disconnected", 1), nil
	}, func(tx Transaction, _ Receipt) error {
		n, err := get[Node](tx, "nodes", id)
		if err != nil {
			return err
		}
		n.State = "Disconnected"
		return put(tx, "nodes", id, n)
	})
}

// The registry validates tool arguments before dispatch. Keep model-facing
// fields separate from storage records so task/session IDs are never exposed.
type resourceArgs struct {
	Args                                              json.RawMessage
	MemoryID                                          string `json:"memory_id"`
	ArtifactID                                        string `json:"artifact_id"`
	Expected                                          int64  `json:"expected_version"`
	Query, Scope, Retention, Source, Name, Path, Kind string
	Text                                              *string
	Sources                                           []string
	Version                                           int64
	Start, End                                        int
}

func (e *Engine) resourceTool(ctx context.Context, t taskRow, call core.ToolCall) (json.RawMessage, error) {
	var in resourceArgs
	if err := json.Unmarshal(call.Args, &in); err != nil {
		return nil, core.ErrInvalid
	}
	name := call.Tool.Name
	if in.Scope != "" && in.Scope != t.Scope {
		return nil, core.ErrDenied
	}
	if WriteTool(name) && (t.Mode == "" || t.Mode == core.ReadOnly) {
		return nil, core.ErrDenied
	}
	var out any
	var err error
	switch {
	case strings.HasPrefix(name, "memory_"):
		out, err = memoryService{e}.tool(ctx, t, name, in)
	case strings.HasPrefix(name, "skill_"):
		out, err = extensionsService{e}.tool(ctx, t, name, in)
	case strings.HasPrefix(name, "artifact_"):
		out, err = artifactsService{e}.tool(ctx, t, name, in)
	default:
		return nil, core.ErrUnsupported
	}
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(out)
	if len(data) > core.MaxToolBytes {
		return nil, core.ErrLimit
	}
	return data, err
}

func memoryOutput(m memoryRow, summary bool) map[string]any {
	out := map[string]any{"memory_id": m.ID, "version": m.Version, "sources": m.Sources, "retention": m.Retention}
	if m.ExpiresAt != nil {
		out["expires_at"] = m.ExpiresAt
	}
	if summary {
		text := []rune(m.Text)
		out["summary"] = string(text[:min(len(text), 120)])
	} else {
		out["text"] = m.Text
	}
	return out
}

func (s memoryService) tool(ctx context.Context, t taskRow, name string, in resourceArgs) (any, error) {
	if name == "memory_read" || name == "memory_update" || name == "memory_forget" {
		if _, err := s.PurgeExpiredMemory(ctx); err != nil {
			return nil, err
		}
	}
	switch name {
	case "memory_search":
		rows, err := s.search(ctx, t, in.Query)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(rows))
		for _, m := range rows {
			out = append(out, memoryOutput(m, true))
		}
		return out, nil
	case "memory_read":
		m, err := read[memoryRow](ctx, s.Engine, "memory", in.MemoryID)
		if err != nil {
			return nil, err
		}
		if !m.visible(t) {
			return nil, core.ErrDenied
		}
		return memoryOutput(m, false), nil
	case "memory_save":
		if in.Text == nil {
			return nil, core.ErrInvalid
		}
		m, err := s.save(ctx, memoryRow{Memory: Memory{Text: *in.Text, Scope: t.Scope}, TaskID: t.ID, SessionID: t.SessionID,
			Sources: in.Sources, Retention: in.Retention}, nil)
		if err != nil {
			return nil, err
		}
		return memoryOutput(m, false), nil
	case "memory_update":
		if in.Text == nil || strings.TrimSpace(*in.Text) == "" {
			return nil, core.ErrInvalid
		}
		var m memoryRow
		err := s.update(ctx, func(tx Transaction) error {
			var err error
			m, err = get[memoryRow](tx, "memory", in.MemoryID)
			if err != nil {
				return err
			}
			if !m.visible(t) {
				return core.ErrDenied
			}
			if err := requireVersion(Option{version: in.Expected}, m.Version); err != nil {
				return err
			}
			m.Text = *in.Text
			m.Version++
			return put(tx, "memory", m.ID, m)
		})
		if err != nil {
			return nil, err
		}
		return memoryOutput(m, false), nil
	case "memory_forget":
		r, err := s.forget(ctx, &t, in.MemoryID, nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"memory_id": r.ID, "state": r.State, "version": r.Version}, nil
	default:
		return nil, core.ErrUnsupported
	}
}

func (s extensionsService) tool(ctx context.Context, t taskRow, name string, in resourceArgs) (any, error) {
	if name == "skill_load" {
		skill, err := s.LoadSkill(ctx, t.ID, in.Name)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"name": skill.Name, "description": skill.Description, "version": skill.Version, "body": skill.Body}
		// Parameters are untrusted tool data. Never substitute them into the
		// authorized skill body used to build subsequent system instructions.
		if len(in.Args) > 0 {
			out["args"] = in.Args
		}
		return out, nil
	}
	if name != "skill_list" && name != "skill_search" {
		return nil, core.ErrUnsupported
	}
	skills, err := s.Skills(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(skills))
	for _, skill := range skills {
		if in.Source != "" && !strings.HasPrefix(skill.Name, in.Source+"/") {
			continue
		}
		if !strings.Contains(strings.ToLower(skill.Name+" "+skill.Description), strings.ToLower(in.Query)) {
			continue
		}
		out = append(out, map[string]string{"name": skill.Name, "description": skill.Description, "version": skill.Version})
	}
	return out, nil
}

func artifactOutput(a Artifact, name string) map[string]any {
	return map[string]any{"artifact_id": a.ID, "name": name, "ref": a.Ref, "version": a.Version, "digest": a.Digest}
}

func (s artifactsService) tool(ctx context.Context, t taskRow, name string, in resourceArgs) (any, error) {
	switch name {
	case "artifact_list":
		rows, err := list[artifactRow](ctx, s.Engine, "artifacts")
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0)
		for _, a := range rows {
			if a.accessible(t) && (in.Kind == "" || a.Kind == in.Kind) {
				out = append(out, artifactOutput(a.Artifact, a.Name))
			}
		}
		return out, nil
	case "artifact_read":
		a, b, err := s.readArtifact(ctx, &t, in.ArtifactID, in.Version)
		if err != nil {
			return nil, err
		}
		value, err := core.TextRange(b, in.Start, in.End)
		if err != nil {
			return nil, err
		}
		out := artifactOutput(a.Artifact, a.Name)
		block := value.(map[string]any)
		for _, k := range []string{"content", "start", "end", "total"} {
			out[k] = block[k]
		}
		return out, nil
	case "artifact_publish":
		if in.Path != "" {
			if in.Name != "" || in.Text != nil {
				return nil, core.ErrInvalid
			}
			content, err := s.readWorkspace(ctx, t, in.Path)
			if err != nil {
				return nil, err
			}
			in.Name, in.Text = in.Path, &content
		}
		if in.Text == nil {
			return nil, core.ErrInvalid
		}
		a, err := s.Publish(ctx, t.ID, in.Name, []byte(*in.Text))
		if err != nil {
			return nil, err
		}
		return artifactOutput(a, in.Name), nil
	default:
		return nil, core.ErrUnsupported
	}
}

// Publishing a path must not grant an implicit file read. Go through exactly
// the same tool permissions, runner, and revision checks as read_file.
func (s artifactsService) readWorkspace(ctx context.Context, t taskRow, path string) (string, error) {
	def, _ := core.BuiltinTool("read_file")
	ref := def.Ref
	if !slices.Contains(t.Tools, ref) {
		return "", core.ErrDenied
	}
	res, err := s.Tools().Call(ctx, t.ID, core.ToolCall{Tool: ref, Args: raw(map[string]string{"path": path})})
	if err != nil {
		return "", err
	}
	if res.State != "Succeeded" {
		return "", core.ErrDenied
	}
	var f struct {
		Content           *string
		Start, End, Total int
		Version           string
	}
	if json.Unmarshal(res.Data, &f) != nil || f.Content == nil {
		return "", core.ErrInvalid
	}
	if f.Start > 1 || f.End < f.Total {
		return "", core.ErrLimit
	}
	if strings.HasPrefix(f.Version, "sha256:") && f.Version != "sha256:"+digest([]byte(*f.Content)) {
		return "", core.ErrConflict
	}
	return *f.Content, nil
}
