package app

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
	"github.com/superquail/quailharness/runner/local"
)

type Config struct {
	// The catalog pins the registration separately from the Runner's boot generation.
	RemoteWorkspaceID                            string
	RemoteWorkspaceVersion                       int64
	GitTools                                     bool
	InheritBaseline                              *local.BaselineOptions
	DataDir, ModelID                             string
	ContextWindow                                int // 模型上下文容量，零优先读取模型提供的值
	SQLiteReaders                                int // 本地 SQLite 读池上限，零使用默认值 4
	Model                                        core.LanguageModel
	Models                                       ModelResolver
	Credentials                                  CredentialProvider
	Store                                        Store
	History                                      HistoryStore
	SessionSource                                SessionSource
	Runner                                       core.Runner
	Policy                                       core.Authorizer
	Instructions                                 InstructionProvider
	Extensions                                   ExtensionSource
	MCPServers                                   []string
	Nodes                                        NodeConnector
	HTTPClient                                   *http.Client
	MaxSteps, MaxParallel, MaxChildren, MaxDepth int
	Root                                         string
	Mode                                         core.AccessMode
	Toolset                                      toolset.Set
	Tools                                        *core.ToolRegistry
	// SessionPolicy supersedes SessionDefaults for a policy-managed engine.
	SessionPolicy SessionPolicy
	// SessionDefaults returns the host settings that only shape a session
	// created later. The argument is the target scope. Create and
	// StartBotSession read it before their transaction, so an existing session
	// or a running task never sees a later change, and a Bot receipt is replayed
	// without reading it again. The returned Scope, ModelID, ReferenceMode, Mode, Toolset,
	// MainToolset and Delegates are adopted only where the caller left them
	// open, and are never widened above the engine mode. Nil keeps the previous
	// behavior. It is runtime wiring only and is never stored with a session.
	SessionDefaults func(context.Context, string) (SessionConfig, error)
	// ApprovalModelID supplies the global reviewer without a SessionPolicy.
	// When set it replaces the stored global binding, including when empty.
	// An explicit session override still wins. Only a model ID is returned.
	ApprovalModelID func() string
}

type Page struct {
	After string
	Limit int
}

type PageOf[T any] struct {
	Items []T
	Next  string
}

type Delegate struct {
	When                  string
	ProfileID             string // 引用已发布修订时，以下内联字段留空
	Name, ModelID, Prompt string
	ReasoningEffort       *string `json:"reasoningEffort,omitempty"` // nil inherits, empty uses the model default
	Mode                  core.AccessMode
	Toolset               toolset.Set
	Tools                 []core.ToolRef
}

type SessionConfig struct {
	ReasoningEffort           string `json:"reasoningEffort,omitempty"`
	ID, Title, Scope, ModelID string
	// ReferenceMode is the host's conversation context selection. It never
	// changes the storage scope or grants access to another transcript.
	ReferenceMode string
	// Mode is the requested ceiling for this session. An empty value inherits
	// the engine mode; a non-empty value never exceeds it and must be valid.
	Mode        core.AccessMode
	MainToolset toolset.Set
	Delegates   []Delegate // 额外角色，启用委派时 App 自动提供 default
	Prompt      TemplateRef
	Toolset     toolset.Set
	Budget      Budget
	Temporary   bool
}

type SessionInfo struct {
	HistoryOnly               bool      `json:"-"` // Derived from this engine's ability to continue the session. Independent of file permissions.
	ReasoningEffort           string    `json:"reasoningEffort,omitempty"`
	UpdatedAt                 time.Time // SQL 索引更新时间，内存或外部 Store 可为零
	ID, Scope, Title, ModelID string
	ApprovalModelID           string
	ReferenceMode             string
	AccessMode                core.AccessMode // Effective ceiling on Get and List.
	ContextTokens             int             `json:"-"` // Last measured input for ModelID, zero if unknown.
	Version                   int64
}

type Run struct {
	ID, SessionID, TaskID, State, WaitReason, ApprovalID string
	Version, Cursor                                      int64
	ChildConversation                                    bool `json:",omitempty"` // Only the child can dispatch. The main transcript remains unchanged.
}

type RunResult struct {
	Compaction                                         *core.ForkPoint   `json:",omitempty"`
	CompactionInfo                                     *CompactionResult `json:",omitempty"`
	RunID, State, WaitReason, Reason, ApprovalID, Text string
	Message                                            *core.Message
	Artifacts                                          []string
	Usage                                              core.Usage
}

// CompactionStarted is the Data payload of context.compaction.started. It is
// emitted in the transaction that first stores the summary plan, before the
// first summary call. Trigger is "auto" or "manual". Count is the transcript
// message count covered by the future handoff and Through the original prefix
// folded into its summary. Chunks is the number of summary calls still due;
// TotalChunks is how many the plan started with. TokensBefore is the
// core.EstimateContextTokens estimate of the message-only context view before
// compaction. No transcript or summary text is carried.
type CompactionStarted struct {
	Trigger      string `json:"trigger"`
	Count        int    `json:"count"`
	Through      int    `json:"through"`
	Chunks       int    `json:"chunks"`
	TotalChunks  int    `json:"totalChunks"`
	TokensBefore int    `json:"tokensBefore"`
}

// CompactionResult is the Data payload of context.compacted and the value of
// RunResult.CompactionInfo. Point is the same ForkPoint as
// RunResult.Compaction. Count and Through describe the covered message
// prefix. TokensBefore and TokensAfter are core.EstimateContextTokens
// estimates of the message-only context view before and after the handoff
// (manual compaction is not required to shrink it). Usage covers only the
// summary model calls that produced this handoff. Trigger is "auto" or
// "manual". No summary text is exposed.
type CompactionResult struct {
	Point        core.ForkPoint `json:"point"`
	ArchiveRef   string         `json:"archiveRef,omitempty"`
	Trigger      string         `json:"trigger"`
	Count        int            `json:"count"`
	Through      int            `json:"through"`
	TokensBefore int            `json:"tokensBefore"`
	TokensAfter  int            `json:"tokensAfter"`
	Usage        core.Usage     `json:"usage"`
}

// CompactionStopped is the Data payload of context.compaction.skipped and
// context.compaction.failed. Trigger is "auto" or "manual"; Stage is "plan",
// "summary" or "install"; Reason is one of "not_found", "invalid", "limit",
// "budget", "conflict", "cancelled", "timeout", "no_shrink", "archive" or
// "model". It
// never carries provider error text, transcript or summary content.
type CompactionStopped struct {
	Trigger string `json:"trigger"`
	Stage   string `json:"stage"`
	Reason  string `json:"reason"`
}

type Receipt struct {
	ID, State, Reason, CallID, ActionID string
	Version                             int64
}

type Event struct {
	Version                                                 int64 // Run control version at emission. Component versions belong to Data.
	ID, Kind, RunID, TaskID, InstanceID, ApprovalID, TurnID string
	Seq                                                     int64
	Persistent                                              bool
	Data                                                    json.RawMessage
}

type Provider struct{ ID, Name, Protocol, Endpoint, CredentialRef, Preset string }

type Binding struct{ Scope, Purpose, ModelID string }

// PurposeApproval is the model binding purpose reserved for the standalone AI
// approval reviewer. Approval resolution never falls back to a chat binding.
const PurposeApproval = "approval"

type ModelSwitch struct{ RunID, ModelID, Reason string }

type Template struct{ Name, Source string }

type TemplateRef struct{ ID, Version string }

type ContextReport struct {
	ID, TurnID, Hash, ModelID string
	Sections                  []prompt.SectionInfo
	Tools                     []core.ToolRef
	Tokens                    *int
	Prefix                    *RequestPrefixReport `json:",omitempty"`
}

type Checkpoint struct {
	ID, TaskID, TurnID, Digest string
	Cursor                     int64
}

type Budget struct{ MicroUSD, Tokens, Calls, Seconds int64 }

type Approval struct {
	ExternalRead bool
	// ReviewID links a human decision to the reviewer's request for confirmation.
	// Arguments is the complete tool input for that decision.
	ReviewID, Arguments                                          string
	Root                                                         string
	WorkspaceEscalation                                          bool
	ID, TaskID, CallID, Applicant, Purpose, TargetHash, Baseline string
	Command, Diff, Recipient, Risk, Alternative, NodeID          string
	Paths                                                        []string
	ExpiresAt                                                    time.Time
	MaxMicroUSD                                                  *int64
	Version                                                      int64
}

type Resolution struct {
	ApprovalID string
	Choice     core.Choice
	Reason     string
}

type NodeConfig struct{ Name, Endpoint, CredentialRef string }

type Node struct {
	ID, Name, State string
	Capabilities    []string
}

type Task struct {
	ID, RunID, ParentID, State, WaitReason, Note string
	Goal                                         string
	Criteria                                     []string
	Version                                      int64
	Dependencies, Evidence                       []string
}

type TaskSpec struct {
	ParentID, Goal         string
	Criteria, Dependencies []string
}

type Progress struct{ TaskID, Note string }

type Attempt struct {
	ID, TaskID, State string
	Number            int
}

type Profile struct {
	ID, Name, ModelID, Version string
	ReasoningEffort            *string `json:"reasoningEffort,omitempty"`
	Mode                       core.AccessMode
	Prompt                     TemplateRef
	Toolset                    toolset.Set
	Tools                      []core.ToolRef
}

type SpawnOptions struct {
	Workspace                                         core.WorkspaceRef `json:",omitzero"`
	ProfileID, Task, ModelID, Isolation, ReturnForm   string
	ArtifactRefs, Criteria, Constraints, Deliverables []string
	Files                                             []string `json:",omitempty"` // Relative path hints only. Never grant access.
	MaxSteps                                          int
	Budget                                            Budget
}

type Child struct {
	ID, TaskID, State, ModelID, ProfileVersion string
	Workspace                                  core.WorkspaceRef `json:",omitzero"`
	BaseCommit                                 string            `json:",omitempty"`
}

type ChildWatch struct {
	IDs   []string
	After int64
}

type Transfer struct{ TaskID, TargetID, PacketRef string }

type ChildReport struct {
	Conclusion                                                     string
	Evidence, Artifacts, Changes, Ran, NotRun, Questions, Blockers []string
}

type ChildResult struct {
	Workspace                                core.WorkspaceRef `json:",omitzero"`
	BaseCommit                               string            `json:",omitempty"`
	InstanceID, TaskID, State, ConfigVersion string
	// Reason is a verified public failure/stop code (never raw provider text).
	Reason string `json:",omitempty"`
	// Next tells the parent model what action is safe after Reason.
	Next     string `json:",omitempty"`
	Report   ChildReport
	Consumed core.Usage
}

type Memory struct{ ID, Scope, Text, Source string }

type Skill struct{ Name, Version, Description, Body string }

type Server struct{ ID, Name, State string }

type Artifact struct {
	ID, Digest, Ref string
	Version         int64
}

type ModelResolver interface {
	ResolveModel(context.Context, string) (core.LanguageModel, error)
}

type CredentialProvider interface {
	Credential(context.Context, string) (string, error)
}

type InstructionInput struct {
	SessionID, Scope, RunID, TaskID, Role, ModelID string
	Tools                                          []core.ToolRef
}

type InstructionProvider interface {
	Instructions(context.Context, InstructionInput) ([]prompt.Block, error)
}

type ExtensionSource interface {
	Skills(context.Context, string) ([]Skill, error)
	Servers(context.Context, string) ([]Server, error)
	Refresh(context.Context, string) (Server, error)
}

// HistoryStore is an optional external transcript. Append must be atomic and
// idempotent by message ID. The caller owns its retention and deletion policy.
type HistoryStore interface {
	Messages(ctx context.Context, sessionID string) ([]core.Message, error)
	Append(ctx context.Context, sessionID string, messages ...core.Message) error
}

// Store callbacks are isolated snapshots. Update commits only when fn returns nil.
type Store interface {
	View(context.Context, func(Reader) error) error
	Update(context.Context, func(Transaction) error) error
}

type Reader interface {
	Get(bucket, key string) ([]byte, error)
	List(bucket string) (map[string][]byte, error)
}

type Transaction interface {
	Reader
	Put(bucket, key string, data []byte) error
	Delete(bucket, key string) error
}

type SessionsService interface {
	Create(ctx context.Context, cfg SessionConfig, opts ...Option) (*Session, error)
	Get(ctx context.Context, id string) (*Session, error)
	List(ctx context.Context, scope string, page Page) (PageOf[SessionInfo], error)
	Delete(ctx context.Context, id string, opts ...Option) (Receipt, error)
}

// 运行与请求恢复
type RunsService interface {
	Status(ctx context.Context, id string) (Run, error)
	ByKey(ctx context.Context, key string) (Run, error)
	Result(ctx context.Context, id string) (RunResult, error)
	Wait(ctx context.Context, id string) (RunResult, error)
	Append(ctx context.Context, id string, text string, opts ...Option) (Receipt, error)
	Cancel(ctx context.Context, id string, reason string, opts ...Option) (Receipt, error)
}

// 订阅、补读与诊断
type EventsService interface {
	Subscribe(ctx context.Context, runID string, after int64) (*Subscription, error)
	Ack(ctx context.Context, runID string, seq int64) error
	Trace(ctx context.Context, runID string, page Page) (PageOf[Event], error)
}

// 供应商与模型路由
type ModelsService interface {
	Providers(ctx context.Context) ([]Provider, error)
	Catalog(ctx context.Context, providerID string) (ModelCatalog, error)
	SaveProvider(ctx context.Context, cfg Provider, opts ...Option) (Provider, error)
	Discover(ctx context.Context, providerID string) ([]core.ModelInfo, error)
	Save(ctx context.Context, model core.ModelInfo, opts ...Option) (core.ModelInfo, error)
	Get(ctx context.Context, id string) (core.ModelInfo, error)
	Bind(ctx context.Context, binding Binding, opts ...Option) (Receipt, error)
	Switch(ctx context.Context, req ModelSwitch, opts ...Option) (Receipt, error)
}

// 模板、上下文与检查点
type ContextService interface {
	SaveTemplate(ctx context.Context, template Template, opts ...Option) (TemplateRef, error)
	Preview(ctx context.Context, taskID string) (ContextReport, error)
	Snapshot(ctx context.Context, turnID string) (ContextReport, error)
	Summary(ctx context.Context, sessionID string) (core.Compaction, error)
	Compact(ctx context.Context, sessionID string, opts ...Option) (core.ForkPoint, error)
	Checkpoint(ctx context.Context, taskID string) (Checkpoint, error)
}

// 预算与计费
type UsageService interface {
	SetBudget(ctx context.Context, runID string, limits Budget, opts ...Option) (Receipt, error)
	Summary(ctx context.Context, runID string) (core.Usage, error)
}

// 工具目录与执行
type ToolsService interface {
	List(ctx context.Context, taskID string) ([]core.ToolDef, error)
	Search(ctx context.Context, taskID string, query string) ([]core.ToolDef, error)
	Load(ctx context.Context, taskID string, ref core.ToolRef, opts ...Option) (Receipt, error)
	Call(ctx context.Context, taskID string, call core.ToolCall, opts ...Option) (core.ToolResult, error)
	Result(ctx context.Context, callID string) (core.ToolResult, error)
}

// 权限与授权
type PolicyService interface {
	Check(ctx context.Context, taskID string, call core.ToolCall) (core.Decision, error)
	Set(ctx context.Context, scope string, mode core.AccessMode, opts ...Option) (Receipt, error)
	Revoke(ctx context.Context, grantID string, reason string, opts ...Option) (Receipt, error)
}

// 审批决定
type ApprovalsService interface {
	Pending(ctx context.Context, scope string) ([]Approval, error)
	Get(ctx context.Context, id string) (Approval, error)
	Resolve(ctx context.Context, input Resolution, opts ...Option) (Receipt, error)
}

// 副作用与对账
type ActionsService interface {
	Reconcile(ctx context.Context, actionID string) (Receipt, error)
}

// Runner 与节点
type NodesService interface {
	Connect(ctx context.Context, cfg NodeConfig, opts ...Option) (Node, error)
	List(ctx context.Context, page Page) (PageOf[Node], error)
	Disconnect(ctx context.Context, nodeID string, opts ...Option) (Receipt, error)
}

// 任务树与尝试
type TasksService interface {
	List(ctx context.Context, runID string) ([]Task, error)
	Get(ctx context.Context, taskID string) (Task, error)
	Create(ctx context.Context, input TaskSpec, opts ...Option) (Task, error)
	Update(ctx context.Context, input Progress, opts ...Option) (Task, error)
	Retry(ctx context.Context, taskID string, opts ...Option) (Attempt, error)
}

// 角色、派发、通信与回传
type AgentsService interface {
	SaveProfile(ctx context.Context, cfg Profile, opts ...Option) (Profile, error)
	Spawn(ctx context.Context, parentTaskID string, input SpawnOptions, opts ...Option) (Child, error)
	List(ctx context.Context, parentTaskID string) ([]Child, error)
	Send(ctx context.Context, instanceID string, text string, opts ...Option) (Receipt, error)
	WaitNext(ctx context.Context, selection ChildWatch) (Event, error)
	WaitAll(ctx context.Context, ids []string) ([]ChildResult, error)
	Interrupt(ctx context.Context, instanceID string, reason string, opts ...Option) (Receipt, error)
	SubmitResult(ctx context.Context, result ChildReport, opts ...Option) (Receipt, error)
	Result(ctx context.Context, instanceID string) (ChildResult, error)
	Handoff(ctx context.Context, input Transfer, opts ...Option) (Receipt, error)
	Accept(ctx context.Context, handoffID string, opts ...Option) (Receipt, error)
}

// 记忆与来源
type MemoryService interface {
	Save(ctx context.Context, item Memory, opts ...Option) (Memory, error)
	Search(ctx context.Context, scope string, query string) ([]Memory, error)
	Forget(ctx context.Context, id string, opts ...Option) (Receipt, error)
}

// 技能、MCP 与扩展
type ExtensionsService interface {
	Skills(ctx context.Context, taskID string) ([]Skill, error)
	LoadSkill(ctx context.Context, taskID string, name string, opts ...Option) (Skill, error)
	Servers(ctx context.Context, scope string) ([]Server, error)
	Refresh(ctx context.Context, serverID string, opts ...Option) (Receipt, error)
}

// 成果与证据
type ArtifactsService interface {
	Get(ctx context.Context, id string) (Artifact, error)
	Read(ctx context.Context, ref string) ([]byte, error)
}
