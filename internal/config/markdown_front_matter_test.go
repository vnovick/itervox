package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSplitMarkdownFrontMatter: the one SKILL.md / agent / command
// splitter drops a BOM, reads CRLF as LF, accepts an empty block and
// reports a file with no closed block.
func TestSplitMarkdownFrontMatter(t *testing.T) {
	cases := []struct {
		name, in, front, body string
		ok                    bool
	}{
		{"plain", "---\nname: x\n---\nbody\n", "name: x", "body\n", true},
		{"bom and crlf", "\xEF\xBB\xBF---\r\nname: x\r\n---\r\nbody\r\n", "name: x", "body\n", true},
		{"empty block", "---\n---\nbody\n", "", "body\n", true},
		{"no block", "# title\n", "", "# title\n", false},
		{"unclosed", "---\nname: x\nbody\n", "", "---\nname: x\nbody\n", false},
	}
	for _, c := range cases {
		front, body, ok := SplitMarkdownFrontMatter([]byte(c.in))
		assert.Equal(t, c.ok, ok, c.name)
		assert.Equal(t, c.front, string(front), c.name)
		assert.Equal(t, c.body, string(body), c.name)
	}
}
