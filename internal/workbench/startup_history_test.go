package workbench

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

const startupMessageCount = 10000
const startupMessagePage = 100

type startupLine struct{ Role, Text, RunID, LineID string }

type startupHistoryPage struct {
	Latest     *bool
	LoadFailed bool
	Session    struct {
		ID, WorkspaceID string
		Verified        *bool
	}
	Messages []startupLine
	Previous string
}

// A fresh fixture and process, never a second request in the startup sample.
func TestWorkbenchStartupHistoryPages(t *testing.T) {
	s := startupCase{Workspaces: 1, Sessions: 1, Messages: startupMessageCount, AllMessages: true}
	root := t.TempDir()
	s.prepare(t, root, nil)
	exe, err := os.Executable()
	startupCheck(t, err)
	m := s.probe(t, exe, root)
	if m["count/history-requests"] != 100 || m["count/history-pages"] != 100 || m["count/unique-lines"] != 10000 || m["count/cursors"] != 99 {
		t.Fatalf("incomplete history: %v", m)
	}
	t.Logf("history-ms=%.3f requests=%.0f pages=%.0f cursors=%.0f unique-lines=%.0f", m["history"], m["count/history-requests"], m["count/history-pages"], m["count/cursors"], m["count/unique-lines"])
}

func (s startupCase) checkMessages(t *testing.T, call func(string, string) ([]byte, error), m map[string]float64) {
	t.Helper()
	if s.Messages != startupMessageCount {
		t.Fatalf("expected the fixed 10000-message transcript, got %d", s.Messages)
	}
	if s.Baseline {
		// The historical, unpaged e7e18bf API must still return every line.
		start := time.Now()
		body, err := call("messages", "")
		m["detail"] = float64(time.Since(start)) / float64(time.Millisecond)
		startupCheck(t, err)
		var p startupHistoryPage
		startupCheck(t, json.Unmarshal(body, &p))
		if p.LoadFailed || len(p.Messages) != s.Messages {
			t.Fatalf("unexpected legacy history: %d messages", len(p.Messages))
		}
		for i, line := range p.Messages {
			if line.Text != fmt.Sprintf("line %d", i) {
				t.Fatalf("wrong legacy message at %d", i)
			}
		}
		return
	}
	var pages [][]startupLine
	before := ""
	cursors := make(map[string]bool)
	start := time.Now()
	for {
		body, err := call("messages", before) // no explicit limit
		elapsed := time.Since(start)
		startupCheck(t, err)
		var page startupHistoryPage
		startupCheck(t, json.Unmarshal(body, &page))
		latest := len(pages) == 0
		if page.LoadFailed || page.Session.ID != "s00000" || page.Session.WorkspaceID != s.WorkspaceID ||
			page.Latest == nil || *page.Latest != latest || page.Session.Verified == nil || *page.Session.Verified != latest {
			t.Fatalf("incorrect scope, load state or authority on page %d", len(pages)+1)
		}
		pages = append(pages, page.Messages)
		remaining := s.Messages - len(pages)*startupMessagePage
		if remaining < 0 || len(page.Messages) != startupMessagePage || (page.Previous != "") != (remaining > 0) || cursors[page.Previous] {
			t.Fatalf("page %d: %d messages, missing, repeated or unexpected cursor", len(pages), len(page.Messages))
		}
		if !s.AllMessages {
			m["detail"] = float64(elapsed) / float64(time.Millisecond)
			break
		}
		if page.Previous == "" {
			m["history"] = float64(elapsed) / float64(time.Millisecond)
			break
		}
		before = page.Previous
		cursors[before] = true
	}
	// The host returns each individual page oldest first, pages newest first.
	// Reconstruct chronological order and verify the fixture independently of IDs.
	seen := make(map[string]bool)
	index := 9900
	if s.AllMessages {
		index = 0
	}
	for p := len(pages) - 1; p >= 0; p-- {
		for _, line := range pages[p] {
			if line.LineID == "" || seen[line.LineID] || line.Text != fmt.Sprintf("line %d", index) ||
				line.RunID != fmt.Sprintf("r%d", index/2) || line.Role != []string{"user", "assistant"}[index%2] {
				t.Fatalf("missing, reordered or repeated history at line %d", index)
			}
			seen[line.LineID] = true
			index++
		}
	}
	if index != s.Messages {
		t.Fatalf("history ended at %d, want %d", index, s.Messages)
	}
	if s.AllMessages {
		m["count/history-pages"] = float64(len(pages))
		m["count/cursors"] = float64(len(cursors))
		m["count/unique-lines"] = float64(len(seen))
	}
}
