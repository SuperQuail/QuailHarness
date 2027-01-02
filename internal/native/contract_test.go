package native

import "testing"

func TestEntry(t *testing.T) {
	const launch = "http://127.0.0.1:43123/#workbench/test-token"
	for _, section := range []string{"", "general", "context", "model", "voice", "agent", "environment"} {
		main, panel, err := Entry(launch, section)
		if section == "" {
			section = "general"
		}
		if err != nil || main != launch+"/native" || panel != launch+"/native-settings/"+section {
			t.Errorf("unexpected window routes for %q", section)
		}
	}
	if _, _, err := Entry(launch, "platform"); err != ErrInvalid {
		t.Error("accepted a disabled settings section")
	}
	for _, bad := range []string{
		"https://127.0.0.1:80/#workbench/test", "http://example.org:80/#workbench/test",
		"http://user@127.0.0.1:80/#workbench/test", "http://127.0.0.1:0/#workbench/test",
		"http://127.0.0.1:65536/#workbench/test", "http://127.0.0.1:80/?key=test#workbench/test",
		"http://127.0.0.1:80/#workbench/", launch + "%0A", launch + "/native", launch + "?x",
	} {
		if a, b, err := Entry(bad, ""); err != ErrInvalid || a != "" || b != "" {
			t.Error("invalid launch URL accepted or echoed")
		}
	}
}

type fakeSurface struct {
	Surface
	section string
	closed  string
}

func (f *fakeSurface) OpenSettings(page string) error { f.section = page; return nil }
func (f *fakeSurface) CloseSettings() error           { f.closed = "panel"; return nil }
func (f *fakeSurface) CloseMain() error               { f.closed = "main"; return nil }

func TestWindowIsolation(t *testing.T) {
	f := new(fakeSurface)
	c := &Controller{Surface: f}
	if c.Window("settings.open", "") != nil || f.section != "general" {
		t.Fatal("default section")
	}
	if c.Window("settings.open", "model") != nil || f.section != "model" {
		t.Fatal("switch section")
	}
	if c.Window("settings.open", "../main") != ErrInvalid || c.Window("navigate", "") != ErrInvalid || f.section != "model" || f.closed != "" {
		t.Fatal("invalid request reached surface")
	}
	if c.Window("settings.close", "") != nil || f.closed != "panel" {
		t.Fatal("settings close affected main")
	}
	if c.Window("main.close", "") != nil || f.closed != "main" {
		t.Fatal("main close not dispatched")
	}
}
