package approval

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/superquail/quailharness/core"
)

var errOutput = errors.New("approval review output is invalid")

type verdict struct {
	Decision, Risk, Reason, ReasonCode string
	EvidenceID                         string
}

// parseVerdict accepts one verdict. Only inspect can carry an evidence selector. It walks JSON tokens itself so
// duplicate keys, trailing text, nesting and non-string values are rejected.
func parseVerdict(text string) (v verdict, err error) {
	s := strings.TrimSpace(core.UnwrapJSONBlock(text))
	if s == "" {
		return verdict{}, errOutput
	}
	decoder := json.NewDecoder(strings.NewReader(s))
	token, tokenErr := decoder.Token()
	if tokenErr != nil {
		return verdict{}, errOutput
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return verdict{}, errOutput
	}
	fields := make(map[string]json.RawMessage, 3)
	for decoder.More() {
		keyToken, keyErr := decoder.Token()
		key, ok := keyToken.(string)
		if keyErr != nil || !ok {
			return verdict{}, errOutput
		}
		if _, duplicate := fields[key]; duplicate {
			return verdict{}, errOutput
		}
		var value json.RawMessage
		if decodeErr := decoder.Decode(&value); decodeErr != nil {
			return verdict{}, errOutput
		}
		switch key {
		case "decision", "risk", "reason", "evidenceId", "reasonCode":
		default:
			return verdict{}, errOutput
		}
		fields[key] = value
	}
	closeToken, closeErr := decoder.Token()
	if closeErr != nil {
		return verdict{}, errOutput
	}
	if delim, ok := closeToken.(json.Delim); !ok || delim != '}' {
		return verdict{}, errOutput
	}
	if _, tailErr := decoder.Token(); !errors.Is(tailErr, io.EOF) {
		return verdict{}, errOutput
	}

	if json.Unmarshal(fields["decision"], &v.Decision) != nil || json.Unmarshal(fields["risk"], &v.Risk) != nil || json.Unmarshal(fields["reason"], &v.Reason) != nil || strings.TrimSpace(v.Reason) == "" || len(v.Reason) > 1000 {
		return verdict{}, errOutput
	}
	if code, ok := fields["reasonCode"]; ok {
		if json.Unmarshal(code, &v.ReasonCode) != nil || !validCode(v.ReasonCode) {
			return verdict{}, errOutput
		}
	}
	if v.Risk != "low" && v.Risk != "medium" && v.Risk != "high" {
		return verdict{}, errOutput
	}
	id, hasSelector := fields["evidenceId"]
	if hasSelector != (v.Decision == "inspect") {
		return verdict{}, errOutput
	}
	switch v.Decision {
	case "allow":
		if v.Risk == "high" {
			return verdict{}, errOutput
		}
	case "ask", "deny":
	case "inspect":
		// IDs are local to this prompt. Never interpret model output as a path.
		if json.Unmarshal(id, &v.EvidenceID) != nil || len(v.EvidenceID) != 2 ||
			v.EvidenceID[0] != 'E' || v.EvidenceID[1] < '1' || v.EvidenceID[1] > '9' {
			return verdict{}, errOutput
		}
	default:
		return verdict{}, errOutput
	}
	return v, nil
}

func validCode(s string) bool {
	switch s {
	case "routine", "scope_unclear", "additional_consent", "destructive_change", "external_access", "sensitive_data", "insufficient_evidence", "prohibited":
		return true
	}
	return false
}
