package workbench

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/internal/startuptrace"
)

type object = map[string]any
type target struct {
	WorkspaceID string `json:"workspaceID"`
	SessionID   string `json:"sessionID"`
}
type request struct {
	Op, ProjectID, WorkspaceID, SessionID, ItemID, RunID, TurnID, ApprovalID, JobID string
	TaskID                                                                          string
	Name, Root, Host, Title, Text, Key, Action, Path, Decision, Token               string
	Section, ProviderID, Protocol, URL, Preset                                      string
	ModelID, AdapterID, Permission, Mode                                            string
	Secret, ReasoningEffort                                                         *string
	Document                                                                        settings.Document
	Secrets                                                                         map[string]string
	Limit                                                                           int
	Before                                                                          string
	After, Version, SessionVersion                                                  int64
	Targets                                                                         []target
	Attachments                                                                     []uploadPart
	FileReferences                                                                  []fileReference
	MessageID                                                                       string
	PartIndex                                                                       *int
	RouteIDs                                                                        []string
	ConfigVersion, GrantRevision                                                    *int64
	Login                                                                           *sshLoginInput
	SSHLoginID                                                                      string
	ManualRunner                                                                    bool
}
type dispatch func(context.Context, request, func(object) error) (object, error)

func (q request) watchesRun() bool { return q.Op == "watch" || q.Op == "watchAgent" }

type endpoint struct {
	host, token string
	files       map[string][]byte
	call        dispatch
}

// serve reads the trusted build from a directory. The files are read once,
// before the window opens, and never fetched from the disk again.
func serve(ctx context.Context, dist string, launch func(string) error, call dispatch) error {
	root, err := os.OpenRoot(dist)
	if err != nil {
		return err
	}
	defer root.Close()
	return serveAssets(ctx, root.FS(), launch, call)
}

// serveAssets serves the three trusted assets from any file system the host
// vouches for, such as an embedded build.
func serveAssets(ctx context.Context, assets fs.FS, launch func(string) error, call dispatch) error {
	p := &endpoint{token: rand.Text(), files: map[string][]byte{}, call: call}
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			return core.ErrInvalid
		}
		if name == "index.html" && startuptrace.Enabled() {
			data = bytes.Replace(data, []byte("<html"), []byte(`<html data-qh-startup-trace="1"`), 1)
		}
		p.files["/"+name] = data
	}
	p.files["/"] = p.files["/index.html"]
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	p.host = l.Addr().String()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := http.Server{Handler: p, BaseContext: func(net.Listener) context.Context { return ctx }, ReadTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	defer func() { cancel(); _ = server.Shutdown(context.Background()) }()
	startuptrace.Mark("http_ready")
	if err := launch("http://" + p.host + "/#workbench/" + p.token); err != nil {
		return errors.New("无法启动浏览器")
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		return err
	}
}
func (p *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; media-src blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("Content-Type", "application/json")
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(object{"error": msg})
	}
	origins := r.Header.Values("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Host != p.host || r.RequestURI != r.URL.Path || r.URL.IsAbs() || (site != "" && site != "none" && site != "same-origin") || ((len(origins) > 0 || r.Method == "POST") && (len(origins) != 1 || origins[0] != "http://"+p.host)) {
		fail(403, "来源无效")
		return
	}
	if data, ok := p.files[r.URL.Path]; ok && r.Method == "GET" {
		typ := "text/html"
		switch r.URL.Path {
		case "/app.js":
			typ = "text/javascript"
		case "/app.css":
			typ = "text/css"
		}
		h.Set("Content-Type", typ+"; charset=utf-8")
		w.Write(data)
		return
	}
	if r.URL.Path != "/api/workbench" || r.Method != "POST" || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+p.token)) != 1 {
		fail(403, "未授权")
		return
	}
	if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || len(r.Header.Values("Content-Encoding")) != 0 {
		fail(415, "需要 JSON")
		return
	}
	if startuptrace.Enabled() {
		defer startuptrace.Start("request")()
		w = &traceWriter{ResponseWriter: w}
	}
	var q request
	// The zero cursor is legal. Keep absent and null distinct from zero.
	input := struct {
		*request
		After *int64
	}{request: &q}
	// An explicit upload can carry 4 MiB of binary data in base64. Keep the
	// original 1 MiB ceiling and narrow action fields for ordinary commands.
	body := &io.LimitedReader{R: r.Body, N: (7 << 20) + 1}
	if startuptrace.Enabled() {
		defer func() { startuptrace.Add("request_bytes", (7<<20)+1-body.N) }()
	}
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	decodeErr := d.Decode(&input)
	acceptsUploads := q.Op == "send" || q.Op == "runControl" && q.Action == "append"
	if decodeErr != nil || q.Op == "" || q.watchesRun() && input.After == nil || d.Decode(new(any)) != io.EOF || body.N <= 0 ||
		body.N <= 6<<20 && !(q.Op == "transcribe" || acceptsUploads && len(q.Attachments) != 0) ||
		!acceptsUploads && (q.Attachments != nil || q.FileReferences != nil) ||
		q.Login != nil && q.Op != "sshLogin" && q.Op != "reconnect" && !(q.Op == "open" && q.Host != "") ||
		q.SSHLoginID != "" && q.Op != "sshLogout" && q.Op != "reconnect" && !(q.Op == "open" && q.Host != "") ||
		q.ManualRunner && q.Op != "reconnect" && !(q.Op == "open" && q.Host != "") ||
		(q.Before != "" || q.Limit != 0) && q.Op != "workspaceSessions" && q.Op != "searchSessions" && q.Op != "botSnapshot" && q.Op != "messages" ||
		q.TaskID != "" && q.Op != "agentControl" && q.Op != "agentDetail" && q.Op != "watchAgent" ||
		q.Op != "messageImage" && (q.MessageID != "" || q.PartIndex != nil) ||
		q.Op != "sessionOptions" && (q.Mode != "" || q.ReasoningEffort != nil) ||
		q.Permission != "" && q.Op != "sessionOptions" && q.Op != "reconnect" && !(q.Op == "open" && q.Host != "") ||
		(q.RouteIDs != nil || q.ConfigVersion != nil || q.GrantRevision != nil) && q.Op != "sshAuthorize" ||
		q.ModelID != "" && q.Op != "sessionOptions" && q.Op != "memorySearch" && q.Op != "speak" ||
		q.AdapterID != "" && q.Op != "transcribe" && q.Op != "captureAudio" ||
		q.Op != "settingsDiscover" && q.Op != "settingsModelHints" && q.Op != "settingsSignIn" && q.Op != "settingsSignOut" && q.Preset != "" {
		fail(400, "请求无效或内容过大")
		return
	}
	if input.After != nil {
		q.After = *input.After
	}
	enc := json.NewEncoder(w)
	streamed := false
	emit := func(v object) error {
		streamed = true
		h.Set("Content-Type", "application/x-ndjson")
		ctl := http.NewResponseController(w)
		_ = ctl.SetWriteDeadline(time.Now().Add(10 * time.Second))
		defer ctl.SetWriteDeadline(time.Time{})
		if err := enc.Encode(v); err != nil {
			return err
		}
		return ctl.Flush()
	}
	result, err := p.call(r.Context(), q, emit)
	if streamed {
		if err != nil && r.Context().Err() == nil {
			message := "订阅中断，请从已提交游标重新连接"
			if q.Op == "botStream" {
				message = "Bot 回复中断，请检查会话记录后再试"
			}
			if q.Op == "captureAudio" {
				message = "录音中断，请检查麦克风"
			}
			_ = emit(object{"error": message})
		}
		return
	}
	if err != nil {
		status, message := reason(err)
		fail(status, message)
		return
	}
	if q.watchesRun() || q.Op == "watchState" || q.Op == "botStream" {
		h.Set("Content-Type", "application/x-ndjson")
		return
	}
	if result == nil {
		result = object{}
	}
	_ = enc.Encode(result)
}

// Preserve ResponseController's deadline and flush support for NDJSON streams.
type traceWriter struct{ http.ResponseWriter }

func (w *traceWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *traceWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	startuptrace.Add("response_bytes", int64(n))
	return n, err
}
