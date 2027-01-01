package desktop

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// The page is opened at index.html#rollback-conflict/<token> and talks back to
// the same loopback listener under this path. The token is the only capability:
// it is never logged, echoed, stored or put into an error message.
const conflictPath = "/rollback-conflict/"
const conflictFragment = "#rollback-conflict/"

// conflictWindow bounds how long one window waits for a human choice. A closed
// window never answers at all, so only this bound ends it, and it fails safe.
var conflictWindow = 60 * time.Second

// conflictOK is the complete, constant receipt of a recorded decision.
var conflictOK = []byte(`{"ok":true}`)

// conflictFile is one path the page must show, and why an automatic rollback
// cannot decide it silently.
type conflictFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// conflictPayload is all the page is told. Title is optional in the page
// contract and stays empty here so the page owns its own wording; the payload
// never carries the capability or any engine-internal identifier.
type conflictPayload struct {
	Title string         `json:"title,omitempty"`
	Files []conflictFile `json:"files"`
}

// RollbackWithConflicts rolls back through App and, only when App detects a
// conflict, asks one human in one protected window with exactly two choices:
// let App handle the conflict automatically, or cancel the rollback. Closing
// the window, letting it expire or losing the host context answers nothing and
// writes nothing back. model is only used by App for conflicts the human
// accepted. assets and open have the same trust requirements as
// ReviewWorkspaceCommand.
func RollbackWithConflicts(ctx context.Context, e *app.Engine, req app.RollbackRequest, model core.LanguageModel, assets fs.FS, open func(string) error) (app.RollbackResult, error) {
	if e == nil || assets == nil || open == nil {
		return app.RollbackResult{}, core.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return app.RollbackResult{}, err
	}
	return e.Rollback(ctx, req, conflictChooser(ctx, assets, open), model)
}

// conflictChooser returns the single decision point of one rollback. A window
// opens only for a detected conflict and at most once, so a human choice can
// take effect once; anything else answers "cancel" without writing back.
func conflictChooser(ctx context.Context, assets fs.FS, open func(string) error) app.ConflictDecision {
	var asked atomic.Bool
	return func(call context.Context, conflicts []app.RollbackConflict) (bool, error) {
		if len(conflicts) == 0 {
			// Nothing detected means nothing to ask. Never write back unasked.
			return false, nil
		}
		if !asked.CompareAndSwap(false, true) {
			return false, nil
		}
		// The window must not outlive either the rollback or this host call.
		dctx, cancel := context.WithCancel(ctx)
		defer cancel()
		if call != nil {
			stop := context.AfterFunc(call, cancel)
			defer stop()
		}
		payload := conflictPayload{Files: make([]conflictFile, 0, len(conflicts))}
		for _, c := range conflicts {
			payload.Files = append(payload.Files, conflictFile{Path: c.Path, Reason: c.Reason})
		}
		return serveConflict(dctx, payload, assets, open)
	}
}

// serveConflict serves one window and returns the choice it recorded. It
// returns false with an error whenever no choice was recorded in time.
func serveConflict(ctx context.Context, payload conflictPayload, assets fs.FS, open func(string) error) (bool, error) {
	if open == nil || assets == nil {
		return false, core.ErrInvalid
	}
	if len(payload.Files) == 0 {
		return false, core.ErrInvalid
	}
	for _, file := range payload.Files {
		if file.Path == "" {
			return false, core.ErrInvalid
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	view, err := json.Marshal(payload)
	if err != nil {
		return false, core.ErrInvalid
	}
	d := &conflictDialog{ctx: ctx, view: view, token: rand.Text(), files: make(map[string][]byte), done: make(chan bool, 1)}
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return false, fmt.Errorf("desktop: cannot load %s", name)
		}
		d.files["/"+name] = data
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return false, errors.New("desktop: cannot listen")
	}
	d.host = listener.Addr().String()
	deadline := time.Now().Add(conflictWindow)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	server := &http.Server{Handler: d, ReadTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = server.Serve(listener) }()
	stop := context.AfterFunc(ctx, func() { server.Close() })
	// Expiry ends an open window only. A recorded choice is already flushed and
	// is reported to App, which then decides under the original host context.
	expiry := time.AfterFunc(time.Until(deadline), func() {
		if !d.claimed.Load() {
			server.Close()
		}
	})
	defer func() {
		expiry.Stop()
		stop()
		server.Close()
		<-stopped
	}()
	if err := open("http://" + d.host + "/index.html" + conflictFragment + d.token); err != nil && d.claimed.CompareAndSwap(false, true) {
		return false, errors.New("desktop: failed to open conflict window")
	}
	select {
	case auto := <-d.done:
		return auto, nil
	case <-stopped:
		// A choice may already be recorded; its response is still being flushed.
		if d.claimed.Load() {
			return <-d.done, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !time.Now().Before(deadline) {
			return false, context.DeadlineExceeded
		}
		return false, errors.New("desktop: conflict listener stopped")
	}
}

// conflictDialog is one window: it serves the page, hands out the conflict
// view once and accepts exactly one decision.
type conflictDialog struct {
	ctx     context.Context
	view    []byte
	host    string
	token   string
	files   map[string][]byte
	claimed atomic.Bool
	done    chan bool
}

func (d *conflictDialog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src data:; font-src data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	origins := r.Header.Values("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Host != d.host || r.RequestURI != r.URL.Path || (site != "" && site != "none" && site != "same-origin") ||
		((len(origins) > 0 || r.Method == http.MethodPost) && (len(origins) != 1 || origins[0] != "http://"+d.host)) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if d.ctx.Err() != nil || d.claimed.Load() {
		w.WriteHeader(http.StatusGone)
		return
	}
	if !strings.HasPrefix(r.URL.Path, conflictPath) {
		data, ok := d.files[r.URL.Path]
		if !ok || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/index.html":
			h.Set("Content-Type", "text/html; charset=utf-8")
		case "/app.css":
			h.Set("Content-Type", "text/css; charset=utf-8")
		case "/app.js":
			h.Set("Content-Type", "text/javascript; charset=utf-8")
		}
		w.Write(data)
		return
	}
	// The capability is the only path segment. A wrong one is refused the same
	// way whether or not this dialog exists.
	if subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(r.URL.Path, conflictPath)), []byte(d.token)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h.Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		h.Set("Content-Length", fmt.Sprint(len(d.view)))
		w.Write(d.view)
		http.NewResponseController(w).Flush()
	case http.MethodPost:
		if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Content-Encoding") != "" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		auto, ok := conflictChoice(http.MaxBytesReader(w, r.Body, 1024))
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Exactly one decision is recorded, and only while the window is live.
		if !d.claimed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		decision := false
		defer func() { d.done <- decision }()
		if d.ctx.Err() != nil {
			h.Set("Content-Length", "0")
			w.WriteHeader(http.StatusConflict)
			http.NewResponseController(w).Flush()
			return
		}
		decision = auto
		// Flush a complete, length-delimited receipt before the listener closes.
		h.Set("Content-Length", fmt.Sprint(len(conflictOK)))
		w.Write(conflictOK)
		http.NewResponseController(w).Flush()
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// conflictChoice decodes {"decision":"auto"|"cancel"} exactly: one known key,
// once, nothing else. Struct decoding would accept duplicate keys and
// case-insensitive matches, which a decision must never allow.
func conflictChoice(body io.Reader) (bool, bool) {
	d := json.NewDecoder(body)
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return false, false
	}
	var value string
	seen := false
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || name != "decision" || seen || d.Decode(&value) != nil {
			return false, false
		}
		seen = true
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') || !seen || d.Decode(new(any)) != io.EOF {
		return false, false
	}
	switch value {
	case "auto":
		return true, true
	case "cancel":
		return false, true
	}
	return false, false
}
