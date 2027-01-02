package core

import (
	"maps"
	"slices"
)

// ChatReplay is a trusted provider sidecar for a completed Chat Completions
// message. Store separately from transcripts, UI events and compaction inputs.
type ChatReplay struct {
	Owner, Digest, ReasoningContent string
}

func (r Reply) ChatReplay() *ChatReplay {
	if r.replay == nil {
		return nil
	}
	copy := *r.replay
	return &copy
}

func replayDigest(m Message) string {
	return digest(raw(Message{Role: m.Role, Text: m.Text, Parts: m.Parts}))
}

// WithChatReplay attaches a previously saved record to its exact message.
// The wire adapter checks the connection again before sending anything.
func (m Message) WithChatReplay(record ChatReplay) Message {
	if m.Role == "assistant" && record.Digest == replayDigest(m) {
		m.replay = &record
	}
	return m
}

func (m *Model) saveTurn(req Request, reply *Reply, turn signedTurn) {
	reply.saveTurn(req, m.ProtocolIdentity(), turn)
}

func (reply *Reply) saveTurn(req Request, owner string, turn signedTurn) {
	meta := cloneProtocol(req.protocol)
	if meta == nil {
		meta = &ProtocolState{Owner: owner}
	}
	turn.Index = len(req.Messages)
	meta.Signed = append(meta.Signed, turn)
	reply.protocol = meta
}

// ResponseReasoning holds opaque, stateless Responses API tool continuations.
// BeforeCall is the number of function calls preceding the item.
type ResponseReasoning struct {
	ID, EncryptedContent string
	BeforeCall           int
}

// WithResponseReasoning binds a Responses adapter's opaque tool continuation.
// The public display summary is never used as protocol data.
func (r Reply) WithResponseReasoning(req Request, owner string, items []ResponseReasoning) Reply {
	if len(r.Calls) != 0 && len(items) != 0 {
		r.saveTurn(req, owner, signedTurn{Responses: slices.Clone(items)})
	}
	return r
}

// ResponseReasoning returns opaque items only to their original adapter.
func (r Request) ResponseReasoning(owner string, index int) []ResponseReasoning {
	if r.protocol == nil || r.protocol.Owner != owner {
		return nil
	}
	return slices.Clone(r.savedTurn(index).Responses)
}

func (r Request) acceptsAdapter(m LanguageModel) bool {
	if r.protocol == nil {
		return true
	}
	adapter, ok := m.(interface{ ProtocolIdentity() string })
	return ok && r.validProtocol(adapter.ProtocolIdentity())
}

func (r Request) validProtocol(owner string) bool {
	if r.protocol == nil {
		return true
	}
	if owner == "" || r.protocol.Owner != owner {
		return false
	}
	for _, turn := range r.protocol.Signed {
		if turn.Index < 0 || turn.Index >= len(r.Messages) || r.Messages[turn.Index].Role != "assistant" || turn.Digest != digest(raw(r.Messages[turn.Index])) {
			return false
		}
	}
	return true
}

func (r Request) savedTurn(index int) signedTurn {
	if r.protocol != nil {
		for _, turn := range r.protocol.Signed {
			if turn.Index == index {
				return turn
			}
		}
	}
	return signedTurn{}
}

func cloneProtocol(p *ProtocolState) *ProtocolState {
	if p == nil {
		return nil
	}
	next := *p
	next.Signed = slices.Clone(p.Signed)
	for i := range next.Signed {
		next.Signed[i].Signatures = maps.Clone(next.Signed[i].Signatures)
		next.Signed[i].Blocks = slices.Clone(next.Signed[i].Blocks)
		next.Signed[i].Thoughts = slices.Clone(next.Signed[i].Thoughts)
		next.Signed[i].Responses = slices.Clone(next.Signed[i].Responses)
		if value := next.Signed[i].Thinking; value != nil {
			copy := *value
			next.Signed[i].Thinking = &copy
		}
	}
	return &next
}

// WithProtocol attaches a host-persisted protocol checkpoint. The model
// checks the owner and signed message digests before making a request.
func (r Request) WithProtocol(p *ProtocolState) Request {
	r.protocol = cloneProtocol(p)
	return r
}

// ProtocolState returns the private provider sidecar for a trusted checkpoint.
// Do not include it in transcripts or events.
func (r Reply) ProtocolState() *ProtocolState { return cloneProtocol(r.protocol) }

// RestoreContinuation reconnects a recorded model reply to its original input.
// It does not dispatch the model or execute tools.
func (r Reply) RestoreContinuation(req Request) Reply {
	if len(r.Calls) == 0 {
		return r
	}
	if r.protocol != nil {
		req.protocol = r.protocol
	}
	state := &continuation{request: CloneRequest(req), assistant: Message{Role: "assistant", Text: r.Text, Parts: slices.Clone(r.Parts)}}
	for _, call := range r.Calls {
		state.calls = append(state.calls, ProposedCall{CallID: call.CallID, Tool: call.Tool})
	}
	r.continuation = state
	return r
}
