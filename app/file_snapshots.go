package app

import (
	"context"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

const fileCheckpointBucket = "file_checkpoints"

// FileCheckpoint.ID selects a session record. SnapshotID is the runner's
// content version, which can be identical across sessions and checkpoints.
type FileCheckpoint struct {
	ID, SnapshotID, SessionID, Scope string
	Workspace                        core.WorkspaceRef
	Source, Label                    string
	CreatedAt                        time.Time
}

type fileCheckpointRow struct {
	FileCheckpoint
	Directory string
}

type fileScope struct {
	q    RollbackRequest
	r    *checkpointBinding
	root string
	dir  string
	tc   core.ToolContext
}

// Pin the resolved path and a stable stat field across restarts. Directory
// mtime changes on ordinary edits. Windows exposes creation time via Sys.
func (r *checkpointBinding) fileDirectory() (string, error) {
	root := r.root
	if r.identity != "" {
		return digest(raw([]any{"remote", r.identity, root})), nil
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", core.ErrDenied
	}
	stat := reflect.Indirect(reflect.ValueOf(info.Sys()))
	if stat.Kind() == reflect.Struct {
		dev, ino := stat.FieldByName("Dev"), stat.FieldByName("Ino")
		if dev.IsValid() && ino.IsValid() {
			return digest(raw([]any{root, dev.Interface(), ino.Interface()})), nil
		}
		if created := stat.FieldByName("CreationTime"); created.IsValid() {
			return digest(raw([]any{root, created.Interface()})), nil
		}
	}
	return "", core.ErrUnsupported
}

func (e *Engine) fileScope(ctx context.Context, q RollbackRequest, write bool) (fileScope, error) {
	var s fileScope
	if q.ChangeSetID != "" || q.RollbackID != "" {
		return s, core.ErrInvalid
	}
	r, err := e.checkpointScope(ctx, &q, write)
	if err != nil {
		return s, err
	}
	root := r.root
	dir, err := r.fileDirectory()
	if err != nil {
		return s, err
	}
	s = fileScope{q: q, r: r, root: root, dir: dir}
	s.tc = core.ToolContext{Root: root, Workspace: q.Workspace, RunID: q.RunID, TaskID: q.TaskID}
	err = e.store.View(ctx, func(tx Reader) error {
		return e.fileAccess(tx, &s, write)
	})
	return s, err
}

func (e *Engine) fileAccess(tx Reader, s *fileScope, write bool) error {
	q := s.q
	session, err := get[sessionRow](tx, "sessions", q.SessionID)
	if err != nil {
		return err
	}
	if write && e.sessionInfo(session).HistoryOnly {
		return ErrHistoryOnly
	}
	s.tc.Scope = session.Scope
	if q.TaskID != "" {
		_, s.tc.Mode, err = e.checkpointOwner(tx, q, q.TaskID, q.RunID, s.root, write)
	} else {
		s.tc.Mode, err = scopedMode(tx, session.Scope, limitMode(e.cfg.Mode, session.AccessMode))
	}
	if err != nil {
		return err
	}
	if session.ID != q.SessionID || write && s.tc.Mode == core.ReadOnly {
		return core.ErrDenied
	}
	return nil
}

func (s fileScope) owns(row fileCheckpointRow) bool {
	return row.SessionID == s.q.SessionID && row.Scope == s.tc.Scope && row.Workspace == s.q.Workspace && row.Directory == s.dir
}

func (e *Engine) recordFileCheckpoint(ctx context.Context, s fileScope, version, source, label string, intent remoteAction) (FileCheckpoint, error) {
	// Host policy callbacks and capture may have changed the scope or directory.
	q := s.q
	liveRunner, err := e.checkpointScope(ctx, &q, true)
	if err != nil {
		return FileCheckpoint{}, err
	}
	dir, err := liveRunner.fileDirectory()
	if err != nil {
		return FileCheckpoint{}, err
	}
	if dir != s.dir || q != s.q {
		return FileCheckpoint{}, core.ErrDenied
	}
	cp := FileCheckpoint{ID: uid(), SnapshotID: version, SessionID: s.q.SessionID, Scope: s.tc.Scope,
		Workspace: s.q.Workspace, Source: source, Label: label, CreatedAt: now()}
	err = e.store.Update(ctx, func(tx Transaction) error {
		if err := rollbackIdle(tx, s.q); err != nil {
			return err
		}
		live := s
		if err := e.fileAccess(tx, &live, true); err != nil {
			return err
		}
		if live.tc.Scope != s.tc.Scope || live.tc.Mode != s.tc.Mode {
			return core.ErrDenied
		}
		log, err := loadRollbacks(tx, s.key())
		if err != nil {
			return err
		}
		if log.Pending != nil {
			return core.ErrBusy
		}
		if intent.ID != "" {
			cp.ID = intent.ID
			if err := e.admitRemote(tx, intent); err != nil {
				return err
			}
		}
		return put(tx, fileCheckpointBucket, cp.ID, fileCheckpointRow{cp, s.dir})
	})
	if err != nil {
		return FileCheckpoint{}, err
	}
	return cp, nil
}

func (s fileScope) key() string { return s.r.key(s.q.Workspace) }

func (e *Engine) SaveFileCheckpoint(ctx context.Context, q RollbackRequest, label string) (FileCheckpoint, error) {
	s, err := e.fileScope(ctx, q, true)
	if err != nil {
		return FileCheckpoint{}, err
	}
	snap, err := s.r.CaptureCheckpoint(ctx, s.q.Workspace)
	if err != nil {
		return FileCheckpoint{}, err
	}
	return e.recordFileCheckpoint(ctx, s, snap.ID, "manual", label, remoteAction{})
}

// FileCheckpoints lists manual and pre-restore checkpoints, newest first.
func (e *Engine) FileCheckpoints(ctx context.Context, q RollbackRequest) ([]FileCheckpoint, error) {
	s, err := e.fileScope(ctx, q, false)
	if err != nil {
		return nil, err
	}
	all, err := list[fileCheckpointRow](ctx, e, fileCheckpointBucket)
	if err != nil {
		return nil, err
	}
	var out []FileCheckpoint
	for _, row := range all {
		if s.owns(row) {
			out = append(out, row.FileCheckpoint)
		}
	}
	slices.SortFunc(out, func(a, b FileCheckpoint) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out, nil
}

// PreviewFileRestore includes every changed path, regardless of authorship.
// Pass Current back explicitly when confirming this whole-workspace restore.
func (e *Engine) PreviewFileRestore(ctx context.Context, q RollbackRequest, id string) (local.ChangePlan, error) {
	s, err := e.fileScope(ctx, q, true)
	if err != nil {
		return local.ChangePlan{}, err
	}
	return e.fileRestorePlan(ctx, s, id, "")
}

func (e *Engine) fileRestorePlan(ctx context.Context, s fileScope, id, expected string) (local.ChangePlan, error) {
	var zero local.ChangePlan
	if id == "" {
		return zero, core.ErrInvalid
	}
	row, err := read[fileCheckpointRow](ctx, e, fileCheckpointBucket, id)
	if err != nil {
		return zero, err
	}
	if row.ID != id || !s.owns(row) {
		return zero, core.ErrDenied
	}
	current, err := s.r.CaptureCheckpoint(ctx, s.q.Workspace)
	if err != nil {
		return zero, err
	}
	if expected != "" && current.ID != expected {
		return zero, core.ErrConflict
	}
	plan, err := s.r.PlanBetween(ctx, current.ID, row.SnapshotID, current.ID)
	if err != nil {
		return zero, err
	}
	if len(plan.Conflicts) != 0 {
		return zero, core.ErrConflict
	}
	// An ignored file may have appeared since the named checkpoint. Preserve
	// current coverage and authorize the exact result the runner will apply.
	target, err := s.r.PreviewChange(ctx, plan, nil)
	if err != nil {
		return zero, err
	}
	if target.ID != plan.After {
		plan, err = s.r.PlanBetween(ctx, current.ID, target.ID, current.ID)
		if err != nil {
			return zero, err
		}
		if len(plan.Conflicts) != 0 {
			return zero, core.ErrConflict
		}
	}
	def, _ := core.BuiltinTool("write_file")
	for _, c := range plan.Changes {
		s.tc.Call = core.ToolCall{Tool: def.Ref, Args: raw(map[string]string{"path": c.Path, "operation": "restore"})}
		d, err := core.AuthorizeTool(ctx, s.tc, s.r, e.cfg.Policy)
		if err != nil {
			return zero, err
		}
		if d.Verdict != "allow" {
			return zero, core.ErrDenied
		}
	}
	return plan, ctx.Err()
}

// RestoreFileCheckpoint replaces the entire captured workspace, including
// unrelated edits. It returns the durable pre-restore checkpoint and never
// advances selective Rollback/Redo history.
func (e *Engine) RestoreFileCheckpoint(ctx context.Context, q RollbackRequest, id, expectedCurrent string) (FileCheckpoint, error) {
	var zero FileCheckpoint
	if expectedCurrent == "" {
		return zero, core.ErrInvalid
	}
	s, err := e.fileScope(ctx, q, true)
	if err != nil {
		return zero, err
	}
	key := s.key()
	if _, busy := rollbackWriters.LoadOrStore(key, true); busy {
		return zero, core.ErrBusy
	}
	defer rollbackWriters.Delete(key)
	if st, ok := e.store.(*recordStore); ok && st.db != nil && st.db.Root != nil {
		f, err := st.db.Root.OpenFile("rollback-"+key+".lock", os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return zero, err
		}
		defer f.Close()
		if err = lockRollbackFile(f); err != nil {
			return zero, err
		}
	}
	plan, err := e.fileRestorePlan(ctx, s, id, expectedCurrent)
	if err != nil {
		return zero, err
	}
	intent, err := e.changeIntent(s.r, "restore", uid(), "", s.q, plan)
	if err != nil {
		return zero, err
	}
	backup, err := e.recordFileCheckpoint(ctx, s, plan.Current, "before_restore", "Before restore", intent)
	if err != nil {
		return zero, err
	}
	if intent.ID != "" {
		return backup, e.applyRemoteChange(ctx, s.r, intent, plan)
	}
	actual, err := s.r.ApplyChange(ctx, s.q.Workspace, plan, nil)
	if err == nil && actual.ID != plan.After {
		err = core.ErrOutcomeUnknown
	}
	return backup, err
}
