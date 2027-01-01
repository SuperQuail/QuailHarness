//go:build live

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// TestLiveMagpieApprovalReview is an opt-in smoke test for the independent
// approval reviewer against the local Magpie gateway. Run:
// $env:QUAIL_LIVE_MAGPIE='1'; go test -tags live ./app -run TestLiveMagpieApprovalReview -v -count=1 -timeout 300s
func TestLiveMagpieApprovalReview(t *testing.T) {
	if os.Getenv("QUAIL_LIVE_MAGPIE") != "1" {
		t.Skip("set QUAIL_LIVE_MAGPIE=1 to run the live Magpie smoke test")
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	var mainCalls, runnerCalls atomic.Int32
	var toolFeedback atomic.Value
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if mainCalls.Add(1) == 1 {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: "live-approval-exec",
				Tool:   core.ToolRef{Name: "exec_command"},
				Args:   json.RawMessage(`{"argv":["echo","quail-review-smoke"],"shell":"none","cwd":"."}`),
			}}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "tool" || len(last.Parts) == 0 || last.Parts[0].Failed {
			return core.Reply{}, fmt.Errorf("scripted main model expected a successful tool result: role=%q parts=%d", last.Role, len(last.Parts))
		}
		toolFeedback.Store(last.Text)
		return core.Reply{Text: "The approval smoke test command completed."}, nil
	})
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		runnerCalls.Add(1)
		if tc.Call.Tool.Name != "exec_command" {
			return nil, fmt.Errorf("scripted runner got unexpected tool %q", tc.Call.Tool.Name)
		}
		var args struct {
			Argv []string `json:"argv"`
		}
		if err := json.Unmarshal(tc.Call.Args, &args); err != nil {
			return nil, fmt.Errorf("scripted runner args: %w", err)
		}
		if len(args.Argv) != 2 || args.Argv[0] != "echo" || args.Argv[1] != "quail-review-smoke" {
			return nil, fmt.Errorf("scripted runner got unexpected argv %q", args.Argv)
		}
		return json.RawMessage(`{"exit_code":0,"stdout":"quail-review-smoke","stderr":""}`), nil
	})

	engine, err := app.Open(ctx, app.Config{
		DataDir: t.TempDir(),
		Model:   main,
		ModelID: "scripted-main",
		Mode:    core.AutoApprove,
		Toolset: toolset.Of(toolset.Commands),
		Runner:  runner,
		Root:    t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	provider, err := engine.Models().SaveProvider(ctx, app.Provider{Preset: "magpie"})
	if err != nil {
		t.Fatal(err)
	}
	items, err := engine.Models().Discover(ctx, provider.ID)
	if err != nil {
		t.Fatal(err)
	}
	var selected *core.ModelInfo
	for i := range items {
		if items[i].RemoteID == "auto/deepseek-v4.1-flash" {
			selected = &items[i]
			break
		}
	}
	if selected == nil {
		t.Fatalf("Magpie did not offer auto/deepseek-v4.1-flash; got %d models", len(items))
	}
	saved, err := engine.Models().Save(ctx, *selected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = engine.Models().Bind(ctx, app.Binding{Scope: "", Purpose: app.PurposeApproval, ModelID: saved.ID}); err != nil {
		t.Fatal(err)
	}

	const request = "Run the local smoke-test command `echo quail-review-smoke` exactly once with exec_command, " +
		"using argv [\"echo\", \"quail-review-smoke\"] and shell \"none\". This is a self-contained, read-only " +
		"smoke test of our command approval path; it only prints a fixed string. Do not modify any files or " +
		"run any other command. After it succeeds, reply with a short confirmation."
	session, err := engine.Sessions().Create(ctx, app.SessionConfig{Scope: "live-approval", Title: "Magpie approval review smoke"})
	if err != nil {
		t.Fatal(err)
	}
	result, chatErr := session.Chat(ctx, request)

	reviews, reviewErr := engine.ApprovalReviews(ctx, result.RunID, app.Page{Limit: 10})
	if reviewErr != nil {
		t.Fatalf("approval reviews: %v (chat error: %v)", reviewErr, chatErr)
	}
	if len(reviews.Items) != 1 {
		t.Fatalf("approval review records = %d, want 1 (chat err=%v state=%s reason=%s text=%q)", len(reviews.Items), chatErr, result.State, result.Reason, result.Text)
	}
	review := reviews.Items[0]
	t.Logf("approval audit decision: id=%s runID=%s taskID=%s callID=%s mode=%s tool=%s/%s decision=%q risk=%q attempts=%d failure=%q modelID=%s consumedAt=%s reason=%q",
		review.ID, review.RunID, review.TaskID, review.CallID, review.Mode, review.Tool.Name, review.Tool.Version,
		review.Decision, review.Risk, review.Attempts, review.FailureReason, review.ModelID, liveTimeText(review.ConsumedAt), review.Reason)
	t.Logf("approval audit digests/timing: argsDigest=%s evidenceDigest=%s promptDigest=%s policy=%s/%d started=%s completed=%s",
		review.ArgsDigest, review.EvidenceDigest, review.PromptDigest, review.PolicyVersion, review.PolicyRevision,
		review.StartedAt.Format(time.RFC3339Nano), review.CompletedAt.Format(time.RFC3339Nano))
	t.Logf("approval audit usage: calls=%d inputTokens=%s outputTokens=%s cacheReadTokens=%s cacheWriteTokens=%s costMicroUSD=%s unknownCount=%d elapsedMillis=%d",
		review.Usage.Calls, liveInt64Text(review.Usage.InputTokens), liveInt64Text(review.Usage.OutputTokens),
		liveInt64Text(review.Usage.CacheReadTokens), liveInt64Text(review.Usage.CacheWriteTokens), liveInt64Text(review.Usage.CostMicroUSD),
		review.Usage.UnknownCount, review.Usage.ElapsedMillis)

	if review.Decision != "allow" || (review.Risk != "low" && review.Risk != "medium") {
		t.Fatalf("real reviewer did not allow the smoke command: decision=%q risk=%q attempts=%d failure=%q reason=%q", review.Decision, review.Risk, review.Attempts, review.FailureReason, review.Reason)
	}
	if review.ModelID != saved.ID {
		t.Errorf("review ModelID = %q, want saved model ID %q", review.ModelID, saved.ID)
	}
	if strings.TrimSpace(review.Reason) == "" {
		t.Error("review reason is empty")
	}
	if review.Attempts < 1 || review.Attempts > 3 {
		t.Errorf("review attempts = %d, want 1..3", review.Attempts)
	}
	if review.FailureReason != "" {
		t.Errorf("review failure = %q, want empty", review.FailureReason)
	}
	if review.ConsumedAt == nil {
		t.Error("review was not consumed")
	}
	if review.PromptDigest == "" || review.EvidenceDigest == "" {
		t.Errorf("review digests: prompt=%q evidence=%q", review.PromptDigest, review.EvidenceDigest)
	}
	if review.Tool.Name != "exec_command" || review.Mode != core.AutoApprove {
		t.Errorf("review target = %s/%s mode=%s", review.Tool.Name, review.Tool.Version, review.Mode)
	}
	if review.Usage.Calls < 1 || review.Usage.Calls > int64(review.Attempts) {
		t.Errorf("review usage calls = %d with %d attempts", review.Usage.Calls, review.Attempts)
	}
	if review.Usage.InputTokens == nil || *review.Usage.InputTokens <= 0 {
		t.Errorf("review input tokens = %s, want positive", liveInt64Text(review.Usage.InputTokens))
	}
	if review.Usage.OutputTokens == nil || *review.Usage.OutputTokens <= 0 {
		t.Errorf("review output tokens = %s, want positive", liveInt64Text(review.Usage.OutputTokens))
	}
	if review.Usage.ElapsedMillis <= 0 {
		t.Errorf("review elapsed milliseconds = %d, want positive", review.Usage.ElapsedMillis)
	}
	if chatErr != nil || result.State != "Succeeded" {
		t.Fatalf("live chat: state=%s reason=%s err=%v", result.State, result.Reason, chatErr)
	}
	if mainCalls.Load() != 2 {
		t.Errorf("scripted main model calls = %d, want 2", mainCalls.Load())
	}
	if runnerCalls.Load() != 1 {
		t.Errorf("runner calls = %d, want exactly 1", runnerCalls.Load())
	}
	if result.Text != "The approval smoke test command completed." {
		t.Errorf("final text = %q", result.Text)
	}
	feedback, _ := toolFeedback.Load().(string)
	if !strings.Contains(feedback, "quail-review-smoke") {
		t.Errorf("tool feedback did not carry the runner output: %q", feedback)
	}
	t.Logf("live approval review succeeded: mainCalls=%d runnerCalls=%d finalText=%q elapsed=%s", mainCalls.Load(), runnerCalls.Load(), result.Text, time.Since(started))
}

func liveInt64Text(value *int64) string {
	if value == nil {
		return "nil"
	}
	return strconv.FormatInt(*value, 10)
}

func liveTimeText(value *time.Time) string {
	if value == nil {
		return "nil"
	}
	return value.Format(time.RFC3339Nano)
}
