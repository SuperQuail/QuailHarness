// Package asr owns the speech recognition services available to the host.
package asr

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
)

// Descriptor is the public part of an adapter. The endpoint is used only to
// bind its credential locally and is never supplied by the window.
type Descriptor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MaxSeconds  int    `json:"maxSeconds"`
	Endpoint    string `json:"-"`
	// ProviderBase opts into sharing a credential with the same official API.
	ProviderBase string `json:"-"`
}

func (d Descriptor) SecretKey() string { return "asr:" + d.ID }

// Each adapter implements its own wire protocol. All receive the same local
// recording format, independent of the browser's MediaRecorder codec.
type Adapter interface {
	Descriptor() Descriptor
	Transcribe(context.Context, *http.Client, string, []byte) (string, error)
}

var adapters = []Adapter{deepSeek{}}

func List() []Descriptor {
	out := make([]Descriptor, 0, len(adapters))
	for _, adapter := range adapters {
		out = append(out, adapter.Descriptor())
	}
	return out
}

func Lookup(id string) Adapter {
	for _, adapter := range adapters {
		if adapter.Descriptor().ID == id {
			return adapter
		}
	}
	return nil
}

var (
	ErrRecording = errors.New("asr: invalid recording")
	ErrService   = errors.New("asr: service request failed")
	ErrAuth      = errors.New("asr: credential rejected")
	ErrBusy      = errors.New("asr: service busy")
)

// ValidRecording checks the exact PCM16 mono 16 kHz WAV emitted by the
// capture client. Count real samples, never a client-supplied duration.
func ValidRecording(wav []byte, maxSeconds int) bool {
	const bytesPerSecond = 16000 * 2
	le := binary.LittleEndian
	return len(wav) > 44 && len(wav)%2 == 0 && len(wav)-44 <= bytesPerSecond*maxSeconds &&
		string(wav[:4]) == "RIFF" && int(le.Uint32(wav[4:])) == len(wav)-8 &&
		string(wav[8:16]) == "WAVEfmt " && le.Uint32(wav[16:]) == 16 &&
		le.Uint16(wav[20:]) == 1 && le.Uint16(wav[22:]) == 1 &&
		le.Uint32(wav[24:]) == 16000 && le.Uint32(wav[28:]) == bytesPerSecond &&
		le.Uint16(wav[32:]) == 2 && le.Uint16(wav[34:]) == 16 &&
		string(wav[36:40]) == "data" && int(le.Uint32(wav[40:])) == len(wav)-44
}
