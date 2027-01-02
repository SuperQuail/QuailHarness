package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app/internal/store/ent/record"
	"github.com/superquail/quailharness/core"
)

func chatReplayBucket(sessionID string) string {
	return "chat_replay:" + digest([]byte(sessionID))
}

// A completed assistant message may have a provider-only field required when
// tools are offered again. Retrieve only the retained history of this session.
// The public transcript, summary events and forked sessions do not carry it.
func (e *Engine) restoreChatReplay(ctx context.Context, t taskRow, model core.LanguageModel, req *core.Request) error {
	m, ok := model.(*core.Model)
	if !ok || t.InstanceID != "" || t.SessionID == "" || len(req.Tools) == 0 || !strings.HasPrefix(m.Protocol(), "openai") {
		return nil
	}
	var ids []string
	positions := map[string]int{}
	for i, msg := range req.Messages {
		if msg.Role == "assistant" && msg.RunID != "" {
			ids = append(ids, msg.RunID)
			positions[msg.RunID] = i
		}
	}
	if len(ids) == 0 {
		return nil
	}
	bucket, owner := chatReplayBucket(t.SessionID), m.ProtocolIdentity()
	attach := func(id string, data []byte) error {
		var saved core.ChatReplay
		if err := json.Unmarshal(data, &saved); err != nil {
			return err
		}
		if i, ok := positions[id]; ok && saved.Owner == owner {
			req.Messages[i] = req.Messages[i].WithChatReplay(saved)
		}
		return nil
	}
	return e.store.View(ctx, func(r Reader) error {
		if db, ok := r.(sqlReader); ok {
			for keys := range slices.Chunk(ids, 128) {
				rows, err := db.tx.Client.Record.Query().Where(record.BucketEQ(bucket), record.RecordKeyIn(keys...)).
					Select(record.FieldRecordKey, record.FieldData).All(ctx)
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.Data == nil {
						return core.ErrInvalid
					}
					if err := attach(row.RecordKey, *row.Data); err != nil {
						return err
					}
				}
			}
			return nil
		}
		for _, key := range ids {
			data, err := r.Get(bucket, key)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if err := attach(key, data); err != nil {
				return err
			}
		}
		return nil
	})
}
