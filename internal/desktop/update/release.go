// Package update checks the desktop's fixed GitHub release channel. Neither
// the webview nor a project supplies URLs, filenames or installer arguments.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"golang.org/x/mod/semver"
)

const (
	latestURL     = "https://api.github.com/repos/SuperQuail/QuailHarness/releases/latest"
	downloadURL   = "https://github.com/SuperQuail/QuailHarness/releases/download/"
	installerName = "QuailHarness-windows-amd64-setup.exe"
	checksumsName = "checksums.txt"
	maxMetadata   = 2 << 20
	maxChecksums  = 64 << 10
	maxInstaller  = 512 << 20
)

var errRelease = errors.New("invalid desktop release")

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type release struct {
	tag                  string
	installer, checksums asset
}

// x/mod also accepts v1 and v1.2. Only compare fully specified releases.
func version(s string) string {
	v := "v" + strings.TrimPrefix(s, "v")
	if !semver.IsValid(v) || semver.Canonical(v)+semver.Build(v) != v {
		return ""
	}
	return v
}

func parseRelease(data []byte, current string) (*release, error) {
	var meta struct {
		Tag        string  `json:"tag_name"`
		Draft      bool    `json:"draft"`
		Prerelease bool    `json:"prerelease"`
		Assets     []asset `json:"assets"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return nil, errRelease
	}
	running, next := version(current), version(meta.Tag)
	if running == "" || next == "" {
		return nil, errRelease
	}
	if meta.Draft || meta.Prerelease || semver.Prerelease(next) != "" || semver.Compare(next, running) <= 0 {
		return nil, nil
	}
	r := &release{tag: meta.Tag}
	for _, a := range meta.Assets {
		var dst *asset
		var limit int64
		switch a.Name {
		case installerName:
			dst, limit = &r.installer, maxInstaller
		case checksumsName:
			dst, limit = &r.checksums, maxChecksums
		default:
			continue
		}
		if dst.Name != "" || a.Size <= 0 || a.Size > limit || a.URL != downloadURL+meta.Tag+"/"+a.Name {
			return nil, errRelease
		}
		*dst = a
	}
	if r.installer.Name == "" || r.checksums.Name == "" {
		return nil, errRelease
	}
	return r, nil
}

// GitHub redirects public release assets to its HTTPS object storage.
func githubRedirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	if len(via) >= 5 || u.Scheme != "https" || u.User != nil || u.Port() != "" ||
		(u.Host != "github.com" && u.Host != "release-assets.githubusercontent.com" && u.Host != "objects.githubusercontent.com") {
		return errRelease
	}
	return nil
}

func (u *Updater) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "QuailHarness")
	if url == latestURL {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	res, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, errRelease
	}
	return res, nil
}

func (u *Updater) latest(ctx context.Context) (*release, error) {
	res, err := u.get(ctx, latestURL)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxMetadata+1))
	if err != nil || len(data) > maxMetadata {
		return nil, errRelease
	}
	return parseRelease(data, u.current)
}
