package update

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
)

const (
	startupDelay  = 10 * time.Second
	checkInterval = 6 * time.Hour
	firstRetry    = 5 * time.Minute
)

// Status is the entire webview projection. No HTTP or filesystem error crosses
// the bridge. The zero value removes the control.
type Status struct {
	Phase   string `json:"phase"`
	Version string `json:"version"`
	Percent int    `json:"percent"`
}

// Install takes ownership of the staging directory only on success.
type Install func(ctx context.Context, installer, sha256 string) error

type Updater struct {
	current string
	client  *http.Client
	notify  func(Status)
	install Install
	request chan release

	mu    sync.Mutex
	offer *release
	busy  bool
}

func New(current string, notify func(Status), install Install) *Updater {
	client := providerhttp.NewClient(15 * time.Minute)
	client.CheckRedirect = githubRedirect
	return &Updater{current: current, client: client, notify: notify, install: install, request: make(chan release, 1)}
}

// Download snapshots the offered release, even if a periodic check is already
// in flight. Only the worker can re-arm the button after an attempt.
func (u *Updater) Download() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.offer == nil {
		return errRelease
	}
	if !u.busy {
		u.busy = true
		u.request <- *u.offer
	}
	return nil
}

// Run serializes checks, downloads and status events for the desktop lifetime.
func (u *Updater) Run(ctx context.Context) {
	if version(u.current) == "" {
		return
	}
	timer := time.NewTimer(startupDelay)
	defer timer.Stop()
	retry := firstRetry
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			check, cancel := context.WithTimeout(ctx, 20*time.Second)
			r, err := u.latest(check)
			cancel()
			if err != nil {
				timer.Reset(retry)
				retry = min(2*retry, checkInterval)
			} else {
				retry = firstRetry
				timer.Reset(checkInterval)
			}
			// A deleted or unreachable release is no longer an actionable offer.
			u.mu.Lock()
			previous, busy := u.offer, u.busy
			if !busy {
				u.offer = r
			}
			u.mu.Unlock()
			if busy || ctx.Err() != nil {
				continue
			}
			if r == nil && previous != nil {
				u.notify(Status{})
			} else if r != nil && (previous == nil || *previous != *r) {
				u.notify(Status{Phase: "available", Version: r.tag})
			}
		case r := <-u.request:
			if u.download(ctx, r) == nil || ctx.Err() != nil {
				return
			}
			u.mu.Lock()
			u.busy = false
			u.mu.Unlock()
			u.notify(Status{Phase: "retry", Version: r.tag})
		}
	}
}
