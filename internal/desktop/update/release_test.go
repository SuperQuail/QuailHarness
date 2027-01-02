package update

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func releaseAssets(tag string, size, manifest int64) []asset {
	base := downloadURL + tag + "/"
	return []asset{
		{Name: installerName, URL: base + installerName, Size: size},
		{Name: checksumsName, URL: base + checksumsName, Size: manifest},
	}
}

func metadata(tag string, assets []asset) []byte {
	data, _ := json.Marshal(map[string]any{"tag_name": tag, "assets": assets})
	return data
}

func TestVersionAndChannel(t *testing.T) {
	for _, tc := range []struct {
		current, next  string
		newer, invalid bool
	}{
		{"0.2.0", "v0.10.0", true, false}, {"v1.10.0", "v1.9.99", false, false},
		{"1.2.3-rc.10", "v1.2.3", true, false}, {"v1.2.3+local", "v1.2.3+new", false, false},
		{"1.2.3", "v1.2.3", false, false}, {"1.2.3", "v2.0.0-beta.1", false, false},
		{"dev", "v1.0.0", false, true}, {"0.1.0", "v2.0", false, true},
		{"0.1.0", "v2.00.0", false, true}, {"1.0.0", "v2.0.0/../foo", false, true},
	} {
		r, err := parseRelease(metadata(tc.next, releaseAssets(tc.next, 5, 10)), tc.current)
		if (err != nil) != tc.invalid || (r != nil) != tc.newer {
			t.Fatalf("%s -> %s: release=%v err=%v", tc.current, tc.next, r, err)
		}
	}
	for _, flag := range []string{"draft", "prerelease"} {
		r, err := parseRelease([]byte(`{"tag_name":"v2.0.0","`+flag+`":true}`), "1.0.0")
		if err != nil || r != nil {
			t.Fatal("non-public release offered", flag)
		}
	}
}

func TestReleaseAssets(t *testing.T) {
	const tag = "v1.0.0"
	valid := releaseAssets(tag, 100, 10)
	for _, assets := range [][]asset{
		nil, valid[:1], valid[1:], append(valid, valid[1]),
		releaseAssets(tag, 0, 10), releaseAssets(tag, 20, maxChecksums+1),
		releaseAssets(tag, maxInstaller+1, 100), releaseAssets("v1.0.1", 20, 20),
		{{Name: installerName, URL: "https://example.invalid/setup.exe", Size: 1}, valid[1]},
	} {
		if r, err := parseRelease(metadata(tag, assets), "0.1.0"); err == nil || r != nil {
			t.Fatal("invalid assets accepted", assets)
		}
	}
	for url, ok := range map[string]bool{
		"https://release-assets.githubusercontent.com/file?auth=abc": true,
		"http://github.com/a": false, "https://github.com.example.org": false,
		"https://user@github.com/a": false, "https://github.com:1234/file": false,
	} {
		request, _ := http.NewRequest("GET", url, nil)
		if (githubRedirect(request, nil) == nil) != ok {
			t.Error("unexpected redirect decision", url)
		}
	}
}

func TestChecksums(t *testing.T) {
	sum := strings.Repeat("Ab", 32)
	line := sum + "  " + installerName
	for _, valid := range []string{line + "\n", sum + " *" + installerName + "\r\n", sum + "  another.zip\n" + line} {
		got, err := checksum([]byte(valid))
		if err != nil || got != strings.ToLower(sum) {
			t.Fatal(got, err)
		}
	}
	for _, invalid := range []string{"", line + "\n" + line, line + ".old", line[1:], "z" + line[1:], sum + "  ../" + installerName, line + " extra"} {
		if _, err := checksum([]byte(invalid)); err == nil {
			t.Fatal("accepted invalid manifest", invalid)
		}
	}
}
