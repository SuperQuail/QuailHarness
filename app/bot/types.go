// Package bot manages one user's global conversation and independent workspace runs.
package bot

import (
	"context"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// Targets is an allowlist. Zero Mode permits read-only work.
type Target struct {
	ID, ProjectID, Name, Root, Host string
	Generation, Grant, ProjectName  string
	Mode                            core.AccessMode
	Budget                          app.Budget
	// Nil permits all Bot operations. Otherwise only listed actions are allowed.
	Actions []string
}
type Config struct {
	DataDir string
	Model   core.LanguageModel
	Targets func(context.Context) ([]Target, error)
	Engine  func(context.Context, string) (*app.Engine, error)
	// ReadRun is a display-only lookup that must not activate a workspace.
	// ErrNotFound denotes a confirmed deletion. Other errors are inconclusive.
	ReadRun func(context.Context, Item) (app.Run, error)
	// OnChange is called after a committed thread write, outside the DB
	// transaction. IDs are empty for thread-only changes. Do not block or
	// reenter the service, as it still owns the writer lease.
	OnChange    func(workspaceID, sessionID string)
	Principal   string
	MaxActive   int
	TotalBudget app.Budget
}
type Item struct {
	ID, WorkspaceID, SessionID, RunID, TaskID, Title, State, WaitReason, Owner string
	Version                                                                    int64
	SourceKey, ProjectID, Host, Generation, Grant                              string
	Mode                                                                       core.AccessMode
	Budget                                                                     app.Budget
	Number                                                                     int
}
type Request struct {
	Key, Text, WorkspaceID string
	Supplement             string `json:",omitempty"`
	Mode                   core.AccessMode
}
type Reply struct {
	ReasoningKind    string `json:"reasoningKind,omitempty"`
	ReasoningSummary string `json:"reasoningSummary,omitempty"`
	Text             string
	Items            []Item
	Choices          []string
	Delete           []DeleteScope
}
type DeleteScope struct {
	WorkspaceID, ProjectID string
	SessionIDs             []string
	FinishedOnly           bool
	Versions               map[string]int64
	Generation, Grant      string
}
type Control struct {
	Key, ItemID, Action, Text string
	Version                   int64
	RunID                     string
}
type Turn struct {
	Request Request
	Reply   Reply
	// A stopped turn retains only user input. It has no decision to deliver.
	Stopped bool `json:",omitempty"`
	// Byte offsets of separators inserted between successive appends.
	SupplementBreaks []int `json:",omitempty"`
}
