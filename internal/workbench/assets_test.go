package workbench

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/internal/startuptrace"
)

// TestServeAssets serves an embedded build without touching the disk, so a host
// that ships its own React files never depends on a directory beside it.
func TestServeAssets(t *testing.T) {
	t.Setenv("QH_API_KEY", "")
	t.Setenv("QH_MODEL", "")
	assets := fstest.MapFS{
		"index.html": {Data: []byte("<html>embedded</html>")},
		"app.js":     {Data: []byte("console.log('embedded')")},
		"app.css":    {Data: []byte("body{color:red}")},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	o := Options{DataDir: t.TempDir(), Demo: true, Assets: assets, Dist: filepath.Join(t.TempDir(), "missing")}
	started := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, o, func(link string) error { started <- link; return nil }) }()
	var link string
	select {
	case err := <-done:
		t.Fatal(err)
	case link = <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	u.Fragment = ""
	client := &http.Client{Timeout: 15 * time.Second}
	index := "<html>embedded</html>"
	if startuptrace.Enabled() {
		index = `<html data-qh-startup-trace="1">embedded</html>`
	}
	for path, want := range map[string]string{"": index, "index.html": index, "app.js": "console.log('embedded')", "app.css": "body{color:red}"} {
		res, err := client.Get(u.String() + path)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || string(data) != want {
			t.Fatalf("%s: %d %q", path, res.StatusCode, data)
		}
	}
}

// TestServeAssetsRejectsEmpty refuses a build file the window cannot use.
func TestServeAssetsRejectsEmpty(t *testing.T) {
	assets := fstest.MapFS{
		"index.html": {Data: []byte("")},
		"app.js":     {Data: []byte("x")},
		"app.css":    {Data: []byte("x")},
	}
	err := serveAssets(t.Context(), assets, func(string) error { t.Fatal("launched with an empty build"); return nil }, nil)
	if err == nil {
		t.Fatal("empty asset accepted")
	}
	if !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("unexpected reason %v", err)
	}
}
