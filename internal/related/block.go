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

// Clean returns the item as the block prints it: each field redacted, on
// one line and bounded; a link that is not an http(s) URL with a host
// dropped (research cleans the same data the same way). Line and the
// dashboard's related route both show this form.
func (it Item) Clean() Item {
	c := it
	c.Identifier = field(it.Identifier, maxIdentifierBytes)
	c.Title = field(it.Title, maxTitleBytes)
	c.State = field(it.State, maxStateBytes)
	c.URL = link(it.URL)
	c.Reason = field(it.Reason, maxReasonBytes)
	if it.PR != nil {
		pr := *it.PR
		pr.URL, pr.State = link(pr.URL), field(pr.State, maxStateBytes)
		c.PR = &pr
	}
	return c
}

// Line is the item's line in the block: identifier · title · state (and
// whether an agent is running) · the PR outcome, else the link · why it was
// picked. Titles and links only; every field is redacted and bounded.
func (it Item) Line() string {
	c := it.Clean()
	parts := []string{c.Identifier}
	if c.Title != "" {
		parts = append(parts, c.Title)
	}
	state := c.State
	if c.Live {
		state = strings.TrimPrefix(state+", "+liveNote, ", ")
	}
	if state != "" {
		parts = append(parts, state)
	}
	if pr := c.prText(); pr != "" {
		parts = append(parts, pr)
	} else if c.URL != "" {
		parts = append(parts, c.URL)
	}
	if c.Reason != "" {
		parts = append(parts, c.Reason)
	}
	return "- " + strings.Join(parts, " · ")
}

// prText is a cleaned item's PR outcome: "PR #87 (merged)", "" without a
// PR.
func (it Item) prText() string {
	if it.PR == nil {
		return ""
	}
	if it.PR.Number > 0 {
		return strings.TrimSuffix(fmt.Sprintf("PR #%d (%s)", it.PR.Number, it.PR.State), " ()")
	}
	if it.PR.URL != "" {
		return strings.TrimSpace("PR " + it.PR.URL + " " + parenthesized(it.PR.State))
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

// field is s redacted, on one line (logging.OneLine: no control
// characters), cut to max bytes.
func field(s string, max int) string {
	s = logging.OneLine(logging.RedactString(s))
	if len(s) <= max {
		return s
	}
	const ellipsis = "…"
	return cutBytes(s, max-len(ellipsis)) + ellipsis
}

// link is u, redacted, when it is an http(s) URL with a host
// (logging.WebLink) that fits, else "".
func link(u string) string {
	if u = logging.WebLink(logging.RedactString(u)); len(u) > maxURLBytes {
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

// Binding returns the block's Liquid binding: empty strings and an empty
// (never nil) id list for an empty block, so every field is always bound.
func (b Block) Binding() Binding {
	lines := make([]string, len(b.Items))
	for i, it := range b.Items {
		lines[i] = it.Line()
	}
	ids := append([]string{}, b.IDs()...)
	return Binding{Block: b.Text, List: strings.Join(lines, "\n"), IDs: ids}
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
