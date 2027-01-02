package core_test

import (
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestUnwrapJSONBlock(t *testing.T) {
	const doc = "{\"text\":\"```\"}"
	for _, s := range []string{
		"```json\n" + doc + "\n```",
		" \n```\r\n" + doc + "\r\n```\t",
	} {
		if got := core.UnwrapJSONBlock(s); got != doc {
			t.Fatalf("unwrapped %q as %q", s, got)
		}
	}
	for _, s := range []string{
		" " + doc + " ", "prose\n```json\n{}\n```", "```json\n{}\n```\nprose",
		"```json{}\n```", "```JSON\n{}\n```", "```js\n{}\n```", "```\n{}```",
		"```json\n{}\n```\n```json\n{}\n```", "```\n{}\n  ``` \n{}\n```",
		"```json\n```json\n{}\n```",
	} {
		if got := core.UnwrapJSONBlock(s); got != s {
			t.Fatalf("unexpectedly unwrapped %q as %q", s, got)
		}
	}
}
