package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/config"
)

// TestLessonDrafterMatchesDraftingPlan: the Lessons tab's drafter
// (LessonDrafter) and the drafting goroutine's plan (lessonDraftPlan) are
// one resolution: a typo'd memory.lessons.profile, a profile whose backend
// resolves to no command and "template" all show "template", exactly what
// drafts; a real profile (named, or the reviewer by default) shows
// "profile:<name>".
func TestLessonDrafterMatchesDraftingPlan(t *testing.T) {
	cases := map[string]struct {
		set  func(cfg *config.Config)
		want string
	}{
		"template": {func(cfg *config.Config) { cfg.Memory.Lessons.Profile = config.LessonProfileTemplate }, "template"},
		"unknown profile": {func(cfg *config.Config) {
			cfg.Memory.Lessons.Profile = "lesson-wrtier"
			cfg.Agent.Profiles["lesson-writer"] = config.AgentProfile{Command: "claude"}
		}, "template"},
		"profile without a command": {func(cfg *config.Config) {
			cfg.Agent.Command = ""
			cfg.Memory.Lessons.Profile = "lesson-writer"
			cfg.Agent.Profiles["lesson-writer"] = config.AgentProfile{}
		}, "template"},
		"named profile": {func(cfg *config.Config) {
			cfg.Memory.Lessons.Profile = "lesson-writer"
			cfg.Agent.Profiles["lesson-writer"] = config.AgentProfile{Command: "claude"}
		}, "profile:lesson-writer"},
		"reviewer by default": {func(cfg *config.Config) {
			cfg.Memory.Lessons.Profile = ""
			cfg.Agent.ReviewerProfile = "reviewer"
			cfg.Agent.Profiles["reviewer"] = config.AgentProfile{Command: "claude"}
		}, "profile:reviewer"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLessonFixture(t, &blockedRunner{})
			tc.set(f.cfg)
			assert.Equal(t, tc.want, f.o.LessonDrafter())
			assert.Equal(t, f.o.LessonDrafter(), f.o.lessonDraftPlan().draftedBy(), "the tab and the drafting goroutine agree")
		})
	}
}
