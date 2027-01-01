package app

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// CheckManual verifies a workspace's own managed session before a host-only
// action. A hidden Bot binding remains authoritative even if its scope happens
// to equal the workspace ID. Version and busy checks stay with the mutation.
func (s *Session) CheckManual(ctx context.Context, workspaceID string) error {
	return s.e.store.View(ctx, func(r Reader) error { return s.checkManual(r, workspaceID) })
}

func (s *Session) checkManual(r Reader, workspaceID string) error {
	if s.HistoryOnly {
		return ErrHistoryOnly
	}
	if workspaceID == "" || s.Scope != workspaceID {
		return core.ErrDenied
	}
	row, err := s.e.executableSession(r, s.ID)
	if err != nil {
		return err
	}
	if row.Scope != workspaceID || !row.InternalHistory || row.Temporary {
		return core.ErrDenied
	}
	return visitRows(r, "bot_dispatch", func(_ string, binding struct{ Run Run }) error {
		if binding.Run.SessionID == row.ID {
			return core.ErrDenied
		}
		return nil
	})
}

// ImageUpload supplies the bytes for a user image at a zero-based part index.
// Name is a display label, never a path. Data never enters a message or receipt.
type ImageUpload struct {
	Index int
	Name  string
	Data  []byte `json:"-"`
}

// SendPartsWithUploads admits the run and its images atomically. The host
// must validate the selected files and leave the corresponding image refs
// empty. userText is the exact prompt before any attachment labels or
// contents were added. Only immutable image references are retained.
func (s *Session) SendPartsWithUploads(ctx context.Context, userText string, parts []core.Part, uploads []ImageUpload, opts ...Option) (Run, error) {
	images, err := prepareImages(parts, uploads)
	if err != nil {
		return Run{}, err
	}
	return s.sendWithUploads(ctx, parts, images, &userText, false, opts)
}

// Remember a byte boundary rather than copying the input or parsing a
// generated delimiter that the user could also type. Zero means no prompt.
func uploadTextBytes(text string, userText *string) (*int, error) {
	if userText == nil || text == *userText {
		return nil, nil
	}
	if !utf8.ValidString(*userText) || !strings.HasPrefix(text, *userText) {
		return nil, core.ErrInvalid
	}
	size := len(*userText)
	return &size, nil
}

func promptText(text string, size *int) string {
	if size == nil {
		return text
	}
	if *size < 0 || *size > len(text) || !utf8.ValidString(text[:*size]) {
		return ""
	}
	return text[:*size]
}

type appendUpload struct {
	userTextBytes *int
	session       *Session
	parts         []core.Part
	images        map[int]sessionImage
}

// AppendPartsWithUploads applies a user correction to the specified run. The
// host preflights the session model and supplies bytes for every image part.
func (s *Session) AppendPartsWithUploads(ctx context.Context, runID, userText string, parts []core.Part, uploads []ImageUpload, opts ...Option) (Receipt, error) {
	images, err := prepareImages(parts, uploads)
	if err != nil {
		return Receipt{}, err
	}
	var text strings.Builder
	for i, part := range parts {
		if part.Kind == "text" {
			text.WriteString(part.Text)
		} else if _, ok := images[i]; !ok {
			return Receipt{}, core.ErrInvalid
		}
	}
	size, err := uploadTextBytes(text.String(), &userText)
	if err != nil {
		return Receipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	upload := &appendUpload{session: s, parts: parts, images: images, userTextBytes: size}
	return (runsService{s.e}).control(ctx, runID, "append", text.String(), upload, opts)
}

func (u *appendUpload) store(tx Transaction, r runRow, t taskRow) ([]core.Part, error) {
	s := u.session
	if err := s.checkManual(tx, s.Scope); err != nil {
		return nil, err
	}
	if r.SessionID != s.ID || t.SessionID != s.ID || t.Scope != s.Scope || t.RunID != r.ID || t.ID != r.TaskID ||
		r.ModelID != s.ModelID || t.ModelID != s.ModelID {
		return nil, core.ErrConflict
	}
	return storeImages(tx, t, u.parts, u.images)
}

func prepareImages(parts []core.Part, uploads []ImageUpload) (map[int]sessionImage, error) {
	if len(uploads) > 12 {
		return nil, core.ErrLimit
	}
	images := make(map[int]sessionImage, len(uploads))
	remaining := 4 << 20
	for _, u := range uploads {
		if u.Index < 0 || u.Index >= len(parts) || parts[u.Index] != (core.Part{Kind: "image"}) ||
			len(u.Data) == 0 || strings.TrimSpace(u.Name) == "" || !utf8.ValidString(u.Name) ||
			u.Name == "." || u.Name == ".." || strings.ContainsAny(u.Name, "/\\:\r\n\x00") {
			return nil, core.ErrInvalid
		}
		if _, exists := images[u.Index]; exists {
			return nil, core.ErrInvalid
		}
		if len(u.Data) > remaining {
			return nil, core.ErrLimit
		}
		remaining -= len(u.Data)
		switch http.DetectContentType(u.Data) {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return nil, core.ErrUnsupported
		}
		images[u.Index] = sessionImage{Name: u.Name, Digest: digest(u.Data), data: u.Data}
	}
	return images, nil
}

// Keep the caller's parts and the replay fingerprint immutable.
func storeImages(tx Transaction, t taskRow, parts []core.Part, images map[int]sessionImage) ([]core.Part, error) {
	stored := append([]core.Part(nil), parts...)
	for i, im := range images {
		ref, err := im.store(tx, t)
		if err != nil {
			return nil, err
		}
		stored[i].Ref = ref
	}
	return stored, nil
}

// The map key, Name and Digest form the replay identity. The raw bytes and
// randomly allocated artifact IDs are deliberately excluded from it.
type sessionImage struct {
	Name, Digest string
	data         []byte
}

// Ordinary artifact kinds are file extensions. This reserved kind belongs
// only to uploaded session input, even in a shared workspace scope.
const sessionImageKind = "session.image"

// artifactRow.accessible calls visible after applying retention rules. Narrow
// the embedded resourceOwner's scope grant for session input only.
func (a artifactRow) visible(t taskRow, id, ref string) bool {
	if a.Kind == sessionImageKind && (a.SessionID == "" || a.SessionID != t.SessionID) {
		return false
	}
	return a.resourceOwner.visible(t, id, ref)
}

// A fork may contain the same message and ref. Only the original session
// owns the upload. Never resolve an unversioned ID or an ordinary artifact.
func (s *Session) uploadedImage(r Reader, ref string) (artifactRow, error) {
	a, err := artifactByRef(r, ref)
	if err != nil {
		return artifactRow{}, err
	}
	if a.Kind != sessionImageKind || a.SessionID != s.ID || a.Scope != s.Scope || a.Version != 1 || a.Ref != ref || ref != a.ID+"@v1" {
		return artifactRow{}, core.ErrDenied
	}
	return a, nil
}

// UploadedImageNames resolves the visible user parts from DisplayTimeline in
// one snapshot without reading image bytes. A missing image affects only itself.
func (s *Session) UploadedImageNames(ctx context.Context, workspaceID string, refs []string) (map[string]string, error) {
	names := make(map[string]string)
	err := s.e.store.View(ctx, func(r Reader) error {
		if err := s.checkManual(r, workspaceID); err != nil {
			return err
		}
		for _, ref := range refs {
			if a, err := s.uploadedImage(r, ref); err == nil {
				names[ref] = a.Name
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// ReadMessageImage resolves a current user part, including visible failed
// inputs. The caller never supplies an artifact reference or a path.
func (s *Session) ReadMessageImage(ctx context.Context, workspaceID, messageID string, partIndex int) (ImageUpload, error) {
	if messageID == "" || partIndex < 0 {
		return ImageUpload{}, core.ErrInvalid
	}
	if err := s.CheckManual(ctx, workspaceID); err != nil {
		return ImageUpload{}, err
	}
	ms, _, _, only, err := s.DisplayTimeline(ctx)
	if err != nil {
		return ImageUpload{}, err
	}
	if only {
		return ImageUpload{}, ErrHistoryOnly
	}
	var ref string
	for _, m := range ms {
		if m.ID == messageID && m.Role == "user" && partIndex < len(m.Parts) && m.Parts[partIndex].Kind == "image" {
			ref = m.Parts[partIndex].Ref
			break
		}
	}
	if ref == "" {
		return ImageUpload{}, core.ErrNotFound
	}
	var image ImageUpload
	err = s.e.store.View(ctx, func(r Reader) error {
		if err := s.checkManual(r, workspaceID); err != nil {
			return err
		}
		a, err := s.uploadedImage(r, ref)
		if err != nil {
			return err
		}
		data, err := r.Get("artifact_data", a.ID)
		if err != nil {
			return err
		}
		if len(data) == 0 || len(data) > 4<<20 || digest(data) != a.Digest {
			return core.ErrConflict
		}
		image = ImageUpload{Index: partIndex, Name: a.Name, Data: data}
		return nil
	})
	if err != nil {
		return ImageUpload{}, err
	}
	return image, nil
}

func (im sessionImage) store(tx Transaction, t taskRow) (string, error) {
	id := uid()
	a := Artifact{ID: id, Ref: id + "@v1", Version: 1, Digest: im.Digest}
	row := artifactRow{Artifact: a, resourceOwner: owner(t), Name: im.Name, Kind: sessionImageKind}
	if err := put(tx, "artifacts", id, row); err != nil {
		return "", err
	}
	if err := tx.Put("artifact_data", id, im.data); err != nil {
		return "", err
	}
	return a.Ref, nil
}
