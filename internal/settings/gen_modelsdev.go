//go:build ignore

// Run with go generate ./internal/settings to replace the bundled seed.
// Normal builds are offline. Keep the v1 shape so the same parser handles
// both the seed and network responses.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	if err := generate(); err != nil {
		log.Fatal(err)
	}
}

const source = "https://models.dev/api.json"

// A previously downloaded public response can also be supplied on stdin.
func input() (io.ReadCloser, error) {
	if len(os.Args) == 2 && os.Args[1] == "-" {
		return os.Stdin, nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSHandshakeTimeout = 30 * time.Second
	client := &http.Client{Transport: transport, Timeout: 3 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequest(http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "QuailHarness")
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("catalog HTTP %d", res.StatusCode)
	}
	return res.Body, nil
}

func generate() error {
	const limit = 32 << 20
	body, err := input()
	if err != nil {
		return err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("catalog exceeds %d bytes", limit)
	}
	var providers map[string]struct {
		Models map[string]map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(data, &providers); err != nil {
		return err
	}
	count := 0
	for _, p := range providers {
		for _, model := range p.Models {
			for key := range model {
				switch key {
				case "canonical_model_id", "tool_call", "reasoning", "modalities", "limit", "reasoning_options":
				default:
					delete(model, key)
				}
			}
			count++
		}
	}
	if count == 0 || len(providers["deepseek"].Models) == 0 || len(providers["openai"].Models) == 0 {
		return fmt.Errorf("incomplete models.dev catalog")
	}
	license, err := os.ReadFile("models.dev.LICENSE")
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	zw.Comment = source + " (MIT, copyright 2025 models.dev)"
	// Carry the full notice with the data, including in a single-file EXE.
	license = bytes.ReplaceAll(license, []byte("\r\n"), []byte("\n"))
	zw.Extra = append([]byte{'M', 'D', byte(len(license)), byte(len(license) >> 8)}, license...)
	if err := json.NewEncoder(zw).Encode(providers); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	const out = "models.dev.json.gz"
	file, err := os.CreateTemp(".", out+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(buf.Bytes())
	if closeErr := file.Close(); closeErr != nil {
		return closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(file.Name(), out); err != nil {
		return err
	}
	fmt.Printf("%d providers, %d models, %d input bytes, %d embedded bytes\n", len(providers), count, len(data), buf.Len())
	return nil
}
