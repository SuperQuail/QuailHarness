package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// 现有模型客户端只需要实现 Generate。这里用本地回显代替网络请求。
type appModel struct{ prefix string }

func (m appModel) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	if err := ctx.Err(); err != nil {
		return core.Reply{}, err
	}
	if len(req.Messages) == 0 {
		return core.Reply{}, core.ErrInvalid
	}
	last := req.Messages[len(req.Messages)-1]
	return core.Reply{Text: m.prefix + last.Text}, nil
}

func ExampleNew() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	engine, err := app.New(appModel{prefix: "收到 "})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()
	chat, err := engine.Session(ctx, "support-42")
	if err != nil {
		fmt.Println(err)
		return
	}

	result, err := chat.Chat(ctx, "你好")
	if err != nil {
		fmt.Println(err)
		return
	}
	// Chat 也可能返回等待审批、部分完成或失败的运行。
	if result.State != "Succeeded" {
		fmt.Println(result.RunID, result.State, result.WaitReason, result.Reason)
		return
	}
	fmt.Println(result.Text)
	// Output:
	// 收到 你好
}

// 网络重发时沿用原请求键和原消息。相同键对应不同输入时必须处理冲突。
func ExampleKey() {
	ctx := context.Background()
	engine, err := app.New(appModel{})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()
	chat, err := engine.Session(ctx, "help")
	if err != nil {
		fmt.Println(err)
		return
	}
	key := app.Key("help/message-9")
	first, err := chat.Chat(ctx, "查询进度", key)
	if err != nil {
		fmt.Println(err)
		return
	}
	if first.State != "Succeeded" {
		fmt.Println(first.State, first.Reason)
		return
	}
	replay, err := chat.Send(ctx, "查询进度", key)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("复用同一次运行", replay.ID == first.RunID)
	_, err = chat.Send(ctx, "另一条消息", key)
	if errors.Is(err, core.ErrConflict) {
		fmt.Println("请求键已绑定其他输入")
		return
	}
	fmt.Println("意外结果", err)
	// Output:
	// 复用同一次运行 true
	// 请求键已绑定其他输入
}

// 使用应用已有的会话 ID 和聊天记录。生产环境可将两个回调换成数据库操作。
func ExampleWithHistory() {
	ctx := context.Background()
	var mu sync.Mutex
	history := map[string][]core.Message{
		"ticket-7": {{Role: "user", Text: "昵称是小青"}, {Role: "assistant", Text: "记住了"}},
	}
	adapter := app.HistoryFuncs{
		Load: func(ctx context.Context, id string) ([]core.Message, error) {
			mu.Lock()
			defer mu.Unlock()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return slices.Clone(history[id]), nil
		},
		Save: func(ctx context.Context, id string, turn []core.Message) error {
			mu.Lock()
			defer mu.Unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			// 同一轮的用户消息和回复一起提交，按 RunID 去重。
			if len(turn) != 2 || turn[0].RunID == "" || turn[0].RunID != turn[1].RunID {
				return core.ErrInvalid
			}
			for _, m := range history[id] {
				if m.RunID == turn[0].RunID {
					return nil
				}
			}
			history[id] = append(history[id], turn...)
			return nil
		},
	}
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if len(req.Messages) < 3 {
			return core.Reply{}, core.ErrNotFound
		}
		return core.Reply{Text: req.Messages[0].Text}, nil
	})
	engine, err := app.New(model, app.WithHistory(adapter))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()
	chat, err := engine.Session(ctx, "ticket-7")
	if err != nil {
		fmt.Println(err)
		return
	}

	answer, err := chat.Chat(ctx, "最初说过什么？", app.Key("ticket-7/message-3"))
	if err != nil {
		fmt.Println(err)
		return
	}
	if answer.State != "Succeeded" {
		fmt.Println(answer.State, answer.Reason)
		return
	}
	messages, err := adapter.Messages(ctx, "ticket-7")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(answer.Text)
	fmt.Println("已保存消息", len(messages))
	// Output:
	// 昵称是小青
	// 已保存消息 4
}

// 主模型和 default 使用同一个实现。只有指定了 ModelID 的角色才需要额外解析。
func ExampleWithModels() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	main := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if req.Messages[0].Text == "查找重试次数" {
			return core.Reply{Text: `{"summary":"最多重试两次"}`}, nil
		}
		reports := req.Messages[len(req.Messages)-1].Text
		if !strings.Contains(reports, "最多重试两次") || !strings.Contains(reports, "缺少超时测试") {
			return core.Reply{}, errors.New("未收到两份报告")
		}
		return core.Reply{Text: "最多重试两次，还需补超时测试。"}, nil
	})
	models := app.ModelResolverFunc(func(ctx context.Context, id string) (core.LanguageModel, error) {
		if id != "audit-model" {
			return nil, core.ErrNotFound
		}
		return core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Text: `{"summary":"缺少超时测试"}`}, nil
		}), nil
	})
	engine, err := app.New(main, app.WithModels(models), app.WithToolset(toolset.Of(toolset.Delegation)))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()

	chat, err := engine.Sessions().Create(ctx, app.SessionConfig{
		Delegates: []app.Delegate{{
			Name: "audit", When: "Review test coverage.", Prompt: "List the missing tests.",
			ModelID: "audit-model", Toolset: toolset.None(),
		}},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	answer, err := chat.Chat(ctx, "汇总重试策略和测试覆盖情况。",
		app.DelegateTo("default", "查找重试次数"),
		app.DelegateTo("audit", "核对超时测试"),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	if answer.State != "Succeeded" {
		fmt.Println(answer.State, answer.Reason)
		return
	}
	fmt.Println(answer.Text)
	// Output:
	// 最多重试两次，还需补超时测试。
}

// 模型可自行调用 agent_spawn。省略 role 时使用 default。
// 这个离线模型按输入产生固定的工具提议，演示不传 DelegateTo 时的完整往返。
func ExampleSession_Chat() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		switch {
		case last.Text == "查找测试入口":
			return core.Reply{Text: `{"summary":"测试入口是 go test ./..."}`}, nil
		case last.Text == "请委派助手查找测试入口":
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: "lookup", Tool: core.ToolRef{Name: "agent_spawn"},
				Args: json.RawMessage(`{"task":"查找测试入口"}`),
			}}}, nil
		case last.Role == "tool":
			// 派发回执只说明任务是否被接纳，App 会在结束前补齐子任务报告。
			if len(last.Parts) == 0 || last.Parts[0].Failed {
				return core.Reply{}, core.ErrDenied
			}
			return core.Reply{Text: "已派发。"}, nil
		case strings.Contains(last.Text, "测试入口是 go test ./..."):
			return core.Reply{Text: "运行 go test ./..."}, nil
		default:
			return core.Reply{}, core.ErrInvalid
		}
	})
	engine, err := app.New(model, app.WithToolset(toolset.Of(toolset.Delegation)))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()
	chat, err := engine.Session(ctx, "test-search")
	if err != nil {
		fmt.Println(err)
		return
	}
	answer, err := chat.Chat(ctx, "请委派助手查找测试入口")
	if err != nil {
		fmt.Println(err)
		return
	}
	if answer.State != "Succeeded" {
		fmt.Println(answer.State, answer.Reason)
		return
	}
	fmt.Println(answer.Text)
	// Output:
	// 运行 go test ./...
}

// 示例将虚拟文件系统限制到单个文件。Runner 在执行点也检查实际访问目标。
func ExampleWithRunner() {
	ctx := context.Background()
	files := fstest.MapFS{"README.md": {Data: []byte("欢迎使用 Quail")}}
	allowedPath := func(tc core.ToolContext) (string, error) {
		var in struct {
			Path string `json:"path"`
		}
		if tc.Mode != core.ReadOnly || tc.Call.Tool.Name != "read_file" ||
			json.Unmarshal(tc.Call.Args, &in) != nil || in.Path != "README.md" {
			return "", core.ErrDenied
		}
		return in.Path, nil
	}
	policy := core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
		if _, err := allowedPath(tc); err != nil {
			return core.Decision{Verdict: "deny", Reason: "只允许读取 README.md"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	runner := core.RunnerFunc(func(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path, err := allowedPath(tc)
		if err != nil {
			return nil, err
		}
		data, err := fs.ReadFile(files, path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]string{"content": string(data)})
	})
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: "read", Tool: core.ToolRef{Name: "read_file"}, Args: json.RawMessage(`{"path":"README.md"}`),
			}}}, nil
		}
		if last.Role != "tool" || len(last.Parts) == 0 || last.Parts[0].Failed {
			return core.Reply{}, core.ErrDenied
		}
		var result struct{ Content string }
		if err := json.Unmarshal([]byte(last.Text), &result); err != nil {
			return core.Reply{}, err
		}
		return core.Reply{Text: result.Content}, nil
	})
	engine, err := app.New(model, app.WithToolset(toolset.Only("read_file")),
		app.WithRunner(runner), app.WithPolicy(policy))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()
	chat, err := engine.Session(ctx, "virtual-files")
	if err != nil {
		fmt.Println(err)
		return
	}
	answer, err := chat.Chat(ctx, "读取 README.md")
	if err != nil {
		fmt.Println(err)
		return
	}
	if answer.State != "Succeeded" {
		fmt.Println(answer.State, answer.Reason)
		return
	}
	fmt.Println(answer.Text)
	// Output:
	// 欢迎使用 Quail
}

// 自定义工具由宿主提供 JSON Schema 和可信处理器。模型只提出请求。
func ExampleNew_tools() {
	ctx := context.Background()
	registry := core.NewToolRegistry()
	tool := core.ToolDef{
		Ref:         core.ToolRef{Name: "order_status", Version: "1"},
		Description: "Look up the order status for the current account.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"],"additionalProperties":false}`),
	}
	err := registry.Register(tool, func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var input struct {
			ID string `json:"order_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return nil, err
		}
		if input.ID != "A7" {
			return nil, core.ErrNotFound
		}
		return json.Marshal(map[string]string{"status": "已发货"})
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: "order", Tool: tool.Ref, Args: json.RawMessage(`{"order_id":"A7"}`),
			}}}, nil
		}
		if last.Role != "tool" || len(last.Parts) == 0 || last.Parts[0].Failed {
			return core.Reply{}, core.ErrNotFound
		}
		var result struct{ Status string }
		if err := json.Unmarshal([]byte(last.Text), &result); err != nil {
			return core.Reply{}, err
		}
		return core.Reply{Text: result.Status}, nil
	})
	engine, err := app.New(model, app.WithTools(registry))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer engine.Close()
	chat, err := engine.Session(ctx, "orders")
	if err != nil {
		fmt.Println(err)
		return
	}
	answer, err := chat.Chat(ctx, "订单 A7 到哪了？")
	if err != nil {
		fmt.Println(err)
		return
	}
	if answer.State != "Succeeded" {
		fmt.Println(answer.State, answer.Reason)
		return
	}
	fmt.Println(answer.Text)
	// Output:
	// 已发货
}
