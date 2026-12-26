package agent

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

// partialMechanism is a sandbox whose enforcement depends on the machine,
// like Landlock on an old kernel.
type partialMechanism struct {
	fakeMechanism
	err     error
	partial string
}

func (p partialMechanism) Available() error           { return p.err }
func (p partialMechanism) PartialEnforcement() string { return p.partial }

// TestMechanismStatusReportsPartialEnforcement: doctor's row for an
// available mechanism carries why it enforces only part of the policy; an
// unavailable one reports only why it is unavailable, and a mechanism that
// always enforces everything reports nothing.
func TestMechanismStatusReportsPartialEnforcement(t *testing.T) {
	s := mechanismStatus(partialMechanism{fakeMechanism: fakeMechanism{name: "landlock"}, partial: "cannot stop truncating files"})
	assert.Equal(t, IsolationMechanismStatus{Name: "landlock", Partial: "cannot stop truncating files"}, s)

	down := errors.New("landlock is not supported by this kernel")
	s = mechanismStatus(partialMechanism{fakeMechanism: fakeMechanism{name: "landlock"}, err: down, partial: "cannot stop truncating files"})
	assert.Equal(t, down, s.Err)
	assert.Empty(t, s.Partial, "an unavailable mechanism enforces nothing: no partial note")

	assert.Equal(t, IsolationMechanismStatus{Name: "bubblewrap"}, mechanismStatus(fakeMechanism{name: "bubblewrap"}))
}
