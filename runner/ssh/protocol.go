// Package ssh connects a fixed Linux workspace through an OpenSSH stdio bridge.
package ssh

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

const protocol = "qh/1.0"
const maxFrame = 16 << 20
const maxPending = 16

type hello struct {
	Version, Root, NodeID, Identity, Repository, Generation, Session string
	FrameLimit, LeaseSeconds                                         int
	Capabilities                                                     []string
}

func (h hello) matches(current hello) bool {
	return h.Version == current.Version && h.Root == current.Root && h.Identity == current.Identity && h.Generation == current.Generation && h.Repository == current.Repository && slices.Equal(h.Capabilities, current.Capabilities)
}

type request struct {
	ID, Method  string
	Hello       *hello `json:",omitempty"`
	Ref         core.WorkspaceRef
	TC          *core.ToolContext `json:",omitempty"`
	Escalated   bool
	A, B, C     string
	Limit       int
	Options     local.GitDiffOptions
	Plan        *local.ChangePlan `json:",omitempty"`
	Resolutions map[string][]byte `json:",omitempty"`
}

type response struct {
	ID, Error string
	Data      json.RawMessage
}

// Send stable error categories only. Subprocess, path and transport diagnostics
// can contain user data, SSH configuration or credentials.
var categories = []error{core.ErrOutcomeUnknown, core.ErrSandboxUnavailable, core.ErrConflict, core.ErrDenied, core.ErrInvalid, core.ErrUnsupported, core.ErrLimit, core.ErrCursorExpired, core.ErrBusy, core.ErrNotFound, core.ErrVersionRequired, core.ErrApprovalRequired, core.ErrReviewRequired, context.Canceled, context.DeadlineExceeded}
var errRemote = errors.New("remote runner failed")

func errorCode(err error) string {
	if err == nil {
		return ""
	}
	for _, e := range categories {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return errRemote.Error()
}
func (r response) err() error {
	if r.Error == "" {
		return nil
	}
	for _, e := range categories {
		if r.Error == e.Error() {
			return e
		}
	}
	return errRemote
}
func frame(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, core.ErrInvalid
	}
	if len(b) > maxFrame {
		return nil, core.ErrLimit
	}
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...), nil
}
func readFrame(r io.Reader, v any) error {
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return err
	}
	if size == 0 || size > maxFrame {
		return core.ErrLimit
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(buf))
	d.DisallowUnknownFields()
	if !utf8.Valid(buf) || d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return core.ErrInvalid
	}
	return nil
}
