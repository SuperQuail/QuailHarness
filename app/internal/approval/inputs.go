package approval

import (
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// Turn is the user-input projection of a durable run. Successful inputs
// may live in the transcript. Neither model replies nor tool results are
// decoded from run state.
type Turn struct {
	ID, SessionID, TaskID, State string
	ChildConversation            bool
	FailedInputs                 []string
	ApprovalProgress             *Progress
	Started                      time.Time
	UserStopped                  bool
	UserTextBytes                *int
	Input                        struct {
		Role, Text string
		Seq        int64
	}
	Timeline []Append
}

type Append struct {
	Text          string
	UserTextBytes *int
}

// TypedText uses the boundary recorded at submission. Delimiters in an
// attachment or the user's prompt are not a reliable substitute.
func TypedText(text string, size *int) string {
	if size == nil {
		return text
	}
	if *size < 0 || *size > len(text) || !utf8.ValidString(text[:*size]) {
		return ""
	}
	return text[:*size]
}

// Appends includes answers to questions, even when they never enter the
// inbox. An inbox copy of the same attachment must not reintroduce its body.
func Appends(items []Append, consumed []string) []string {
	var texts []string
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		seen[item.Text] = true
		if text := TypedText(item.Text, item.UserTextBytes); text != "" {
			texts = append(texts, text)
		}
	}
	for _, text := range consumed {
		if text != "" && !seen[text] {
			texts = append(texts, text)
		}
	}
	return texts
}

// SessionInputs joins user instructions in turn order. Frame inputs are
// needed only for unfinished turns. The callback reads the same snapshot.
func SessionInputs(current string, lastSeq int64, messages []core.Message, turns []Turn, log []UserInput, frame func(string) ([]string, error)) (TaskAuthorization, error) {
	auth := TaskAuthorization{Current: current, previous: previousTurn(current, turns), Plans: make(map[int64]string)}
	typed := make(map[string]string)
	for _, in := range log {
		if in.RunID != "" {
			typed[in.RunID] = in.Text
		}
	}
	boundaries := make(map[string]*int)
	stopped := make(map[string]bool)
	for _, turn := range turns {
		if turn.UserStopped || turn.State == "Cancelled" || turn.State == "Unknown" || turn.ChildConversation {
			stopped[turn.ID] = true
		}
		if turn.UserTextBytes != nil {
			boundaries[turn.ID] = turn.UserTextBytes
		}
	}
	committed := make(map[string]int64)
	owners := make(map[int64]string)
	for _, m := range messages {
		if m.RunID == current || stopped[m.RunID] {
			continue
		}
		switch m.Role {
		case "assistant":
			auth.Plans[m.Seq], auth.Plans[-1] = m.Text, m.Text
		case "user":
			// A branch can end immediately after a user message.
			delete(auth.Plans, -1)
			committed[m.RunID] = m.Seq
			owners[m.Seq] = m.RunID
			text, ok := typed[m.RunID]
			if !ok {
				text = TypedText(m.Text, boundaries[m.RunID])
			}
			if text != "" {
				auth.Prior = append(auth.Prior, UserInput{Text: text, Seq: m.Seq, RunID: m.RunID})
			}
		}
	}

	// An uncommitted turn belongs immediately before the next transcript
	// turn, or after the last one. Find those anchors without reading replies.
	nextSeq := lastSeq + 1
	anchors := make([]int64, len(turns))
	for i := len(turns) - 1; i >= 0; i-- {
		if seq, ok := committed[turns[i].ID]; ok {
			nextSeq = seq
		}
		anchors[i] = nextSeq
	}
	// Old logs can contain the full uploaded text. Match it only within
	// its own turn. Another turn may have typed that very string verbatim.
	legacy := make(map[UserInput]string)
	var pending []UserInput
	for i, turn := range turns {
		if turn.ID == current || stopped[turn.ID] || turn.Input.Role != "user" {
			continue
		}
		seq := anchors[i]
		for _, item := range turn.Timeline {
			if item.UserTextBytes != nil {
				legacy[UserInput{Text: item.Text, Seq: seq}] = TypedText(item.Text, item.UserTextBytes)
			}
		}
		if _, ok := committed[turn.ID]; ok {
			continue
		}
		if text := TypedText(turn.Input.Text, turn.UserTextBytes); text != "" {
			pending = append(pending, UserInput{Text: text, Seq: seq, RunID: turn.ID})
		}
		consumed, err := frame(turn.TaskID)
		if err != nil {
			return TaskAuthorization{}, err
		}
		for _, text := range Appends(turn.Timeline, append(consumed, turn.FailedInputs...)) {
			pending = append(pending, UserInput{Text: text, Seq: seq, RunID: turn.ID, Correction: true})
		}
	}
	// Project sorts stably by sequence. Uncommitted runs precede the
	// committed input at their anchor, followed by its corrections.
	auth.Prior = append(pending, auth.Prior...)
	for _, in := range log {
		if in.RunID != "" {
			continue
		}
		if text, ok := legacy[in]; ok {
			in.Text = text
		}
		if in.Text != "" {
			in.RunID, in.Correction = owners[in.Seq], true
			auth.Prior = append(auth.Prior, in)
		}
	}
	// Only an immediately preceding assistant response may be referenced
	// by a new confirmation. Do not cross a failed or stopped turn.
	blocked := make(map[string]bool)
	for i := 1; i < len(turns); i++ {
		if _, ok := committed[turns[i-1].ID]; !ok {
			blocked[turns[i].ID] = true
		}
	}
	if blocked[current] {
		delete(auth.Plans, -1)
	}
	for i, in := range auth.Prior {
		if blocked[in.RunID] && ConfirmsPlan(in.Text) {
			auth.Prior[i].planBlocked = true
		}
	}
	return auth, nil
}
