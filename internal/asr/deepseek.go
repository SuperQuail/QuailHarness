package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

type deepSeek struct{}

func (deepSeek) Descriptor() Descriptor {
	const base = "https://api.deepseek.com/v1"
	return Descriptor{
		ID: "deepseek", Name: "DeepSeek", Description: "云端语音识别，自动判断语言",
		Endpoint: base + "/tools/asr", ProviderBase: base, MaxSeconds: 120,
	}
}

// https://api-docs.deepseek.com/zh-cn/guides/asr/ accepts one file field.
func (d deepSeek) Transcribe(ctx context.Context, client *http.Client, key string, wav []byte) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="recording.wav"`},
		"Content-Type":        {"audio/wav"},
	})
	if err != nil {
		return "", ErrService
	}
	if _, err = file.Write(wav); err != nil || form.Close() != nil {
		return "", ErrService
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Descriptor().Endpoint, &body)
	if err != nil {
		return "", ErrService
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		return "", requestError(ctx, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", ErrAuth
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return "", ErrBusy
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "", context.DeadlineExceeded
	default:
		return "", ErrService
	}
	const limit = 256 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || ctx.Err() != nil {
		return "", requestError(ctx, err)
	}
	var reply struct {
		Text  *string          `json:"text"`
		Error *json.RawMessage `json:"error"`
	}
	// Only the text may leave the adapter. Some gateways echo request
	// diagnostics (including the authorization header) even on HTTP 200.
	if len(data) > limit || json.Unmarshal(data, &reply) != nil || reply.Error != nil || reply.Text == nil ||
		strings.Contains(*reply.Text, key) || strings.Contains(*reply.Text, req.URL.Host) {
		return "", ErrService
	}
	return *reply.Text, nil
}

func requestError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrService
}
