// Package workbench 管理同一可信宿主下的工作区登记和独立引擎。
package workbench

import (
	"context"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type Project struct {
	ID, Name, DefaultWorkspaceID string
	Version                      int64
}

type Node struct{ ID, Host string }

type Repository struct {
	ID, NodeID, Root    string
	ProjectID, Identity string
}

type Workspace struct {
	ID, ProjectID, RepositoryID, NodeID, Name, Root, Host, Identity string
	Version                                                         int64
}

type OpenInput struct {
	ProjectID, Name, Root, Host string
	// Access is the explicit directory grant for this SSH connection only.
	Access core.AccessMode
}

type Config struct {
	DataDir string
	Engine  app.Config
	// WindowsShell is consulted for new local script requests only.
	WindowsShell func() string
	// LocalPreferences supplies a detached in-memory snapshot per command.
	// Remote nodes never receive the host's paths, variables or cache.
	LocalPreferences func() local.Preferences
	// Remote 必须校验非空的旧 Identity，返回由 Manager 独占的连接。
	Remote func(context.Context, Workspace) (Remote, error)
	// ConnectionChanged is an invalidation. Read Connection for the current epoch.
	ConnectionChanged func(Workspace)
	// RequireTransport requires observable, guarded transports in the desktop host.
	RequireTransport bool
	// RemotePolicy binds the resolver and credentials to a single handshake.
	RemotePolicy func(Workspace, int64) SessionPolicy
}

type Remote interface {
	core.Runner
	Root() string
	Identity() string
	RepositoryID() string
	Close() error
	Reconnect(context.Context) error
}
