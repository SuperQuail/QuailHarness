package main

import (
	"slices"
	"strings"
	"testing"
)

func TestStartupPercentile(t *testing.T) {
	var samples []float64
	for i := 20; i > 0; i-- {
		samples = append(samples, float64(i))
	}
	original := slices.Clone(samples)
	if percentile(samples, 50) != 10 || percentile(samples, 95) != 19 || !slices.Equal(samples, original) {
		t.Fatal("最近秩或原始采样顺序错误")
	}
	if percentile(samples[:1], 95) != 20 || percentile(samples[:3], 50) != 19 {
		t.Fatal("小样本最近秩错误")
	}
}

func TestStartupTraceWhitelist(t *testing.T) {
	const input = `diagnostic
other QH_STARTUP_TRACE {"event":"window_created","elapsed_ms":12}
QH_STARTUP_TRACE invalid
QH_STARTUP_TRACE {"event":"user_text","elapsed_ms":1}
QH_STARTUP_TRACE {"event":"input","elapsed_ms":2}
QH_STARTUP_TRACE {"event":"bot_ready"}
QH_STARTUP_TRACE {"event":"interactive","elapsed_ms":null}
QH_STARTUP_TRACE {"event":"first_paint","elapsed_ms":-1}
QH_STARTUP_TRACE {"event":"process_start","elapsed_ms":0}
QH_STARTUP_TRACE {"event":"window_shown","elapsed_ms":12.75,"counters":{"db_open":1}}
`
	ch := make(chan traceMark, 16)
	scanMarks(strings.NewReader(input), ch)
	first, second := <-ch, <-ch
	_, more := <-ch
	if first.Event != "process_start" || *first.MS != 0 || second.Event != "window_shown" || *second.MS != 12.75 || second.Counters["db_open"] != 1 || more {
		t.Fatal("启动事件筛选或时长错误")
	}
}

func TestStartupIdleCounters(t *testing.T) {
	prior := stage
	t.Cleanup(func() { stage = prior })
	for _, tc := range []struct {
		name, event, counter string
		value                int64
		fail                 bool
	}{
		{"恢复早于全局迁移", "recovery_done", "migration", 0, false},
		{"全局数据库已就绪", "bot_ready", "migration", 1, false},
		{"遗漏迁移", "bot_ready", "migration", 0, true},
		{"额外打开", "interactive", "db_open", 2, true},
		{"打开工作区", "recovery_done", "engine_open", 1, true},
		{"执行了 Git 命令", "interactive", "git_command", 1, true},
		{"恢复出错", "recovery_done", "recovery_errors", 1, true},
		{"只读次数不足", "recovery_done", "db_readonly_open", 49, true},
		{"缺少计数器", "bot_ready", "runner_new", -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := map[string]int64{
				"db_readonly_open": 50, "db_open": 1, "migration": 1, "engine_open": 0,
				"runner_new": 0, "git_validate": 0, "git_status": 0, "git_command": 0, "recovery_errors": 0,
			}
			if tc.value < 0 {
				delete(c, tc.counter)
			} else {
				c[tc.counter] = tc.value
			}
			s := startupSample{count: 50, ms: map[string]float64{}, marks: make(chan traceMark, 1)}
			s.marks <- traceMark{Event: tc.event, MS: new(float64), Counters: c}
			close(s.marks)
			defer func() {
				failure := recover()
				if (failure != nil) != tc.fail || failure != nil && failure != stage {
					t.Fatalf("判定错误，阶段 %s", stage)
				}
			}()
			s.readUntil(tc.event)
		})
	}
}
