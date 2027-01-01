package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestParallelJobHelper(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	name := os.Args[3]
	if err := os.WriteFile(name, []byte(name), 0600); err != nil {
		t.Fatal(err)
	}
	other := "first"
	if name == "first" {
		other = "second"
	}
	end := time.Now().Add(8 * time.Second)
	for time.Now().Before(end) {
		if _, err := os.Stat(other); err == nil {
			fmt.Println("overlap-" + name)
			os.Exit(0)
		}
		time.Sleep(10 * time.Millisecond)
	}
	os.Exit(31)
}

// The second call is produced by a different model step, after the first
// foreground command was promoted. Each helper fails if the peer never ran.
func TestModelJoinsPromotedCommand(t *testing.T) {
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, err := local.New(local.Config{Root: root, StateDir: t.TempDir(), Scheduler: &local.Scheduler{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	var step atomic.Int32
	var jobID, group string
	model := core.ModelFunc(func(_ context.Context, q core.Request) (core.Reply, error) {
		call := func(id, name string, args any) (core.Reply, error) {
			return core.Reply{Calls: []core.ProposedCall{{CallID: id, Tool: core.ToolRef{Name: name}, Args: raw(args)}}}, nil
		}
		last := q.Messages[len(q.Messages)-1]
		for i := len(q.Messages) - 1; i >= 0; i-- {
			if q.Messages[i].Role == "tool" {
				last = q.Messages[i]
				break
			}
		}
		var reply struct {
			State, Output string
			Group         string `json:"parallel_group"`
			ID            string `json:"job_id"`
			Exit          *int   `json:"exit_code"`
		}
		if last.Role == "tool" {
			if err := json.Unmarshal([]byte(last.Text), &reply); err != nil {
				return core.Reply{}, err
			}
		}
		selectCommand := func(name string, wait int) (core.Reply, error) {
			return call(name, "exec_command", map[string]any{"argv": []string{exe, "-test.run=^TestParallelJobHelper$", "--", name}, "wait_ms": wait, "timeout_ms": 20000, "parallel": true})
		}
		switch step.Add(1) {
		case 1:
			return selectCommand("first", 0)
		case 2:
			if reply.ID == "" || reply.Group == "" || reply.State != "Running" {
				return core.Reply{}, fmt.Errorf("missing job: %s", last.Text)
			}
			jobID, group = reply.ID, reply.Group
			return selectCommand("second", 20000)
		case 3:
			if reply.Exit == nil || *reply.Exit != 0 || reply.Group != group || !strings.Contains(reply.Output, "overlap-second") {
				return core.Reply{}, fmt.Errorf("not joined: %s", last.Text)
			}
			return call("result", "job_output", map[string]any{"job_id": jobID, "wait_ms": 3000})
		default:
			if !strings.Contains(last.Text, "overlap-first") && !(reply.Exit != nil && *reply.Exit == 0) {
				return core.Reply{}, fmt.Errorf("job failed: %s", last.Text)
			}
			return core.Reply{Text: "done"}, nil
		}
	})
	e := mustOpen(t, Config{Root: root, DataDir: t.TempDir(), Mode: core.FullAccess, Runner: r, Model: model, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	result, err := s.Chat(ctx, "verify")
	if err != nil || result.Text != "done" {
		t.Fatal(result, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		sets, err := r.ChangeSets(ctx, core.WorkspaceRef{})
		if err == nil && len(sets) == 1 && len(sets[0].ActionIDs) == 2 && len(sets[0].Changes) == 2 {
			if _, err = e.Rollback(ctx, RollbackRequest{SessionID: s.ID, ChangeSetID: sets[0].ID}, nil, nil); err != nil {
				if time.Now().Before(deadline) {
					time.Sleep(30 * time.Millisecond)
					continue
				}
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(sets, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, file := range []string{"first", "second"} {
		if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
			t.Fatal("group undo failed", file, err)
		}
	}
}
