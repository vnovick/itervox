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

// goldenPackDigest is the digest the pre-skills algorithm (before the
// `## Skills` field existed, base a39bbfeb) gave goldenComponents with a
// pack component. It was computed by running this computation against that
// version of run_provenance.go.
const goldenPackDigest = "0352796158216c6914fd916254589dc4780060ad6b2fedac5a29cff6656f4391"

// TestNoSkillsDigestIsByteIdenticalToBeforeSkills (packs §5.2): a pack run
// without a `## Skills` block (no skills, or a native backend) keeps
// exactly the digest it had before the skills component existed.
func TestNoSkillsDigestIsByteIdenticalToBeforeSkills(t *testing.T) {
	c := goldenComponents()
	c.pack = "acme/secfix@1.2.0\nsha256:abc"
	d, parts := c.digest()
	assert.Equal(t, goldenPackDigest, d)
	assert.Empty(t, parts.Skills)
	c.skills = "## Skills\n\n- `secfix.x`"
	d2, parts2 := c.digest()
	assert.NotEqual(t, goldenPackDigest, d2)
	assert.NotEmpty(t, parts2.Skills)
}
