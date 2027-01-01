package asr

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range List() {
		if d.ID == "" || d.Name == "" || d.Description == "" || d.MaxSeconds <= 0 || seen[d.ID] || Lookup(d.ID).Descriptor() != d {
			t.Fatalf("bad adapter registration: %+v", d)
		}
		seen[d.ID] = true
	}
	if !seen["deepseek"] || Lookup("") != nil || Lookup("openai-compatible") != nil {
		t.Fatal("unexpected recognition adapters")
	}
}

func TestDeepSeekContract(t *testing.T) {
	adapter := Lookup("deepseek")
	if adapter.Descriptor().MaxSeconds != 120 {
		t.Fatal("unexpected duration limit")
	}
	wav := []byte("test recording")
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != "https://api.deepseek.com/v1/tools/asr" || r.Header.Get("Authorization") != "Bearer offline-probe" {
			t.Fatal("unexpected method, endpoint or authorization")
		}
		if err := r.ParseMultipartForm(1024); err != nil {
			t.Fatal(err)
		}
		if len(r.MultipartForm.Value) != 0 || len(r.MultipartForm.File) != 1 || len(r.MultipartForm.File["file"]) != 1 {
			t.Fatal("expected one file field and no model or language parameters")
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(data, wav) || h.Filename != "recording.wav" || h.Header.Get("Content-Type") != "audio/wav" {
			t.Fatal("incorrect recording")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"原文。","duration_ms":1600,"request_id":"offline"}`))}, nil
	})}
	if text, err := adapter.Transcribe(t.Context(), client, "offline-probe", wav); err != nil || text != "原文。" {
		t.Fatalf("transcription failed: %v", err)
	}
}

func TestDeepSeekFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{401, `{"text":"private"}`, ErrAuth}, {429, "", ErrBusy}, {504, "", context.DeadlineExceeded},
		{400, "provider diagnostic", ErrService}, {200, `{"error":{"message":"bad"},"text":"error"}`, ErrService},
		{200, `{"text":"test\u002dcredential"}`, ErrService}, {200, `{"text":"https://api.deepseek.com"}`, ErrService},
		{200, `{"text":"ok"} trailing`, ErrService}, {200, `{}`, ErrService},
		{200, `{"text":"` + strings.Repeat("x", 256<<10) + `"}`, ErrService},
	} {
		client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		if text, err := Lookup("deepseek").Transcribe(t.Context(), client, "test-credential", []byte{1}); text != "" || !errors.Is(err, tc.want) {
			t.Errorf("status %d: %v, want %v and no text", tc.status, err, tc.want)
		}
	}
}
