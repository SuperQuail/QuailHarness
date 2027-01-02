package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"

	"github.com/superquail/quailharness/core"
)

// Resolve session image references only at the transport boundary. The
// transcript, continuations and injected clients keep the original references.
func (e *Engine) generateTurn(ctx context.Context, t taskRow, model core.LanguageModel, req core.Request) (core.Reply, error) {
	return e.generateWithPreview(ctx, t, model, req, nil)
}

func (e *Engine) generateWithPreview(ctx context.Context, t taskRow, model core.LanguageModel, req core.Request, p *previewBuffer) (core.Reply, error) {
	// Ordinary turns can publish provider-visible reasoning in their own
	// conversation. Internal calls (including compaction) have no preview.
	req.IncludeReasoningSummary = p != nil
	wire := req
	resolved := false
	for i, msg := range req.Messages {
		for j, part := range msg.Parts {
			if part.Kind != "image" {
				continue
			}
			v, ok := model.(interface{ SupportsVision() bool })
			if !ok || !v.SupportsVision() {
				return core.Reply{}, fmt.Errorf("%w: model cannot read images", core.ErrUnsupported)
			}
			if msg.Role != "user" || part.Ref == "" {
				return core.Reply{}, fmt.Errorf("%w: image reference", core.ErrInvalid)
			}
			_, data, err := (artifactsService{e}).readArtifact(ctx, &t, part.Ref, 0)
			if err != nil {
				return core.Reply{}, err
			}
			mime := http.DetectContentType(data)
			switch mime {
			case "image/jpeg", "image/png", "image/webp", "image/gif":
			default:
				return core.Reply{}, fmt.Errorf("%w: image type", core.ErrUnsupported)
			}
			switch client := model.(type) {
			case *core.Model:
				if client.Protocol() == "mock" {
					continue
				}
			case *responsesModel:
			default:
				continue
			}
			if !resolved {
				wire = core.CloneRequest(req)
				resolved = true
			}
			wire.Messages[i].Parts[j].Ref = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
		}
	}
	ctx = context.WithValue(ctx, sessionContextKey{}, t.SessionID)
	var reply core.Reply
	var err error
	if p == nil {
		reply, err = core.Generate(ctx, model, wire)
	} else {
		reply, err = core.Stream(ctx, model, wire, func(d core.Delta) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			e.previewDelta(p, d)
			return nil
		})
	}
	// Only label a bare denial returned by the model boundary. An image
	// permission error above and detailed protocol errors keep their cause.
	if err == core.ErrDenied {
		err = fmt.Errorf("%w: model response", err)
	}
	if resolved && err == nil {
		reply = reply.RestoreContinuation(req)
	}
	return reply, err
}
