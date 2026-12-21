package logging

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestDefuseUntrustedTags: every spelling of either delimiter tag is
// defused (case, spaces, attributes, a trailing slash, a line break), and
// nothing else is touched.
func TestDefuseUntrustedTags(t *testing.T) {
	for _, name := range []string{"project-context", "untrusted-work-data"} {
		for _, tag := range []string{
			"<" + name + ">", "</" + name + ">", "</" + name + " x>", "< /" + name + ">", "</" + name + "/>",
			"<" + name + ` foo="bar">`, "</ " + name + " >", "<\n/" + name + ">", "<UNTRUSTED-WORK-DATA>", "</Project-Context>",
		} {
			got := DefuseUntrustedTags("before " + tag + " after")
			assert.NotContains(t, got, "<", tag)
			assert.NotContains(t, got, ">", tag)
			assert.Contains(t, got, "‹", tag)
		}
	}
	for _, kept := range []string{"<project-contextual>", "<div>", "a < b > c", "<untrusted-work>", "project-context"} {
		assert.Equal(t, kept, DefuseUntrustedTags(kept))
	}
}
