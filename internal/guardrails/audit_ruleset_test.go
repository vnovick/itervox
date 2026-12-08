package guardrails

import (
	"bytes"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestWriteAuditRulesetChangesWithRules: editing a rule's pattern, id,
// message or comment prefixes, or adding or removing a rule, changes what
// WriteAuditRuleset writes (and so the referee's ruleset version).
func TestWriteAuditRulesetChangesWithRules(t *testing.T) {
	render := func(rs []lineRule) string {
		var b bytes.Buffer
		writeAuditRuleset(&b, rs)
		return b.String()
	}
	same := render(lineRules)
	var b bytes.Buffer
	WriteAuditRuleset(&b)
	assert.Equal(t, same, b.String())
	assert.Equal(t, same, render(slices.Clone(lineRules)), "deterministic")

	edits := map[string]func([]lineRule) []lineRule{
		"pattern": func(rs []lineRule) []lineRule { rs[0].Pattern = regexp.MustCompile(`\bt\.Skip\(`); return rs },
		"id":      func(rs []lineRule) []lineRule { rs[1].ID = "js_skip2"; return rs },
		"message": func(rs []lineRule) []lineRule { rs[2].Message += "!"; return rs },
		"comment": func(rs []lineRule) []lineRule { rs[3].Comment = []string{"//"}; return rs },
		"removed": func(rs []lineRule) []lineRule { return rs[1:] },
		"added":   func(rs []lineRule) []lineRule { return append(rs, rs[0]) },
	}
	for name, edit := range edits {
		assert.NotEqual(t, same, render(edit(slices.Clone(lineRules))), name)
	}
}
