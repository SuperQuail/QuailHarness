package workbench

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

const (
	// demoLabel names the offline model an explicit demo run uses.
	demoLabel = "【离线演示】真实工具 · 无外部模型"
	// unconfiguredLabel stands in before any provider has been configured.
	unconfiguredLabel = "未配置模型"
)

// model resolves the host fallback model: the offline demo model, or the
// QH_MODEL/QH_API_KEY environment pair. An unset environment yields no model so
// a first run can configure a provider in the window; a half-configured
// environment is rejected instead of silently ignored.
func model(demo bool) (core.LanguageModel, string, string, error) { return loadFallback(demo, nil) }

func loadFallback(demo bool, bind *func(func() error) core.LanguageModel) (lm core.LanguageModel, id, label string, err error) {
	// Consume the process credential before starting Git, SSH or a browser.
	key := os.Getenv("QH_API_KEY")
	if err = os.Unsetenv("QH_API_KEY"); err != nil {
		return nil, "", "", err
	}
	if demo {
		return offline{}, "host", demoLabel, nil
	}
	id, endpoint := os.Getenv("QH_MODEL"), os.Getenv("QH_ENDPOINT")
	if id == "" && key == "" {
		return nil, "", "", nil
	}
	if id == "" || key == "" || strings.Contains(id, key) {
		return nil, "", "", core.ErrInvalid
	}
	if endpoint != "" {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, "", "", core.ErrInvalid
		}
	}
	makeModel := func(check func() error) (*core.Model, error) {
		client := settings.CheckedModelClient(check)
		client.Timeout = 3 * time.Minute
		return core.NewModel(core.ModelConfig{Protocol: "openai", Endpoint: endpoint, RemoteID: id, APIKey: key, HTTPClient: client})
	}
	m, err := makeModel(nil)
	if err == nil && bind != nil {
		*bind = func(check func() error) core.LanguageModel {
			v, err := makeModel(check)
			if err != nil {
				return nil
			}
			return v
		}
	}
	return m, id, id, err
}

type offline struct{}

func (m offline) Generate(ctx context.Context, r core.Request) (core.Reply, error) {
	return m.Stream(ctx, r, nil)
}
func (offline) Stream(ctx context.Context, r core.Request, emit func(core.Delta) error) (core.Reply, error) {
	return core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if len(r.Messages) == 0 {
			return core.Reply{}, core.ErrInvalid
		}
		last := r.Messages[len(r.Messages)-1]
		reply := core.Reply{Usage: core.Usage{CostMicroUSD: new(int64)}}
		if len(r.Instructions) == 1 && r.Instructions[0].ID == "global-bot" {
			answer := "【离线演示】收到“" + last.Text + "”。选择工作区或每行输入 @工作区名 任务，可查看真实目录。输入“进度”查询任务。"
			b, _ := json.Marshal(object{"action": "chat", "answer": answer})
			reply.Text = string(b)
			return reply, nil
		}
		if last.Role == "user" {
			for _, t := range r.Tools {
				if t.Ref.Name == "list_dir" {
					reply.Calls = []core.ProposedCall{{CallID: rand.Text(), Tool: t.Ref, Args: json.RawMessage(`{}`)}}
					return reply, nil
				}
			}
		}
		reply.Text = "【离线演示】" + last.Text
		if last.Role == "tool" {
			reply.Text = "【离线演示】工作区工具回执\n" + last.Text
		}
		if emit != nil {
			chars := []rune(reply.Text)
			chunk := max(4, len(chars)/20)
			for len(chars) > 0 {
				n := min(len(chars), chunk)
				if err := emit(core.Delta{Kind: "text", Text: string(chars[:n])}); err != nil {
					return core.Reply{}, err
				}
				chars = chars[n:]
				select {
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				case <-time.After(45 * time.Millisecond):
				}
			}
		}
		return reply, nil
	}).Generate(ctx, r)
}
