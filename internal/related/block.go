package related

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
)

// Heading opens a run's related-work block.
const Heading = "## Related work"

// intro is the block's one-line header sentence.
const intro = "Other issues in this project that may matter to this one: titles and links only. " +
	"Open one if you need it; ask before changing what another issue owns."

// Bounds of an item's printed fields.
const (
	maxIdentifierBytes = 64
	maxTitleBytes      = 120
	maxStateBytes      = 60
	maxURLBytes        = 200
	maxReasonBytes     = 200
)

// liveNote follows the state of an issue an agent is running for.
const liveNote = "an agent is running"

// Line is the item's line in the block: identifier · title · state (and
// whether an agent is running) · the PR outcome, else the link · why it was
// picked. Titles and links only; every field is redacted and bounded.
func (it Item) Line() string {
	parts := []string{field(it.Identifier, maxIdentifierBytes)}
	if t := field(it.Title, maxTitleBytes); t != "" {
		parts = append(parts, t)
	}
	state := field(it.State, maxStateBytes)
	if it.Live {
		state = strings.TrimPrefix(state+", "+liveNote, ", ")
	}
	if state != "" {
		parts = append(parts, state)
	}
	if pr := it.prText(); pr != "" {
		parts = append(parts, pr)
	} else if u := link(it.URL); u != "" {
		parts = append(parts, u)
	}
	if r := field(it.Reason, maxReasonBytes); r != "" {
		parts = append(parts, r)
	}
	return "- " + strings.Join(parts, " · ")
}

// prText is the item's PR outcome: "PR #87 (merged)", "" without a PR.
func (it Item) prText() string {
	if it.PR == nil {
		return ""
	}
	state := field(it.PR.State, maxStateBytes)
	if it.PR.Number > 0 {
		return strings.TrimSuffix(fmt.Sprintf("PR #%d (%s)", it.PR.Number, state), " ()")
	}
	if u := link(it.PR.URL); u != "" {
		return strings.TrimSpace("PR " + u + " " + parenthesized(state))
	}
	return ""
}

// parenthesized is "(s)", or "" for an empty s.
func parenthesized(s string) string {
	if s == "" {
		return ""
	}
	return "(" + s + ")"
}

// field is s redacted, on one line, cut to max bytes.
func field(s string, max int) string {
	s = oneLine(logging.RedactString(s))
	if len(s) <= max {
		return s
	}
	const ellipsis = "…"
	return cutBytes(s, max-len(ellipsis)) + ellipsis
}

// link is u when it is an http(s) URL that fits, else "".
func link(u string) string {
	u = strings.TrimSpace(logging.RedactString(u))
	web := strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
	if !web || len(u) > maxURLBytes || strings.ContainsAny(u, " \t\r\n") {
		return ""
	}
	return u
}

// Block is a run's related-work block.
type Block struct {
	// Text is the whole block, "" when it has no items.
	Text string
	// Items are the items the block carries, in order.
	Items []Item
}

// NewBlock renders items, in order, while the block stays within
// budgetTokens (memory.ApproxTokens); an item whose line does not fit ends
// the block. No item fits, or none was given: an empty block.
func NewBlock(items []Item, budgetTokens int) Block {
	head := Heading + "\n" + intro + "\n"
	text := head
	var kept []Item
	for _, it := range items {
		next := text + "\n" + it.Line()
		if memory.ApproxTokens(next) > budgetTokens {
			break
		}
		text, kept = next, append(kept, it)
	}
	if len(kept) == 0 {
		return Block{}
	}
	return Block{Text: text, Items: kept}
}

// IDs are the identifiers of the block's items, in order.
func (b Block) IDs() []string {
	if len(b.Items) == 0 {
		return nil
	}
	ids := make([]string, len(b.Items))
	for i, it := range b.Items {
		ids[i] = it.Identifier
	}
	return ids
}

// Binding is the Liquid `related` object. `{{ related }}` prints the whole
// block, `{{ related.list }}` just its item lines and `related.ids` names the
// items. A template that prints `related` places the block itself, and the
// daemon then adds none of its own.
type Binding struct {
	Block string   `liquid:"block"`
	List  string   `liquid:"list"`
	IDs   []string `liquid:"ids"`
}

// String is what `{{ related }}` prints.
func (b Binding) String() string { return b.Block }

// Binding returns the block's Liquid binding (empty strings and no ids for
// an empty block).
func (b Block) Binding() Binding {
	lines := make([]string, len(b.Items))
	for i, it := range b.Items {
		lines[i] = it.Line()
	}
	return Binding{Block: b.Text, List: strings.Join(lines, "\n"), IDs: slices.Clone(b.IDs())}
}

// placesRelatedRe matches a Liquid output tag that prints the related object
// or one of its fields: `{{ related }}`, `{{- related.list -}}`,
// `{{ related | strip }}`.
var placesRelatedRe = regexp.MustCompile(`\{\{-?\s*related\s*(?:[.\[|}-]|$)`)

// TemplatePlacesRelated reports whether any of the templates prints the
// related object itself, in which case no automatic block is added.
func TemplatePlacesRelated(templates ...string) bool {
	return slices.ContainsFunc(templates, placesRelatedRe.MatchString)
}
