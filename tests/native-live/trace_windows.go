package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type traceMark struct {
	Event    string           `json:"event"`
	MS       *float64         `json:"elapsed_ms"`
	Counters map[string]int64 `json:"counters"`
}

var milestones = []string{"process_start", "native_ready", "catalog_ready", "http_ready", "window_created", "window_shown", "first_paint", "composer_ready", "sidebar_ready", "settings_ready", "bot_ready", "interactive", "recovery_done", "shutdown"}
var observations = []string{
	"visible", "input", "send_enabled", "home", "history_first", "history_second", "history_return",
	"uia_find_entry", "uia_set_value", "uia_read_value", "uia_find_send",
	"uia_invoke_first", "uia_wait_first", "uia_invoke_second", "uia_wait_second", "uia_invoke_return", "uia_wait_return",
}

// Never echo raw stderr, unknown events, paths, URLs or application errors.
func scanMarks(r io.Reader, ch chan<- traceMark) {
	defer close(ch)
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		b, ok := bytes.CutPrefix(scan.Bytes(), []byte("QH_STARTUP_TRACE "))
		var m traceMark
		if ok && json.Unmarshal(b, &m) == nil && slices.Contains(milestones, m.Event) && m.MS != nil && *m.MS >= 0 {
			ch <- m
		}
	}
}

type startupSample struct {
	a     *automation
	count int
	marks chan traceMark
	ms    map[string]float64
}

// Never inherit arbitrary parent handles (especially the kill-on-close Job).
func (s *startupSample) create(exe, cmd string, si windows.StartupInfo, env []uint16, flags uint32, child *windows.ProcessInformation) func() {
	stage = "创建只继承私有管道和空设备的测试进程"
	r, w, err := os.Pipe()
	check(err == nil)
	defer w.Close()
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	check(err == nil)
	defer null.Close()
	h := [2]windows.Handle{windows.Handle(null.Fd()), windows.Handle(w.Fd())}
	for _, handle := range h {
		check(windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT) == nil)
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	check(err == nil)
	defer attrs.Delete()
	check(attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&h[0]), unsafe.Sizeof(h)) == nil)
	ex := windows.StartupInfoEx{StartupInfo: si, ProcThreadAttributeList: attrs.List()}
	ex.Cb, ex.Flags = uint32(unsafe.Sizeof(ex)), windows.STARTF_USESTDHANDLES
	ex.StdInput, ex.StdOutput, ex.StdErr = h[0], h[0], h[1]
	trace, err := windows.UTF16FromString("QH_STARTUP_TRACE=1")
	check(err == nil)
	env = append(append(env[:len(env)-1], trace...), 0)
	s.marks = make(chan traceMark, len(milestones))
	go scanMarks(r, s.marks)
	err = windows.CreateProcess(wide(exe), wide(cmd), nil, nil, true, flags|windows.EXTENDED_STARTUPINFO_PRESENT, &env[0], wide(root), &ex.StartupInfo, child)
	check(err == nil)
	return func() { r.Close() }
}

func (s *startupSample) readUntil(events ...string) {
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	for _, event := range events {
		stage = "核实计时事件 " + event
		for {
			if _, ok := s.ms[event]; ok {
				break
			}
			select {
			case m, ok := <-s.marks:
				check(ok)
				_, duplicate := s.ms[m.Event]
				check(!duplicate)
				s.ms[m.Event] = *m.MS
				if m.Event == "interactive" || m.Event == "recovery_done" || m.Event == "bot_ready" {
					// The global Bot always opens its own SQLite store. Its migration
					// may still be in flight when the catalog scan finishes.
					for _, key := range []string{"migration", "db_open"} {
						v, present := m.Counters[key]
						stage = "仅允许全局 Bot 数据库 " + key
						check(present && v >= 0 && v <= 1 && (m.Event != "bot_ready" || v == 1))
					}
					for _, key := range []string{"engine_open", "runner_new", "git_validate", "git_status", "git_command", "recovery_errors"} {
						v, present := m.Counters[key]
						stage = "空闲启动计数 " + key
						check(present && v == 0)
					}
					stage = "核实计时事件 " + event
					if m.Event == "recovery_done" {
						check(m.Counters["db_readonly_open"] >= int64(s.count))
					}
				}
			case <-timer.C:
				panic(stage)
			}
		}
	}
}
