//go:build ignore

// Build this single file from the repository root to use the exact App under
// test. The ordinary native-live module stays independent of App and SQLite.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func must(err error) {
	if err != nil {
		os.Exit(1) // Never surface an App error or the test directory.
	}
}

func seed(ctx context.Context, id string, history bool) {
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		return core.Reply{Text: "reply-" + r.Messages[len(r.Messages)-1].Text}, nil
	})
	e, err := app.Open(ctx, app.Config{DataDir: filepath.Join("state", "workspaces", id, "engine"), ModelID: "host", Model: model})
	must(err)
	for _, name := range []string{"history-A", "history-B"} {
		s, err := e.Sessions().Create(ctx, app.SessionConfig{Title: name, ID: name, Scope: id, Toolset: toolset.None()})
		must(err)
		if !history {
			break
		}
		for turn := 1; turn <= 5; turn++ {
			text := fmt.Sprintf("%s-%d", name, turn)
			result, err := s.Chat(ctx, text)
			must(err)
			if result.State != "Succeeded" || result.Text != "reply-"+text {
				os.Exit(2)
			}
		}
	}
	must(e.Close())
}

func main() {
	root, err := os.Getwd()
	must(err)
	if !strings.HasPrefix(filepath.Base(root), "qh-live-") || filepath.Base(filepath.Dir(root)) != "native-live" || os.Getenv("HOME") != root {
		os.Exit(3)
	}
	must(os.Mkdir("single", 0700))
	must(os.Mkdir("state/workspaces", 0700))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	seed(ctx, "w1", true)
	must(os.CopyFS("single", os.DirFS("state")))
	m, err := workbench.Open(ctx, workbench.Config{DataDir: filepath.Join(root, "state")})
	must(err)
	for i := 2; i <= 50; i++ {
		dir := filepath.Join(root, fmt.Sprintf("idle-%02d", i))
		must(os.Mkdir(dir, 0700))
		w, err := m.OpenWorkspace(ctx, workbench.OpenInput{Root: dir})
		must(err)
		seed(ctx, w.ID, false)
	}
	must(m.Close())
	// A Windows process can still hold a non-shareable directory handle
	// briefly after closing the catalog. Copy the closed fixture like single.
	must(os.CopyFS("fifty", os.DirFS("state")))
	must(os.RemoveAll("state"))
}
