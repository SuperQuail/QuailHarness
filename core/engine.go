package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

type RunnerFunc func(context.Context, ToolContext) (json.RawMessage, error)

func (f RunnerFunc) Run(ctx context.Context, in ToolContext) (json.RawMessage, error) {
	return f(ctx, in)
}

type AuthorizeFunc func(context.Context, ToolContext) (Decision, error)

func (f AuthorizeFunc) Authorize(ctx context.Context, in ToolContext) (Decision, error) {
	return f(ctx, in)
}

func uid() string { var id [16]byte; _, _ = rand.Read(id[:]); return hex.EncodeToString(id[:]) }

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func raw(x any) json.RawMessage { b, _ := json.Marshal(x); return b }

func ValidMode(m AccessMode) bool {
	return m == ReadOnly || m == WorkspaceWrite || m == AutoApprove || m == FullAccess
}
