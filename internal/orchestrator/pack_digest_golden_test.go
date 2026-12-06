package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/rules"
)

// goldenNoPackDigest is the digest the pre-packs algorithm (before the pack
// provenance field existed) gave goldenComponents. It was computed by
// running this test against that version of run_provenance.go.
const goldenNoPackDigest = "03d8748b66740c929ceb0f0b4018c7fe726e7842e7863a6134c7ffd59bc50219"

// goldenComponents uses only fields that existed before packs.
func goldenComponents() promptComponents {
	return promptComponents{
		soul: "SOUL", instructions: "INSTRUCTIONS", template: "TEMPLATE {{ issue.identifier }}",
		rules:    rules.Set{Rules: []rules.Effective{{Rule: rules.Rule{ID: "pnpm", Severity: rules.SeverityMust, Text: "use pnpm"}, Layer: rules.LayerProject}}},
		memory:   memory.Selection{Entries: []memory.Entry{{ID: "m1", Type: "fact", Text: "the API is v2"}}},
		playbook: "## Playbook: bugfix\n\nReproduce first.",
		task:     "## Task instructions\n\nDo it.",
	}
}

// TestNoPackDigestIsByteIdenticalToBeforePacks (packs §8): a run whose
// profile comes from no pack keeps exactly the digest it had before the
// pack component existed.
func TestNoPackDigestIsByteIdenticalToBeforePacks(t *testing.T) {
	d, _ := goldenComponents().digest()
	assert.Equal(t, goldenNoPackDigest, d)
}
