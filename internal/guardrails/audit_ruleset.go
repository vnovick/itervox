package guardrails

import (
	"fmt"
	"io"
	"regexp"
)

// WriteAuditRuleset writes the audit rule tables to w, one line per rule
// and per shared pattern, so a hash of it changes when a rule's id,
// message, pattern or comment prefixes change, or a rule is added or
// removed. The referee hashes it into its ruleset version. Code a table
// cannot show (a fileKind function, the threshold comparison) is not
// written: the referee's ruleset epoch covers that.
func WriteAuditRuleset(w io.Writer) { writeAuditRuleset(w, lineRules) }

func writeAuditRuleset(w io.Writer, rules []lineRule) {
	for _, r := range rules {
		_, _ = fmt.Fprintf(w, "line\x00%s\x00%s\x00%s\x00%q\x00%t\n", r.ID, r.Message, r.Pattern.String(), r.Comment, r.Prepare != nil)
	}
	for _, re := range []*regexp.Regexp{thresholdKey, commitMessageArg, jsTestFile} {
		_, _ = fmt.Fprintf(w, "regexp\x00%s\n", re.String())
	}
}
