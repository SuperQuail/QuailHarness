package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// Compaction archives are immutable text artifacts in the existing artifacts/
// artifact_data store. A small archive is one JSONL artifact. A larger one is
// a manifest plus bounded chunk artifacts; an individual message record that
// does not fit a chunk is split into UTF-8 message-segment chunks.
const (
	compactionArchiveFormat = "quailharness.compaction-archive.v1"
	compactionArchiveLimit  = 1 << 20 // UTF-8 bytes; safely below core.MaxToolBytes after JSON wrapping
)

// errCompactionArchiveWrite marks a failure while publishing archive rows in
// the install transaction. Automatic compaction may turn this specific
// failure into an install-stage skip; failures from any other write in the
// same transaction must still fail the run.
var errCompactionArchiveWrite = errors.New("compaction archive write")

type compactionArchivePart struct {
	Artifact Artifact
	Name     string
	Data     []byte
}

type compactionArchive struct {
	Primary   Artifact
	Artifacts []compactionArchivePart
}

type compactionArchiveRecord struct {
	Index   int          `json:"index"`
	Message core.Message `json:"message"`
}

type compactionArchiveHeader struct {
	Format  string `json:"format"`
	Kind    string `json:"kind"`
	Count   int    `json:"count,omitempty"`
	Message *int   `json:"message,omitempty"`
	Part    int    `json:"part,omitempty"`
	Parts   int    `json:"parts,omitempty"`
}

type compactionArchiveManifest struct {
	Format  string                           `json:"format"`
	Kind    string                           `json:"kind"`
	Count   int                              `json:"count"`
	Chunks  int                              `json:"chunks"`
	Note    string                           `json:"note"`
	Entries []compactionArchiveManifestChunk `json:"entries"`
}

type compactionArchiveManifestChunk struct {
	Chunk      int    `json:"chunk"`
	Ref        string `json:"ref"`
	ArtifactID string `json:"artifact_id"`
	Version    int64  `json:"version"`
	Digest     string `json:"digest"`
	First      int    `json:"first"`
	Last       int    `json:"last"`
	Message    *int   `json:"message,omitempty"`
	Part       int    `json:"part,omitempty"`
	Parts      int    `json:"parts,omitempty"`
}

const compactionArchiveNote = "Read the chunks in manifest order with artifact_read. Concatenate chunk contents in order to reconstruct the JSONL transcript; for message-segment chunks, concatenate the bytes after the first newline of each part before parsing JSON."

func compactionArchiveArtifact(id string, data []byte) Artifact {
	return Artifact{ID: id, Digest: digest(data), Ref: id + "@v1", Version: 1}
}

// buildCompactionArchive returns the complete write set for an archive whose
// primary artifact id is id. It performs no writes; the caller must put every
// artifact and artifact_data row in the same transaction as the compaction
// boundary.
func buildCompactionArchive(id string, messages []core.Message) (compactionArchive, error) {
	if len(messages) == 0 {
		return compactionArchive{}, core.ErrInvalid
	}
	records := make([][]byte, len(messages))
	total := 0
	for i, message := range messages {
		data, err := json.Marshal(compactionArchiveRecord{Index: i, Message: message})
		if err != nil {
			return compactionArchive{}, err
		}
		records[i] = data
		total += len(data) + 1
	}
	header, err := json.Marshal(compactionArchiveHeader{Format: compactionArchiveFormat, Kind: "transcript", Count: len(messages)})
	if err != nil {
		return compactionArchive{}, err
	}
	if headerSize := len(header) + 1 + total; headerSize <= compactionArchiveLimit {
		data := make([]byte, 0, headerSize)
		data = append(data, header...)
		data = append(data, '\n')
		for _, record := range records {
			data = append(data, record...)
			data = append(data, '\n')
		}
		artifact := compactionArchiveArtifact(id, data)
		return compactionArchive{Primary: artifact, Artifacts: []compactionArchivePart{{
			Artifact: artifact, Name: "compaction-archive-" + id + ".jsonl", Data: data,
		}}}, nil
	}
	return buildChunkedCompactionArchive(id, messages, records)
}

func buildChunkedCompactionArchive(id string, messages []core.Message, records [][]byte) (compactionArchive, error) {
	var chunks []compactionArchivePart
	var entries []compactionArchiveManifestChunk
	add := func(content []byte, entry compactionArchiveManifestChunk) error {
		if len(content) > compactionArchiveLimit {
			return fmt.Errorf("%w: compaction archive chunk", core.ErrLimit)
		}
		chunkID := uid()
		artifact := compactionArchiveArtifact(chunkID, content)
		entry.Chunk = len(entries)
		entry.Ref = artifact.Ref
		entry.ArtifactID = artifact.ID
		entry.Version = artifact.Version
		entry.Digest = artifact.Digest
		chunks = append(chunks, compactionArchivePart{Artifact: artifact, Name: "compaction-archive-" + chunkID + ".jsonl", Data: content})
		entries = append(entries, entry)
		return nil
	}
	groupHeader, err := json.Marshal(compactionArchiveHeader{Format: compactionArchiveFormat, Kind: "chunk", Count: len(messages)})
	if err != nil {
		return compactionArchive{}, err
	}
	var buffer []byte
	first, last := -1, -1
	flush := func() error {
		if first < 0 {
			return nil
		}
		data := make([]byte, 0, len(buffer))
		data = append(data, groupHeader...)
		data = append(data, '\n')
		data = append(data, buffer...)
		if err := add(data, compactionArchiveManifestChunk{First: first, Last: last}); err != nil {
			return err
		}
		buffer = buffer[:0]
		first, last = -1, -1
		return nil
	}
	for i, record := range records {
		if len(groupHeader)+1+len(record)+1 > compactionArchiveLimit {
			if err := flush(); err != nil {
				return compactionArchive{}, err
			}
			message := i
			pieces := splitArchiveText(record, compactionArchiveLimit-len(groupHeader)-256)
			if len(pieces) < 1 {
				return compactionArchive{}, core.ErrInvalid
			}
			for part, piece := range pieces {
				h, err := json.Marshal(compactionArchiveHeader{Format: compactionArchiveFormat, Kind: "message-segment", Message: &message, Part: part, Parts: len(pieces)})
				if err != nil {
					return compactionArchive{}, err
				}
				data := make([]byte, 0, len(h)+1+len(piece))
				data = append(data, h...)
				data = append(data, '\n')
				data = append(data, piece...)
				if err := add(data, compactionArchiveManifestChunk{First: i, Last: i, Message: &message, Part: part, Parts: len(pieces)}); err != nil {
					return compactionArchive{}, err
				}
			}
			continue
		}
		if first >= 0 && len(groupHeader)+1+len(buffer)+len(record)+1 > compactionArchiveLimit {
			if err := flush(); err != nil {
				return compactionArchive{}, err
			}
		}
		if first < 0 {
			first = i
		}
		buffer = append(buffer, record...)
		buffer = append(buffer, '\n')
		last = i
	}
	if err := flush(); err != nil {
		return compactionArchive{}, err
	}
	manifest := compactionArchiveManifest{Format: compactionArchiveFormat, Kind: "manifest", Count: len(messages), Chunks: len(entries), Note: compactionArchiveNote, Entries: entries}
	data, err := json.Marshal(manifest)
	if err != nil {
		return compactionArchive{}, err
	}
	if len(data) > compactionArchiveLimit {
		return compactionArchive{}, fmt.Errorf("%w: compaction archive manifest", core.ErrLimit)
	}
	primary := compactionArchiveArtifact(id, data)
	all := make([]compactionArchivePart, 0, len(chunks)+1)
	all = append(all, compactionArchivePart{Artifact: primary, Name: "compaction-archive-" + id + ".json", Data: data})
	all = append(all, chunks...)
	return compactionArchive{Primary: primary, Artifacts: all}, nil
}

// splitArchiveText splits valid UTF-8 at rune boundaries into pieces no larger
// than limit bytes. It never drops or duplicates bytes.
func splitArchiveText(text []byte, limit int) [][]byte {
	if limit < utf8.UTFMax {
		limit = utf8.UTFMax
	}
	var out [][]byte
	for len(text) > 0 {
		n := min(len(text), limit)
		for n < len(text) && n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		if n == 0 {
			_, size := utf8.DecodeRune(text)
			n = min(len(text), max(size, 1))
		}
		out = append(out, text[:n])
		text = text[n:]
	}
	return out
}

// archiveReferences returns the immutable artifact refs that make up an
// archive: the primary transcript or manifest, plus every manifest chunk.
// It reads data through the supplied Reader and never widens access itself.
func archiveReferences(r Reader, ref string) ([]string, error) {
	a, err := artifactByRef(r, ref)
	if err != nil {
		return nil, err
	}
	data, err := r.Get("artifact_data", a.ID)
	if err != nil {
		return nil, err
	}
	refs := []string{a.Ref}
	var manifest struct {
		Format  string                           `json:"format"`
		Kind    string                           `json:"kind"`
		Entries []compactionArchiveManifestChunk `json:"entries"`
	}
	if json.Unmarshal(data, &manifest) == nil && manifest.Format == compactionArchiveFormat && manifest.Kind == "manifest" {
		for _, entry := range manifest.Entries {
			if entry.Ref != "" && !slices.Contains(refs, entry.Ref) {
				refs = append(refs, entry.Ref)
			}
		}
	}
	return refs, nil
}

// retainArchive lets an inherited branch keep reading the same immutable
// archive (needed for session-private, empty-scope artifacts). This adds an
// explicit owner to the manifest and every chunk, never a broader scope rule.
func retainArchive(tx Transaction, sessionID, ref string) error {
	refs, err := archiveReferences(tx, ref)
	if err != nil {
		return err
	}
	for _, current := range refs {
		a, err := artifactByRef(tx, current)
		if err != nil {
			return err
		}
		if slices.Contains(a.RetainedBy, sessionID) {
			continue
		}
		a.RetainedBy = append(slices.Clone(a.RetainedBy), sessionID)
		if err := put(tx, "artifacts", a.ID, a); err != nil {
			return err
		}
	}
	return nil
}

func (a compactionArchive) write(tx Transaction, t taskRow) error {
	for _, part := range a.Artifacts {
		row := artifactRow{Artifact: part.Artifact, resourceOwner: owner(t), Name: part.Name, Kind: "archive"}
		if err := put(tx, "artifacts", part.Artifact.ID, row); err != nil {
			return fmt.Errorf("%w: %w", errCompactionArchiveWrite, err)
		}
		if err := tx.Put("artifact_data", part.Artifact.ID, part.Data); err != nil {
			return fmt.Errorf("%w: %w", errCompactionArchiveWrite, err)
		}
	}
	return nil
}
