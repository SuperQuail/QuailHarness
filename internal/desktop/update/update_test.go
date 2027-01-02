package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCheckScheduleBackoffAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		calls := 0
		var phases []string
		u := New("1.0.0", func(s Status) { phases = append(phases, s.Phase) }, nil)
		u.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != latestURL || req.Header.Get("Authorization") != "" {
				t.Error("unexpected request")
			}
			calls++
			if calls < 3 {
				return nil, errors.New("offline")
			}
			tag := "v1.1.0"
			if calls == 4 {
				tag = "v1.0.0"
			}
			body := metadata(tag, releaseAssets(tag, 1, 1))
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
		})
		go u.Run(ctx)
		synctest.Wait()
		for i, interval := range []time.Duration{startupDelay, firstRetry, 2 * firstRetry, checkInterval} {
			time.Sleep(interval - time.Nanosecond)
			synctest.Wait()
			if calls != i {
				t.Fatalf("early check: %d at step %d", calls, i)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if calls != i+1 {
				t.Fatalf("late check: %d at step %d", calls, i)
			}
		}
		if len(phases) != 2 || phases[0] != "available" || phases[1] != "" || u.Download() == nil {
			t.Fatalf("unexpected offers: %v", phases)
		}
		stop()
		time.Sleep(2 * checkInterval)
		synctest.Wait()
		if calls != 4 {
			t.Fatal("checked after shutdown")
		}
	})
}

func TestDownloadProgressAndIntegrity(t *testing.T) {
	payload := bytes.Repeat([]byte("installer"), 50000)
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	manifest := digest + "  " + installerName + "\n"
	for _, failure := range []string{"", "hash", "truncated", "overflow", "missing", "manifest", "launch"} {
		t.Run("failure="+failure, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"TMP", "TEMP", "TMPDIR"} {
				t.Setenv(name, dir)
			}
			const tag = "v2.0.0"
			assets := releaseAssets(tag, int64(len(payload)), int64(len(manifest)))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch filepath.Base(r.URL.Path) {
				case "latest":
					w.Write(metadata(tag, assets))
				case checksumsName:
					if failure == "manifest" {
						io.WriteString(w, manifest[:len(manifest)-5])
					} else {
						io.WriteString(w, manifest)
					}
				case installerName:
					if failure == "missing" {
						http.Error(w, "private diagnostic", http.StatusNotFound)
						return
					}
					w.(http.Flusher).Flush() // chunked: trust neither length nor EOF alone
					switch failure {
					case "hash":
						w.Write(make([]byte, len(payload)))
					case "truncated":
						w.Write(payload[:len(payload)-1])
					case "overflow":
						w.Write(payload)
						w.Write([]byte("!"))
					default:
						w.Write(payload)
					}
				default:
					t.Error("unexpected asset request")
				}
			}))
			defer server.Close()
			base, _ := url.Parse(server.URL)
			var statuses []Status
			launched := false
			u := New("1.0.0", func(s Status) { statuses = append(statuses, s) }, func(_ context.Context, path, hash string) error {
				launched = true
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, payload) || hash != digest || filepath.Base(path) != installerName || filepath.Dir(filepath.Dir(path)) != dir {
					t.Fatal("unexpected handoff", path, err)
				}
				if failure == "launch" {
					return errors.New("failed to launch")
				}
				return nil
			})
			u.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
				local := req.Clone(req.Context())
				local.URL.Scheme, local.URL.Host = base.Scheme, base.Host
				return server.Client().Transport.RoundTrip(local)
			})
			offer, err := u.latest(t.Context())
			if err != nil || offer == nil {
				t.Fatal("no offer", err)
			}
			err = u.download(t.Context(), *offer)
			files, readErr := os.ReadDir(dir)
			if readErr != nil || (failure == "") != (err == nil) || launched != (failure == "" || failure == "launch") {
				t.Fatalf("launch=%v err=%v read=%v", launched, err, readErr)
			}
			if failure != "" {
				if len(files) != 0 {
					t.Fatal("failed download left staging files", files)
				}
				return
			}
			n := len(statuses)
			if n < 4 || statuses[0].Percent != 0 || statuses[n-2].Percent != 100 || statuses[n-1].Phase != "installing" {
				t.Fatalf("incomplete progress: %v", statuses)
			}
			for i, s := range statuses[:n-1] {
				if s.Phase != "downloading" || i > 0 && s.Percent <= statuses[i-1].Percent {
					t.Fatal(statuses)
				}
			}
		})
	}
}

func TestConcurrentClicksAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var phases []string
		u := New("1.0.0", func(s Status) { phases = append(phases, s.Phase) }, nil)
		downloads := 0
		allow := make(chan struct{})
		u.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() == latestURL {
				body := metadata("v2.0.0", releaseAssets("v2.0.0", 10, 10))
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
			}
			downloads++
			<-allow
			return nil, errors.New("private network error")
		})
		go u.Run(ctx)
		time.Sleep(startupDelay)
		synctest.Wait()
		for range 20 {
			go func() {
				if err := u.Download(); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		if downloads != 1 {
			t.Fatal("duplicate requests", downloads)
		}
		close(allow)
		synctest.Wait()
		if err := u.Download(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if downloads != 2 || strings.Join(phases, ",") != "available,downloading,retry,downloading,retry" {
			t.Fatal(downloads, phases)
		}
	})
}
