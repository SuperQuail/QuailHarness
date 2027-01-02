package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/superquail/quailharness/core/prompt"
	"github.com/superquail/quailharness/core/toolset"
)

type ModelConfig struct {
	// ReasoningSummary marks models that support requesting visible reasoning.
	ReasoningSummary bool
	// ChatMaxTokens selects max_tokens on Chat Completions endpoints using it.
	ChatMaxTokens bool
	// ReasoningLevels contains only levels explicitly enabled for this model.
	ReasoningLevels                             []string
	ProviderID                                  string
	MaxOutputTokens, ContextWindow              int
	Protocol, RemoteID, Endpoint, CredentialRef string
	HTTPClient                                  *http.Client
	// DefaultHTTPTimeout marks the built-in total timeout on a provider client.
	// Explicit host timeouts remain in force even for reasoning streams.
	DefaultHTTPTimeout bool
	APIKey             string
	Vision             bool
}

type AgentConfig struct {
	Model                   LanguageModel
	Runner                  Runner
	Policy                  Authorizer
	Prompt                  *prompt.Builder
	Root                    string
	Mode                    AccessMode
	Toolset                 toolset.Set
	Tools                   *ToolRegistry
	MaxSteps, ContextWindow int
}

type Request struct {
	IncludeReasoningSummary bool `json:"includeReasoningSummary,omitempty"`
	// An empty effort leaves provider defaults unchanged.
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	protocol        *ProtocolState
	Instructions    []prompt.Block
	Messages        []Message
	Tools           []ToolDef
	continuation    *continuation
}

type Reply struct {
	// Provider-visible content only. Never replay this field as assistant text.
	ReasoningSummary          string `json:"reasoningSummary,omitempty"`
	ReasoningKind             string `json:"reasoningKind,omitempty"` // "thinking" or empty for summaries
	replay                    *ChatReplay
	protocol                  *ProtocolState
	RemoteRequestID           string
	Text, StopReason, ModelID string
	Parts                     []Part
	Calls                     []ProposedCall
	Usage                     Usage
	continuation              *continuation
}

type ProposedCall struct {
	CallID string
	Tool   ToolRef
	Args   json.RawMessage
}

type ToolOutput struct {
	CallID string
	Data   json.RawMessage
	Failed bool
}

type Delta struct {
	Kind, Text, CallID string
	ReasoningKind      string
	Index              int
}

type Handler func(context.Context, json.RawMessage) (json.RawMessage, error)

type Part struct {
	Kind, Text, Ref, CallID string
	Tool                    ToolRef
	Failed                  bool
}

type Message struct {
	replay                *ChatReplay
	ID, RunID, Role, Text string
	Seq                   int64
	Parts                 []Part
	ForkPoint             ForkPoint
}

type ForkPoint struct {
	SessionID, MessageID, CheckpointID string
	MessageVersion, EventSeq           int64
}

type ModelInfo struct {
	ID, ProviderID, RemoteID, Version string
	Capabilities                      []string
}

type Usage struct {
	CacheReadTokens, CacheWriteTokens       *int64
	InputTokens, OutputTokens, CostMicroUSD *int64
	Calls, ElapsedMillis, ReleasedMicroUSD  int64
	UnknownCount                            int
}

type ToolRef struct{ Name, Version string }

type ToolDef struct {
	Ref         ToolRef
	Description string
	Schema      json.RawMessage
	rules       *definitionRules // Process-local only. Restore from the trusted catalog by Ref.
}

type ToolCall struct {
	Tool     ToolRef
	Args     json.RawMessage
	Baseline string
}

type ToolResult struct {
	CallID, State, ApprovalID, ActionID string
	Data                                json.RawMessage
	Failure                             *Failure
}

type Failure struct {
	Code, Reason, Next string
	RetryAllowed       bool
	// ReasonCode identifies a public category without exposing raw diagnostics.
	ReasonCode string `json:",omitempty"`
}

type AccessMode string

type Choice string

const (
	ReadOnly         AccessMode = "read_only"
	WorkspaceWrite   AccessMode = "workspace_write"
	AutoApprove      AccessMode = "auto_approve"
	FullAccess       AccessMode = "full_access"
	Deny             Choice     = "deny"
	AllowSessionRead Choice     = "allow_session_read"
	AllowOnce        Choice     = "allow_once"
)

type Decision struct{ Verdict, Reason string }

// VerdictReview asks the host to run its approval reviewer before dispatch.
// It grants no permission by itself.
const VerdictReview = "review"

var (
	ErrBusy               = errors.New("core: busy")
	ErrNotFound           = errors.New("core: not found")
	ErrConflict           = errors.New("core: conflict")
	ErrVersionRequired    = errors.New("core: version required")
	ErrDenied             = errors.New("core: denied")
	ErrUnsupported        = errors.New("core: unsupported")
	ErrSandboxUnavailable = errors.New("core: sandbox unavailable")
	// ErrQueueTimeout is valid only when the runner confirms no process started.
	ErrQueueTimeout = errors.New("core: command timed out before launch")
	// ErrCheckpointTimeout confirms pre-launch snapshot preparation expired.
	ErrCheckpointTimeout = errors.New("core: checkpoint timed out before command launch")
	ErrCursorExpired     = errors.New("core: cursor expired")
	ErrLimit             = errors.New("core: limit")
	ErrInvalid           = errors.New("core: invalid")
	ErrContextOverflow   = errors.New("core: context overflow")
	ErrBudgetExceeded    = errors.New("core: budget exceeded")
	ErrApprovalRequired  = errors.New("core: approval required")
	ErrReviewRequired    = errors.New("core: review required")
	ErrOutcomeUnknown    = errors.New("core: outcome unknown; verify before proceeding, do not retry automatically")
)

type ToolContext struct {
	// AutomaticRead selects restricted workspace reads that did not undergo AI review.
	AutomaticRead bool `json:"-"`
	// WorkspaceEscalated is host proof of one-time approval for this command.
	WorkspaceEscalated         bool `json:"-"`
	CallID                     string
	AllowBackground            bool
	PublishOutput              func(name string, data []byte) (string, error) `json:"-"`
	Workspace                  WorkspaceRef
	LeaseID                    string
	LeaseEpoch                 int64
	ActionID                   string
	TaskID, RunID, Scope, Root string
	Mode                       AccessMode
	Call                       ToolCall
}

type Runner interface {
	Run(context.Context, ToolContext) (json.RawMessage, error)
}

// CommandTimeoutRunner can enforce timeout_ms from process start and bound
// pre-launch work independently. It must still honor the caller's context.
// Other runners receive a single deadline covering the entire dispatch.
type CommandTimeoutRunner interface {
	Runner
	ManagesCommandTimeout() bool
}

// CommandFailureClassifier can identify a failed command that definitely
// did not start. Return an empty string for any uncertain outcome. Standalone
// agents only recognize the public launch categories in commandFailureFeedback.
type CommandFailureClassifier interface {
	Runner
	CommandFailureCode(error) string
}

// WorkspaceCommandRunner enforces sandboxed execution unless the host has
// approved this exact foreground command. CheckWorkspaceCommand must be
// read-only and never launch a process. Allow means sandboxed, ask requires
// one-time human approval outside the sandbox, and deny forbids execution.
type WorkspaceCommandRunner interface {
	Runner
	CheckWorkspaceCommand(context.Context, ToolContext) (Decision, error)
}

func SupportsWorkspaceCommands(r Runner) bool {
	_, ok := r.(WorkspaceCommandRunner)
	return ok
}

type Authorizer interface {
	Authorize(context.Context, ToolContext) (Decision, error)
}
