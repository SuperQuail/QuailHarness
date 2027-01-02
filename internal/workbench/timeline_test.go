package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func TestTimelineReplay(t *testing.T) {
	for _, state := range []string{"Succeeded", "Failed", "Cancelled"} {
		t.Run(state, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			started, release := make(chan struct{}), make(chan struct{})
			tools := core.NewToolRegistry()
			def := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "lookup", Schema: json.RawMessage(`{"type":"object"}`)}
			if err := tools.Register(def, func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				close(started)
				select {
				case <-release:
					return json.RawMessage(`"ok"`), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}); err != nil {
				t.Fatal(err)
			}
			cfg := app.Config{DataDir: t.TempDir(), Tools: tools, Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if req.Messages[len(req.Messages)-1].Text == "next" {
					return core.Reply{Text: "next answer"}, nil
				}
				if len(req.Messages) == 1 {
					return core.Reply{Calls: []core.ProposedCall{{Tool: def.Ref, CallID: "lookup", Args: json.RawMessage(`{}`)}}}, nil
				}
				if state == "Failed" {
					return core.Reply{}, errors.New("model provider HTTP 429: private")
				}
				return core.Reply{Text: "answer", ReasoningSummary: "summary"}, nil
			})}
			open := func() *app.Engine {
				e, err := app.Open(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { e.Close() })
				return e
			}
			e := open()
			s, err := e.Sessions().Create(ctx, app.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			const first = "103592cf-663c-4258-9992-adb5c4314c04"
			const second = "813592cf-663c-4258-9992-adb5c4314c04"
			r, err := s.Send(ctx, "first", app.Key("workbench/"+first))
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			read := func() ([]object, []object) {
				t.Helper()
				v, err := messages(ctx, e, s.ID)
				b, _ := json.Marshal(v)
				if err != nil || v["loadFailed"] == true || strings.Contains(string(b), "private") || strings.Contains(string(b), "workbench/") {
					t.Fatal(v, err)
				}
				return v["messages"].([]object), v["activity"].([]object)
			}
			lines, activity := read()
			if len(lines) != 1 || lines[0]["text"] != "first" || lines[0]["seq"] != int64(0) || lines[0]["requestKey"] != first || len(activity) != 1 {
				t.Fatal(lines, activity)
			}
			tool := activity[0]
			version := r.Version
			for _, key := range []string{"workbench/" + second, "workbench/private"} {
				var receipt app.Receipt
				for range 2 {
					receipt, err = e.Runs().Append(ctx, r.ID, "repeat", app.Expect(version), app.Key(key))
					if err != nil {
						t.Fatal(err)
					}
				}
				version = receipt.Version
			}
			trace, err := e.Events().Trace(ctx, r.ID, app.Page{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			var seq []int64
			var firstTool int64
			for _, ev := range trace.Items {
				if ev.Kind == "run.append" {
					seq = append(seq, ev.Seq)
					if len(ev.Data) != 0 && string(ev.Data) != "null" {
						t.Fatal(ev)
					}
				}
				if strings.HasPrefix(ev.Kind, "tool.") && firstTool == 0 {
					firstTool = ev.Seq
				}
			}
			if len(seq) != 2 || firstTool <= 0 || firstTool >= seq[0] || tool["seq"] != firstTool || tool["turnID"] == nil {
				t.Fatal(trace, tool)
			}
			inputIDs := []any{lines[0]["lineID"], nil, nil}
			check := func(n int) {
				t.Helper()
				lines, activity := read()
				checkReplayPages(t, ctx, e, s.ID, lines, activity)
				for i, id := range inputIDs {
					if id != nil && lines[i]["lineID"] != id {
						t.Fatalf("input %d identity changed", i)
					}
					inputIDs[i] = lines[i]["lineID"]
				}
				if len(lines) != n || lines[1]["requestKey"] != second || lines[2]["requestKey"] != nil || len(activity) == 0 || activity[0]["seq"] != firstTool || activity[0]["turnID"] != tool["turnID"] {
					t.Fatal(lines, activity)
				}
				for i, want := range seq {
					if line := lines[i+1]; line["text"] != "repeat" || line["runID"] != r.ID || line["seq"] != want || line["role"] != "user" {
						t.Fatal(line)
					}
				}
				if state == "Failed" && n == 4 && lines[3]["role"] != "failure" || state == "Succeeded" && n > 3 && lines[3]["text"] != "answer" {
					t.Fatal(lines)
				}
			}
			check(3)
			if state == "Cancelled" {
				if _, err := e.Runs().Cancel(ctx, r.ID, "stop", app.Expect(version)); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != state {
				t.Fatal(result, err)
			}
			n := 4
			if state == "Cancelled" {
				n = 3
			}
			check(n)
			if _, err := s.Chat(ctx, "next", app.Key("private")); err != nil {
				t.Fatal(err)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			e = open()
			if state == "Failed" {
				n-- // The follow-up succeeded. Keep all inputs and tools, without the stale notice.
			}
			check(n + 2)
			lines, _ = read()
			if lines[n]["text"] != "next" || lines[n]["requestKey"] != nil || lines[n+1]["text"] != "next answer" {
				t.Fatal(lines)
			}
		})
	}
}
