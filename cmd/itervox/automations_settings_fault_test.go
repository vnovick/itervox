package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/automationdef"
)

// TestAutomationFilterSettingWritesRunOnBaseFailure (#390): a settings
// layer write keeps filter.run_on_base_failure when set and leaves it out
// otherwise.
func TestAutomationFilterSettingWritesRunOnBaseFailure(t *testing.T) {
	assert.Equal(t, true, automationFilterSetting(automationdef.Filter{RunOnBaseFailure: true})["run_on_base_failure"])
	_, set := automationFilterSetting(automationdef.Filter{})["run_on_base_failure"]
	assert.False(t, set)
}
