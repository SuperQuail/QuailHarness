package ssh

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/superquail/quailharness/core"
)

type journal struct {
	dir     string
	mu      sync.Mutex
	blocked bool
}
type record struct {
	Action, Call, Digest, Identity, Generation, Node, State string
	Result                                                  response
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func (j *journal) scan() error {
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "op-") {
			continue
		}
		v, e := j.load(entry.Name())
		if e != nil || v.State != "done" || errors.Is(v.Result.err(), core.ErrOutcomeUnknown) {
			j.blocked = true
			break
		}
		var job struct {
			ID  string `json:"job_id"`
			Ref string `json:"process_ref"`
		}
		if json.Unmarshal(v.Result.Data, &job) == nil && job.ID != "" && job.Ref != "" {
			if exit, e := j.load("job-" + key([]string{job.ID, job.Ref})); e != nil || exit.State != "done" || exit.Result.err() != nil {
				j.blocked = true
				break
			}
		}
	}
	return nil
}
func key(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func (j *journal) load(name string) (record, error) {
	var v record
	f, err := os.Open(filepath.Join(j.dir, name))
	if err != nil {
		return v, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, maxFrame+4096)).Decode(&v)
	return v, err
}
func (j *journal) save(name string, v record) error {
	f, err := os.CreateTemp(j.dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync()
	}
	e := f.Close()
	if err != nil {
		return err
	}
	if e != nil {
		return e
	}
	if err = os.Rename(f.Name(), filepath.Join(j.dir, name)); err != nil {
		return err
	}
	return syncDir(j.dir)
}
func (j *journal) do(m hello, q request, id, call string, invoke func() response) response {
	if len(id) > 512 || len(call) > 512 {
		return reply(q.ID, nil, core.ErrInvalid)
	}
	name := "op-" + key(id)
	requestID := q.ID
	q.ID = ""
	digest := key(q)
	j.mu.Lock()
	old, err := j.load(name)
	if err == nil {
		j.mu.Unlock()
		if old.Digest != digest || old.Action != id || old.Identity != m.Identity || old.Node != m.NodeID {
			return reply(requestID, nil, core.ErrConflict)
		}
		if old.State != "done" {
			return reply(requestID, nil, core.ErrOutcomeUnknown)
		}
		old.Result.ID = requestID
		return old.Result
	}
	if !os.IsNotExist(err) || j.blocked && mutating(q) {
		j.mu.Unlock()
		return reply(requestID, nil, core.ErrOutcomeUnknown)
	}
	v := record{Action: id, Call: call, Digest: digest, Identity: m.Identity, Generation: m.Generation, Node: m.NodeID, State: "started"}
	if j.save(name, v) != nil {
		j.mu.Unlock()
		return reply(requestID, nil, core.ErrOutcomeUnknown)
	}
	j.mu.Unlock()
	result := invoke()
	v.Result = result
	v.State = "done"
	j.mu.Lock()
	defer j.mu.Unlock()
	if mutating(q) && errors.Is(result.err(), core.ErrOutcomeUnknown) {
		j.blocked = true
	}
	if j.save(name, v) != nil {
		j.blocked = true
		return reply(requestID, nil, core.ErrOutcomeUnknown)
	}
	return result
}
func mutating(q request) bool { return q.Method != "run" || core.WriteTool(q.TC.Call.Tool.Name) }
func (j *journal) reconcile(m hello, id string) (core.ToolResult, error) {
	v, err := j.load("op-" + key(id))
	if err == nil && (v.Identity != m.Identity || v.Node != m.NodeID) {
		return core.ToolResult{}, core.ErrConflict
	}
	out := core.ToolResult{ActionID: id, CallID: v.Call, State: "Unknown"}
	if err != nil || v.Action != id || v.State != "done" || errors.Is(v.Result.err(), core.ErrOutcomeUnknown) {
		return out, core.ErrOutcomeUnknown
	}
	out.State = "Succeeded"
	out.Data = v.Result.Data
	if e := v.Result.err(); e != nil {
		out.State = "Failed"
		if errors.Is(e, core.ErrDenied) {
			out.State = "Denied"
		}
		out.Failure = &core.Failure{Code: "ssh", Reason: e.Error()}
	}
	return out, nil
}
func (s *service) wait(ctx context.Context, id, ref string) (json.RawMessage, error) {
	if v, err := s.journal.load("job-" + key([]string{id, ref})); err == nil && v.State == "done" && v.Identity == s.meta.Identity {
		return v.Result.Data, v.Result.err()
	}
	return s.runner.WaitJob(ctx, id, ref)
}
func (s *service) supervise(l *lease, tc core.ToolContext, data json.RawMessage) {
	var job struct {
		ID  string `json:"job_id"`
		Ref string `json:"process_ref"`
	}
	if json.Unmarshal(data, &job) != nil || job.ID == "" || job.Ref == "" {
		return
	}
	s.workers.Go(func() {
		stop := context.AfterFunc(l.ctx, func() {
			args, _ := json.Marshal(map[string]string{"job_id": job.ID, "process_ref": job.Ref, "reason": "SSH lease expired"})
			control := tc
			control.ActionID = ""
			control.Call = core.ToolCall{Tool: core.ToolRef{Name: "job_stop"}, Args: args}
			_, _ = s.runner.Run(context.Background(), control)
		})
		defer stop()
		data, err := s.runner.WaitJob(context.Background(), job.ID, job.Ref)
		v := record{Action: tc.ActionID, Identity: s.meta.Identity, Generation: s.meta.Generation, State: "done", Result: reply(job.ID, data, err)}
		if e := s.journal.save("job-"+key([]string{job.ID, job.Ref}), v); e != nil || err != nil {
			s.journal.mu.Lock()
			s.journal.blocked = true
			s.journal.mu.Unlock()
		}
	})
}
