package workbench

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/asr"
	"github.com/superquail/quailharness/internal/settings"
)

// Bound an unattended microphone independently of the ASR request size.
// Samples stay local until the user confirms the recording.
const maxCaptureSeconds = 60 * 60

var (
	errMicPermission = errors.New("请在 Windows 隐私设置中允许桌面应用访问麦克风")
	errMicMissing    = errors.New("未找到麦克风，请检查设备连接")
	errMicCapture    = errors.New("无法录音，请检查麦克风是否可用")
)

// Capture has no provider side effects. Its response goes only to the local
// caller. Closing the response stream ends the lifetime of the microphone.
func (h *host) microphone(ctx context.Context, q request, emit func(object) error) error {
	if h.demo || h.captureAudio == nil || q.Key == "" || len(q.Key) > 64 {
		return core.ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	store := h.store()
	if store == nil {
		return errSettings
	}
	snap := store.Snapshot()
	adapter := asr.Lookup(snap.Document.Preferences.ASRAdapter)
	if adapter == nil || adapter.Descriptor().ID != q.AdapterID {
		return settings.ErrConflict
	}
	d := adapter.Descriptor()
	if !slices.Contains(snap.Configured, d.SecretKey()) && snap.Document.Catalog.SharedASRProvider(d, snap.Configured) == nil {
		return settings.ErrCredentialMissing
	}
	const bytesPerSecond = 16000 * 2
	left := maxCaptureSeconds * bytesPerSecond
	stream, cancel := context.WithTimeout(ctx, maxCaptureSeconds*time.Second)
	defer cancel()
	err := h.captureAudio(stream, q.Key, func(pcm []byte) error {
		if err := stream.Err(); err != nil {
			return err
		}
		if len(pcm) == 0 || len(pcm)%2 != 0 {
			return errMicCapture
		}
		pcm = pcm[:min(len(pcm), left)]
		if err := emit(object{"pcm": pcm}); err != nil {
			return err
		}
		left -= len(pcm)
		if left == 0 {
			cancel()
			return context.Canceled
		}
		return nil
	})
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case left == 0 || errors.Is(stream.Err(), context.DeadlineExceeded):
		return emit(object{"done": true})
	case errors.Is(err, os.ErrPermission):
		return errMicPermission
	case errors.Is(err, os.ErrNotExist):
		return errMicMissing
	default:
		return errMicCapture
	}
}

// media handles explicit window actions only. Adapter and model IDs check the
// saved selection. Endpoints, credentials and note bodies come from the store.
func (h *host) media(ctx context.Context, q request) (object, error) {
	if h.demo {
		return nil, core.ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	store := h.store()
	if store == nil {
		return nil, errSettings
	}
	switch q.Op {
	case "transcribe":
		// Strict still ignores CR/LF. Check both sizes since the last base64
		// quartet can encode one, two or three bytes.
		if q.Action != "audio/wav" ||
			len(q.Text) > base64.StdEncoding.EncodedLen(settings.MaxRecordingBytes) || strings.ContainsAny(q.Text, "\r\n") {
			return nil, core.ErrInvalid
		}
		audio, err := base64.StdEncoding.Strict().DecodeString(q.Text)
		if err != nil || len(audio) == 0 || len(audio) > settings.MaxRecordingBytes {
			return nil, core.ErrInvalid
		}
		text, err := store.Transcribe(ctx, q.AdapterID, audio)
		if err != nil {
			return nil, err
		}
		return object{"text": text}, nil
	case "speak":
		audio, err := store.Speak(ctx, q.ModelID, q.Text)
		if err != nil {
			return nil, err
		}
		return object{"audio": base64.StdEncoding.EncodeToString(audio), "mime": "audio/mpeg"}, nil
	case "memorySearch":
		// Scopes are saved by display name. A project rename can make a
		// previously unambiguous selection refer to two projects or the Bot.
		if h.manager != nil {
			projects, err := h.manager.ListProjects(ctx)
			if err != nil {
				return nil, errSettings
			}
			matched := q.Name == "全局 Bot"
			for _, p := range projects {
				if p.Name == q.Name {
					if matched {
						return nil, core.ErrInvalid
					}
					matched = true
				}
			}
		}
		ids, version, err := store.SearchMemories(ctx, q.ModelID, q.Name, q.Text)
		if err != nil {
			return nil, err
		}
		return object{"ids": ids, "version": version}, nil
	default:
		return nil, core.ErrInvalid
	}
}
