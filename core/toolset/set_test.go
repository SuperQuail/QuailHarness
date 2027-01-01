package toolset

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestPresetComposition(t *testing.T) {
	coding := Coding()
	names := coding.Names()
	if len(names) != 9 || !slices.IsSorted(names) {
		t.Fatal(names)
	}
	names[0] = "injected"
	if slices.Contains(coding.Names(), "injected") {
		t.Fatal("mutable selection")
	}
	if !slices.Equal(coding.With(Files).Without("exec_command").Names(), Editor().Names()) {
		t.Fatal("incorrect editor")
	}
	if !slices.Equal(Editor().Without("read_file").With(Files).Names(), Editor().Names()) {
		t.Fatal("order")
	}
	for _, s := range []Set{Only("x"), Only("task_list"), Of("delegation"), Coding().Without("exec_comand").With(Commands), Of("oops")} {
		if s.Validate() == nil {
			t.Error("invalid member accepted")
		}
		if _, err := json.Marshal(s); err == nil {
			t.Error("persisted invalid selection")
		}
	}
}

func TestSetJSON(t *testing.T) {
	for _, s := range []Set{{}, None(), Only(), Of(), ReadOnly(), Coding().Without("read_image")} {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		dst := Coding()
		if err := json.Unmarshal(data, &dst); err != nil {
			t.Fatal(err)
		}
		if dst.IsSet() != s.IsSet() || !slices.Equal(dst.Names(), s.Names()) {
			t.Fatal(string(data))
		}
	}
	var bad Set
	if err := json.Unmarshal([]byte("[\"read_flie\"]"), &bad); err == nil {
		t.Fatal("unknown name")
	}
}
