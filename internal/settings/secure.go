package settings

import (
	"encoding/json"
	"errors"
)

// secretEntry is one stored credential together with the binding it was saved
// for. The binding is what keeps a credential from following a provider to a
// different endpoint: a provider credential is only handed out for the exact
// protocol and URL it was saved with, and a Bot channel credential only for
// its own channel field.
type secretEntry struct {
	Preset   string `json:"preset,omitempty"`
	Value    string `json:"value"`
	Protocol string `json:"protocol,omitempty"`
	URL      string `json:"url,omitempty"`
	Channel  string `json:"channel,omitempty"`
	Field    string `json:"field,omitempty"`
}

// secretBox stores and returns the credential map of one data directory. The
// implementation decides how the credentials are protected; nothing in this
// package writes them in clear text.
type secretBox interface {
	load() (map[string]secretEntry, error)
	save(entries map[string]secretEntry) error
	// ephemeral reports whether stored credentials are lost when the process
	// exits, which is the case on platforms without a protected credential
	// store.
	ephemeral() bool
}

// secretPayload is the plaintext serialized before the platform protects it.
type secretPayload struct {
	Version int                    `json:"version"`
	Entries map[string]secretEntry `json:"entries"`
}

const secretPayloadVersion = 1

func encodeSecrets(entries map[string]secretEntry) ([]byte, error) {
	return json.Marshal(secretPayload{Version: secretPayloadVersion, Entries: entries})
}

// decodeSecrets parses a protected payload. Errors never repeat the plaintext
// or the decoder message, because either could carry credential bytes.
func decodeSecrets(plain []byte) (map[string]secretEntry, error) {
	var payload secretPayload
	if err := json.Unmarshal(plain, &payload); err != nil || payload.Version != secretPayloadVersion {
		return nil, errors.New("settings: credential store is not readable")
	}
	entries := make(map[string]secretEntry, len(payload.Entries))
	for key, entry := range payload.Entries {
		if key == "" || entry.Value == "" {
			continue
		}
		entries[key] = entry
	}
	return entries, nil
}

func cloneEntries(entries map[string]secretEntry) map[string]secretEntry {
	out := make(map[string]secretEntry, len(entries))
	for key, entry := range entries {
		out[key] = entry
	}
	return out
}
