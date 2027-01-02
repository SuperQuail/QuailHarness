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
	"sync/atomic"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

const endpoint = "/_quail/approval"
const capability = "X-Quail-Approval"

type outcome struct {
	receipt app.Receipt
	err     error
}

type popup struct {
	ctx         context.Context
	engine      *app.Engine
	approval    app.Approval
	host, token string
	files       map[string][]byte
	claimed     atomic.Bool
	done        chan outcome
}

func serve(ctx context.Context, e *app.Engine, a app.Approval, assets fs.FS, open func(string) error) (app.Receipt, error) {
	p := &popup{ctx: ctx, engine: e, approval: a, token: rand.Text(), files: make(map[string][]byte), done: make(chan outcome, 1)}
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return app.Receipt{}, fmt.Errorf("desktop: cannot load %s", name)
		}
		p.files["/"+name] = data
	}
	if err := p.check(); err != nil {
		return app.Receipt{}, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return app.Receipt{}, errors.New("desktop: cannot listen")
	}
	p.host = listener.Addr().String()
	server := &http.Server{Handler: p, ReadTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = server.Serve(listener) }()
	stop := context.AfterFunc(ctx, func() { server.Close() })
	// Expiry limits the human decision only. Once claimed, App checks expiry
	// atomically and executes under the original host context.
	var expiry *time.Timer
	if !a.ExpiresAt.IsZero() {
		expiry = time.AfterFunc(time.Until(a.ExpiresAt), func() {
			if !p.claimed.Load() {
				server.Close()
			}
		})
	}
	defer func() {
		if expiry != nil {
			expiry.Stop()
		}
		stop()
		server.Close()
		<-stopped
	}()
	if err := open("http://" + p.host + "/index.html#qh-approval=" + p.token); err != nil && p.claimed.CompareAndSwap(false, true) {
		return app.Receipt{}, errors.New("desktop: failed to open approval")
	}
	select {
	case result := <-p.done:
		return result.receipt, result.err
	case <-stopped:
		// Resolve may already have committed before the runner observed cancellation.
		if p.claimed.Load() {
			result := <-p.done
			return result.receipt, result.err
		}
		if err := ctx.Err(); err != nil {
			return app.Receipt{}, err
		}
		if a.Expired(time.Now()) {
			return app.Receipt{}, context.DeadlineExceeded
		}
		return app.Receipt{}, errors.New("desktop: listener stopped")
	}
}

func (p *popup) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	if r.Host != p.host || r.RequestURI != r.URL.Path || (site != "" && site != "none" && site != "same-origin") ||
		((len(origins) > 0 || r.Method == http.MethodPost) && (len(origins) != 1 || origins[0] != "http://"+p.host)) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if p.ctx.Err() != nil || p.claimed.Load() {
		w.WriteHeader(http.StatusGone)
		return
	}
	if r.URL.Path != endpoint {
		data, ok := p.files[r.URL.Path]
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
	if len(r.Header.Values(capability)) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get(capability)), []byte(p.token)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h.Set("Content-Type", "application/json")
	a := p.approval
	switch r.Method {
	case http.MethodGet:
		if err := p.check(); err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		info := map[string]any{
			"id": a.ID, "version": a.Version, "root": a.Root, "command": a.Command, "risk": a.Risk,
			"applicant": a.Applicant, "expires_at": a.ExpiresAt.UTC().Format(time.RFC3339Nano),
			// A review escalation carries the tool name and the complete arguments
			// of the proposed call; root and command may both be empty for other tools.
			"review_id": a.ReviewID, "arguments": a.Arguments, "purpose": a.Purpose,
		}
		if a.ExternalRead {
			info["external_read"] = a.Paths[0]
		}
		json.NewEncoder(w).Encode(info)
	case http.MethodPost:
		if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Content-Encoding") != "" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		choice, ok := decision(http.MaxBytesReader(w, r.Body, 1024), a)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !p.claimed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		var result outcome
		defer func() { p.done <- result }()
		result.err = p.check()
		if result.err == nil {
			key := fmt.Sprintf("desktop/%s/%d/%s", a.ID, a.Version, rand.Text())
			result.receipt, result.err = p.engine.Approvals().Resolve(p.ctx, app.Resolution{ApprovalID: a.ID, Choice: choice}, app.Expect(a.Version), app.Key(key))
		}
		// A committed decision survives a subsequent runner error.
		state := result.receipt.State
		// Flush a complete, length-delimited response before the listener closes.
		if state == "Approved" || state == "Denied" {
			body, _ := json.Marshal(map[string]string{"state": state})
			h.Set("Content-Length", fmt.Sprint(len(body)))
			w.Write(body)
		} else {
			h.Set("Content-Length", "0")
			w.WriteHeader(http.StatusConflict)
		}
		http.NewResponseController(w).Flush()
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (p *popup) check() error {
	a, err := pending(p.ctx, p.engine, p.approval.ID)
	if err != nil {
		return err
	}
	old := p.approval
	if !reviewable(a) || a.ExternalRead != old.ExternalRead || a.Version != old.Version || a.TargetHash != old.TargetHash || a.Command != old.Command || a.Root != old.Root || a.Risk != old.Risk || a.Applicant != old.Applicant ||
		a.ReviewID != old.ReviewID || a.Arguments != old.Arguments || a.Purpose != old.Purpose ||
		!a.ExpiresAt.Equal(old.ExpiresAt) || a.Expired(time.Now()) {
		return core.ErrConflict
	}
	return p.ctx.Err()
}

// Decode exact, case-sensitive keys once each. Struct decoding accepts duplicate
// keys and case-insensitive matches, both undesirable for a decision.
func decision(body io.Reader, a app.Approval) (core.Choice, bool) {
	d := json.NewDecoder(body)
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return "", false
	}
	var id string
	var version int64
	var choice core.Choice
	fields := map[string]any{"id": &id, "version": &version, "choice": &choice}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || d.Decode(fields[name]) != nil {
			return "", false
		}
		delete(fields, name)
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') || len(fields) != 0 || d.Decode(new(any)) != io.EOF {
		return "", false
	}
	return choice, id == a.ID && version == a.Version && (choice == core.AllowOnce || choice == core.Deny || a.ExternalRead && choice == core.AllowSessionRead)
}
