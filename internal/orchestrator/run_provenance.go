package orchestrator

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/rules"
)

// Run provenance (#186): which prompt version produced a run, and what
// operators told it while it ran. Both end up on the run's CompletedRun.
//
// The prompt digest is computed by startRun (event loop) and stored on the
// RunEntry next to RulesHash; delivered steering messages are appended to
// the RunEntry by the EventSessionMessageDelivered handler. recordHistory
// copies both onto CompletedRun, so history is still written only by the
// event loop. Only hashes are kept, never prompt text: history stays small
// and a secret pasted into a SOUL.md or a rule does not spread into it.

// promptDigestVersion prefixes the digest input so a future change to the
// canonical form cannot collide with digests computed by this one.
const promptDigestVersion = "itervox-prompt-digest/v1"

// promptPartDigestLen is the hex length kept for each per-component digest.
// The parts only answer "which component changed between two versions", so a
// 64-bit prefix is plenty; the combined PromptDigest keeps all 256 bits.
const promptPartDigestLen = 16

// PromptDigestShortLen is the length of the short form shown in the
// dashboard and accepted (as a minimum useful prefix) by the history filter.
const PromptDigestShortLen = 12

// PromptParts are the per-component digests of a run's prompt version
// (#186): truncated SHA-256 hex of each component's canonical bytes, "" for
// a component the run did not have. Hashes only — never the text.
type PromptParts struct {
	Soul         string `json:"soul,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	Rules        string `json:"rules,omitempty"`
	// Memory is the digest of the run's `## Memory` block (#202).
	Memory string `json:"memory,omitempty"`
	// Playbook is the digest of the run's `## Playbook` block (#218).
	Playbook string `json:"playbook,omitempty"`
	// Task is the digest of the run's `## Task instructions` block (#251).
	Task string `json:"task,omitempty"`
	// Pack is the digest of the run's pack provenance (name@version and
	// lock hash, docs/design/packs.md §8).
	Pack string `json:"pack,omitempty"`
	// Skills is the digest of the run's `## Skills` block (packs §5.2).
	Skills string `json:"skills,omitempty"`
	// Knowledge is the digest of the approved project brief the run was
	// given (the project brief); the per-issue goal chain is not part of it.
	Knowledge string `json:"knowledge,omitempty"`
	// Related is the digest of the run's `## Related work` block
	// (docs/design/manager.md §3).
	Related  string `json:"related,omitempty"`
	Template string `json:"template,omitempty"`
}

// promptComponents are the inputs of a run's prompt version.
type promptComponents struct {
	soul, instructions, template string
	rules                        rules.Set
	memory                       memory.Selection
	// playbook is the run's `## Playbook` block (#218), "" for none.
	playbook string
	// task is the run's `## Task instructions` block (#251), "" for none.
	task string
	// pack is the run's pack provenance, "name@version\n<lock hash>", ""
	// for a profile from no pack (docs/design/packs.md §8).
	pack string
	// skills is the run's `## Skills` block (packs §5.2: an inlined pack's
	// skills), "" for none.
	skills string
	// knowledge is the approved project brief as the run's prompt carries
	// it (knowledge.PromptBrief), "" for none.
	knowledge string
	// related is the run's `## Related work` block (manager.md §3), "" for
	// none.
	related string
}

// writeField writes a length-prefixed field: an 8-byte big-endian length,
// then the bytes. Length prefixes make the concatenation unambiguous ("ab"+"c"
// and "a"+"bc" hash differently).
func writeField(h hash.Hash, b []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	h.Write(n[:])
	h.Write(b)
}

// canonicalRules serializes the resolved rule set independent of layer
// order: the rules sorted by id, each as its id, severity and text (what the
// prompt's rules block carries). The layer a rule came from is left out: a
// rule moved between layers unchanged gives the run the same prompt.
func canonicalRules(set rules.Set) []byte {
	if len(set.Rules) == 0 {
		return nil
	}
	sorted := slices.Clone(set.Rules)
	slices.SortFunc(sorted, func(a, b rules.Effective) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Severity, b.Severity), cmp.Compare(a.Text, b.Text))
	})
	var b strings.Builder
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(sorted)))
	b.Write(n[:])
	for _, r := range sorted {
		for _, f := range []string{r.ID, string(r.Severity), r.Text} {
			binary.BigEndian.PutUint64(n[:], uint64(len(f)))
			b.Write(n[:])
			b.WriteString(f)
		}
	}
	return []byte(b.String())
}

// canonicalMemory serializes the run's memory selection independent of
// rank order and file: the entries sorted by id, each as its id, type and
// text (what the prompt's memory block carries). Usage counters and
// timestamps are left out, so a run that only bumps them does not change
// the version. nil for an empty selection.
func canonicalMemory(sel memory.Selection) []byte {
	if len(sel.Entries) == 0 {
		return nil
	}
	sorted := slices.Clone(sel.Entries)
	slices.SortFunc(sorted, func(a, b memory.Entry) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Type, b.Type), cmp.Compare(a.Text, b.Text))
	})
	var b strings.Builder
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(sorted)))
	b.Write(n[:])
	for _, e := range sorted {
		for _, f := range []string{e.ID, string(e.Type), e.Text} {
			binary.BigEndian.PutUint64(n[:], uint64(len(f)))
			b.Write(n[:])
			b.WriteString(f)
		}
	}
	return []byte(b.String())
}

// partDigest is the short digest of one component; "" when it is empty.
func partDigest(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:promptPartDigestLen]
}

// digestField is one tagged component of the digest input.
type digestField struct {
	tag  string
	body []byte
}

// digest returns the run's prompt-version digest (64 hex chars) and its
// per-component digests. The digest is SHA-256 over a versioned,
// length-prefixed concatenation of SOUL.md, INSTRUCTIONS.md, the canonical
// rule set, the canonical memory selection (#202), the playbook block (#218),
// the task instructions block (#251), the pack provenance (packs §8), the
// `## Skills` block (packs §5.2), the approved project brief, the
// `## Related work` block (manager.md §3) and the prompt template source, in
// that order. The memory, playbook, task, pack, skills, knowledge and
// related fields are written only when the run has them, so a run without
// them keeps the digest it had before they existed.
func (c promptComponents) digest() (string, PromptParts) {
	soul, instructions, template := []byte(c.soul), []byte(c.instructions), []byte(c.template)
	ruleBytes, memBytes, pbBytes := canonicalRules(c.rules), canonicalMemory(c.memory), []byte(c.playbook)
	taskBytes, packBytes, skillBytes, knowledgeBytes := []byte(c.task), []byte(c.pack), []byte(c.skills), []byte(c.knowledge)
	relatedBytes := []byte(c.related)
	fields := []digestField{{"soul", soul}, {"instructions", instructions}, {"rules", ruleBytes}}
	if len(memBytes) > 0 {
		fields = append(fields, digestField{"memory", memBytes})
	}
	if len(pbBytes) > 0 {
		fields = append(fields, digestField{"playbook", pbBytes})
	}
	if len(taskBytes) > 0 {
		fields = append(fields, digestField{"task", taskBytes})
	}
	if len(packBytes) > 0 {
		fields = append(fields, digestField{"pack", packBytes})
	}
	if len(skillBytes) > 0 {
		fields = append(fields, digestField{"skills", skillBytes})
	}
	if len(knowledgeBytes) > 0 {
		fields = append(fields, digestField{"knowledge", knowledgeBytes})
	}
	if len(relatedBytes) > 0 {
		fields = append(fields, digestField{"related", relatedBytes})
	}
	fields = append(fields, digestField{"template", template})
	h := sha256.New()
	writeField(h, []byte(promptDigestVersion))
	for _, f := range fields {
		writeField(h, []byte(f.tag))
		writeField(h, f.body)
	}
	return hex.EncodeToString(h.Sum(nil)), PromptParts{
		Soul:         partDigest(soul),
		Instructions: partDigest(instructions),
		Rules:        partDigest(ruleBytes),
		Memory:       partDigest(memBytes),
		Playbook:     partDigest(pbBytes),
		Task:         partDigest(taskBytes),
		Pack:         partDigest(packBytes),
		Skills:       partDigest(skillBytes),
		Knowledge:    partDigest(knowledgeBytes),
		Related:      partDigest(relatedBytes),
		Template:     partDigest(template),
	}
}

// runPromptComponents gathers what a run of entry's profile is prompted
// with, the way runWorker assembles it: the profile's SOUL.md and
// INSTRUCTIONS.md, the run's resolved rules and memory, and the WORKFLOW.md
// body — or agent.reviewer_prompt for a reviewer run when one is
// configured — plus the run's task instructions block (#251, "" for none).
// Event loop only (startRun); Profiles and ReviewerProfile are cfgMu fields.
func (o *Orchestrator) runPromptComponents(entry *RunEntry, set rules.Set, mem memory.Selection, pb, task string) promptComponents {
	if o == nil || o.cfg == nil || entry == nil {
		return promptComponents{rules: set, memory: mem, playbook: pb, task: task}
	}
	o.cfgMu.RLock()
	defer o.cfgMu.RUnlock()
	c := profilePromptComponents(o.cfg, entry.ProfileName, entry.Backend, entry.Kind == "reviewer", set, mem, pb)
	c.task = task
	return c
}

// profilePromptComponents is what a run of profile is prompted with under
// cfg: its SOUL.md and INSTRUCTIONS.md, the resolved rules and memory, its
// playbook block (#218, "" for none), and the
// WORKFLOW.md body — or agent.reviewer_prompt for a reviewer when one is
// configured. startRun (via runPromptComponents, under cfgMu) and
// ComposeEvalPrompt (#201, a loaded config nobody else holds) share it, so
// an eval and a dispatched run of one prompt version get one digest.
func profilePromptComponents(cfg *config.Config, profile, backend string, reviewerRun bool, set rules.Set, mem memory.Selection, pb string) promptComponents {
	c := promptComponents{rules: set, memory: mem, playbook: pb, template: cfg.PromptTemplate}
	if p, ok := cfg.Agent.Profiles[profile]; ok && profile != "" {
		c.soul, c.instructions = p.Soul, p.Instructions
		c.skills = packSkillsBlock(cfg.Packs, profile, p, backend)
	}
	if rp, ok := cfg.PackForProfile(profile); ok {
		c.pack = rp.Ref() + "\n" + rp.LockHash
	}
	if (reviewerRun || isReviewerProfile(cfg, profile)) && cfg.Agent.ReviewerPrompt != "" {
		c.template = cfg.Agent.ReviewerPrompt
	}
	return c
}

// Steering history bounds (#186). A run keeps at most maxRunSteers
// delivered operator messages (the newest; SteersDropped counts the rest),
// each redacted and then cut to maxRunSteerBytes. With the 200-run history
// ring that bounds steering history at ~4 MiB in the worst case.
const (
	maxRunSteers     = 20
	maxRunSteerBytes = 1024
)

// RunSteer is one operator message delivered to a run (#178) as kept in its
// history (#186). Text is redacted and bounded.
type RunSteer struct {
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Delivery is SteeringLive or SteeringResume.
	Delivery string `json:"delivery"`
}

// boundUTF8 cuts s to at most max bytes on a rune boundary, ending in an
// ellipsis when it was cut.
func boundUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	const ellipsis = "…"
	cut := max - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}

// sanitizeSteerText redacts a delivered message and then bounds it.
func sanitizeSteerText(text string) string {
	return boundUTF8(strings.TrimSpace(logging.RedactString(text)), maxRunSteerBytes)
}

// appendRunSteers records delivered messages on the run they reached. The
// slice is replaced, never appended to in place, so a copy taken before
// (a stall exit, a snapshot) is never written through. Event loop only.
func appendRunSteers(entry *RunEntry, texts []string, delivery string, at time.Time) {
	if entry == nil || len(texts) == 0 {
		return
	}
	steers := make([]RunSteer, 0, len(entry.Steers)+len(texts))
	steers = append(steers, entry.Steers...)
	for _, t := range texts {
		steers = append(steers, RunSteer{Text: sanitizeSteerText(t), At: at, Delivery: delivery})
	}
	if n := len(steers) - maxRunSteers; n > 0 {
		entry.SteersDropped += n
		steers = steers[n:]
	}
	entry.Steers = steers
}

// runEntryByRunID returns the running entry of runID for identifier, or nil.
func runEntryByRunID(state State, identifier, runID string) *RunEntry {
	for _, r := range state.Running {
		if r != nil && r.Issue.Identifier == identifier && (runID == "" || r.RunID == runID) {
			return r
		}
	}
	return nil
}

// recordRunSteers appends a worker's delivery report to its run's steering
// history. A run that is no longer running (reconcile stopped it) keeps none
// of a late report. Event loop only.
func recordRunSteers(state State, runID string, d *SessionDelivery, at time.Time) {
	if d == nil {
		return
	}
	appendRunSteers(runEntryByRunID(state, d.Identifier, runID), d.Texts, d.Delivery, at)
}
