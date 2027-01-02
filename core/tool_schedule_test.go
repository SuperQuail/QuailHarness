package core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/superquail/quailharness/core/toolset"
)

func TestFileBatchPlanner(t *testing.T) {
	propose := func(name, path string) ProposedCall {
		return ProposedCall{Tool: ToolRef{Name: name}, Args: raw(map[string]string{"path": path})}
	}
	a, b := propose("write_file", "dir/one"), propose("edit_file", "dir/two")
	read := propose("read_file", "one")
	for _, c := range []struct {
		calls []ProposedCall
		n     int
	}{
		{[]ProposedCall{a, b, read}, 2},
		{[]ProposedCall{a, propose("edit_file", "DIR/ONE")}, 1},
		{[]ProposedCall{a, propose("delete_path", "dir")}, 1},
		{[]ProposedCall{read, read, a}, 2},
		{[]ProposedCall{a, a}, 1},
	} {
		if got := ToolBatchSize(c.calls); got != c.n {
			t.Fatalf("got %d want %d", got, c.n)
		}
	}
	reads := make([]ProposedCall, 40)
	for i := range reads {
		reads[i] = read
	}
	if n := ToolBatchSize(reads); n != 16 {
		t.Fatal(n)
	}
}

type concurrentReader struct {
	started chan string
	release chan struct{}
}

func (r *concurrentReader) ToolBatchSize(calls []ProposedCall) int                     { return ToolBatchSize(calls) }
func (r *concurrentReader) BatchContext(ctx context.Context, _ string) context.Context { return ctx }
func (r *concurrentReader) Run(ctx context.Context, tc ToolContext) (json.RawMessage, error) {
	select {
	case r.started <- tc.CallID:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.release:
	}
	return raw(tc.CallID), nil
}
func TestCoreParallelOrderedReceipts(t *testing.T) {
	r := &concurrentReader{started: make(chan string, 2), release: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	lm := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		if req.Messages[len(req.Messages)-1].Role == "user" {
			return Reply{Calls: []ProposedCall{
				{CallID: "first", Tool: ToolRef{Name: "read_file"}, Args: raw(map[string]string{"path": "a"})},
				{CallID: "next", Tool: ToolRef{Name: "read_file"}, Args: raw(map[string]string{"path": "b"})},
			}}, nil
		}
		msgs := req.Messages[len(req.Messages)-2:]
		if msgs[0].Parts[0].CallID != "first" || msgs[1].Parts[0].CallID != "next" {
			return Reply{}, errors.New("order changed")
		}
		return Reply{Text: "done"}, nil
	})
	a, err := NewAgent(AgentConfig{Mode: ReadOnly, Runner: r, Model: lm, Toolset: toolset.Only("read_file")})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range 2 {
			select {
			case <-r.started:
			case <-ctx.Done():
				return
			}
		}
		close(r.release)
	}()
	reply, err := a.Run(ctx, "Read both files")
	if err != nil || reply.Text != "done" {
		t.Fatal(reply, err)
	}
}
func TestApprovalTimeoutValidation(t *testing.T) {
	d, _ := BuiltinTool("exec_command")
	for _, value := range []string{"0", "-1", "null", "2147483648", "1.5", "1.0"} {
		if err := ValidateToolArgs(d, json.RawMessage(`{"argv":["go","version"],"approval_timeout_ms":`+value+"}")); err == nil {
			t.Fatal(value)
		}
	}
}
