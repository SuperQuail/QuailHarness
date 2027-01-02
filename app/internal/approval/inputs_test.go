package approval

import (
	"slices"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestSessionInputsKeepLegacyAttachmentBoundariesLocal(t *testing.T) {
	const prompt = "review"
	const full = "review\nThis text was attached in one turn and typed in another."
	size := len(prompt)
	turns := []Turn{{ID: "a"}, {ID: "b"}, {ID: "active"}}
	for i := range turns {
		turns[i].Input.Role = "user"
	}
	turns[0].Timeline = []Append{{Text: full, UserTextBytes: &size}}
	messages := []core.Message{
		{RunID: "a", Role: "user", Seq: 1, Text: "first"},
		{RunID: "a", Role: "assistant", Seq: 2, Text: "previous response"},
		{RunID: "b", Role: "user", Seq: 3, Text: "second"},
	}
	log := []UserInput{{Text: full, Seq: 1}, {Text: full, Seq: 3}}
	a, err := SessionInputs("active", 3, messages, turns, log, func(string) ([]string, error) {
		t.Fatal("read a committed or current frame")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Active = []string{"按这个方案做"}
	users, _ := a.Project()
	var texts []string
	for _, item := range users.Items {
		texts = append(texts, item.Text)
		if item.PlanReference != "" {
			t.Fatal("plan was no longer adjacent", item)
		}
	}
	if !slices.Equal(texts, []string{"first", prompt, "second", full, "按这个方案做"}) {
		t.Fatal(texts)
	}
}

func TestSessionInputsRecoverOnlyUserTextInOrder(t *testing.T) {
	turns := []Turn{{ID: "one"}, {ID: "pending", TaskID: "task"}, {ID: "stopped", UserStopped: true}, {ID: "two"}}
	for i := range turns {
		turns[i].Input.Role = "user"
	}
	turns[1].Input.Text = "unfinished"
	turns[2].Input.Text = "stopped content"
	const text = "do not change settings"
	n := len(text)
	turns[1].Timeline = []Append{{Text: text + "\nattachment", UserTextBytes: &n}}
	messages := []core.Message{{RunID: "one", Role: "user", Seq: 1, Text: "first"}, {RunID: "two", Role: "user", Seq: 3, Text: "last"}}
	a, err := SessionInputs("current", 4, messages, turns, nil, func(id string) ([]string, error) {
		if id != "task" {
			t.Fatalf("unexpected frame %s", id)
		}
		return []string{text + "\nattachment"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	users, _ := a.Project()
	var texts []string
	for _, item := range users.Items {
		texts = append(texts, item.Text)
	}
	if !slices.Equal(texts, []string{"first", "unfinished", text, "last"}) {
		t.Fatal(texts)
	}
}
