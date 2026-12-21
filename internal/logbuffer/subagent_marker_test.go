package logbuffer

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIsSubagentMarkerEveryRunner: a sub-agent line counts whichever runner
// logged it; before, only claude's and codex's did, so an omp, opencode,
// cursor or custom run always showed 0 sub-agents.
func TestIsSubagentMarkerEveryRunner(t *testing.T) {
	for _, runner := range []string{"claude", "codex", "opencode", "cursor", "omp", "custom"} {
		assert.True(t, IsSubagentMarker(`{"level":"INFO","msg":"`+runner+`: subagent","tool":"task"}`), runner)
		assert.False(t, IsSubagentMarker(`{"level":"INFO","msg":"`+runner+`: action","tool":"bash"}`), runner)
	}
	assert.False(t, IsSubagentMarker(`{"level":"INFO","msg":"claude: text","text":"note: subagent"}`), "text that ends like a marker")
	assert.False(t, IsSubagentMarker(`{"level":"INFO","msg":"worker: subagent"}`), "not a runner")
}
