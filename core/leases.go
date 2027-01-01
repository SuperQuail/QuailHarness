package core

// WorkspaceRef identifies a workspace provisioned by the embedding host.
// No model-supplied filesystem path is accepted as proof of isolation.
type WorkspaceRef struct{ ID, Version, NodeID string }
