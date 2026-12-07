package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// ompTestSecret is a fake Anthropic-shaped key that logging.RedactString
// masks.
var ompTestSecret = "sk-ant-api03-" + strings.Repeat("A", 44)

// TestOmpCommandFirstLineDescriptionIsRedacted: a command file without a
// frontmatter description takes its first body line as the description,
// which GET /api/v1/skills/inventory serves to viewer-scope callers, so a
// credential on that line must be masked — also when the 60-character cut
// would split it.
func TestOmpCommandFirstLineDescriptionIsRedacted(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "deploy.md"),
		[]byte("curl -H 'x-api-key: "+ompTestSecret+"' https://x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "long.md"),
		[]byte(strings.Repeat("x", 45)+" "+ompTestSecret+"\n"), 0o644))

	cmds, err := readOmpCommands(dir, "project-omp")
	require.NoError(t, err)
	require.Len(t, cmds, 2)
	for _, c := range cmds {
		// long.md's cut keeps 14 runes of the key ("sk-ant-api03-A") when
		// it runs before redaction, so the needle must be that short.
		require.NotContains(t, c.Description, "sk-ant-api03-A", c.Name)
		require.NotEmpty(t, c.Description, c.Name)
	}
}

// TestOmpFrontmatterDescriptionsAreRedacted: descriptions taken from the
// frontmatter of omp commands, skills, agents, rules and prompts are masked
// the same way.
func TestOmpFrontmatterDescriptionsAreRedacted(t *testing.T) {
	root := t.TempDir()
	front := "---\nname: helper\ndescription: uses token " + ompTestSecret + " to deploy\n---\nbody\n"
	write := func(rel string) string {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(front), 0o644))
		return filepath.Dir(p)
	}
	check := func(kind, desc string) {
		t.Helper()
		require.NotContains(t, desc, "sk-ant-api03-AAAA", kind)
		require.Contains(t, desc, "uses token", kind)
	}

	cmds, err := readOmpCommands(write("commands/deploy.md"), "project-omp")
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	check("command", cmds[0].Description)

	write("skills/helper/SKILL.md")
	skills, _, err := walkOmpSkills(filepath.Join(root, "skills"), "project-omp")
	require.NoError(t, err)
	require.Len(t, skills, 1)
	check("skill", skills[0].Description)

	agents, err := readOmpAgents(write("agents/helper.md"), "project-omp")
	require.NoError(t, err)
	require.Len(t, agents, 1)
	check("agent", agents[0].Description)

	rules, err := readOmpRules(write("rules/helper.md"), "project-omp")
	require.NoError(t, err)
	require.Len(t, rules, 1)
	check("rule", rules[0].Description)

	prompts, err := readOmpPrompts(write("prompts/helper.md"), "project-omp")
	require.NoError(t, err)
	require.Len(t, prompts, 1)
	check("prompt", prompts[0].Description)
}
