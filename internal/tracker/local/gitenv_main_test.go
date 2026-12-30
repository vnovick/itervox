package local

import (
	"testing"

	"github.com/vnovick/itervox/internal/gitexec"
)

// TestMain clears the repository-location variables (GIT_DIR and the like)
// a test run may inherit, as every package whose tests run git does.
func TestMain(m *testing.M) {
	gitexec.UnsetInProcess()
	m.Run()
}
