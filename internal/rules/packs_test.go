package rules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestPackRulesLayerIsLowestAndNamespaced: a pack's rules sit below the
// user layer with prefixed ids and namespaced profile scopes; a project rule
// with the full id replaces one; with no pack ResolveWithPacks is Resolve.
func TestPackRulesLayerIsLowestAndNamespaced(t *testing.T) {
	t.Setenv(UserRulesEnv, "off")
	dir := t.TempDir()
	wf := filepath.Join(dir, "WORKFLOW.md")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".itervox"), 0o755))
	require.NoError(t, os.WriteFile(ProjectPath(wf), []byte(`{"rules": [{"id": "secfix.b", "severity": "should", "text": "project b"}]}`), 0o644))
	packRules := filepath.Join(t.TempDir(), "rules.json")
	require.NoError(t, os.WriteFile(packRules, []byte(`{"rules": [
	  {"id": "a", "severity": "must", "text": "pack a", "scope": {"profiles": ["fixer", "default", "other.x"]}},
	  {"id": "b", "severity": "must", "text": "pack b"}]}`), 0o644))
	packs := []config.ResolvedPack{{Name: "acme/secfix", Short: "secfix", RulesFile: packRules}}

	l := ReadPackLayer("secfix", packRules)
	require.NoError(t, l.Err)
	assert.Equal(t, "pack:secfix", l.Name)
	assert.Equal(t, []string{"secfix.fixer", "default", "other.x"}, l.Rules[0].Scope.Profiles)

	set := ResolveWithPacks(wf, packs, Target{Profile: "secfix.fixer"})
	byID := map[string]Effective{}
	for _, r := range set.Rules {
		byID[r.ID] = r
	}
	assert.Equal(t, "pack a", byID["secfix.a"].Text)
	assert.Equal(t, "project b", byID["secfix.b"].Text, "the project rule with the full id wins")
	assert.Equal(t, "pack:secfix", byID["secfix.b"].Overrides)

	assert.Equal(t, Resolve(wf, Target{}), ResolveWithPacks(wf, nil, Target{}))

	long := filepath.Join(t.TempDir(), "rules.json")
	require.NoError(t, os.WriteFile(long, []byte(`{"rules": [{"id": "`+strings.Repeat("x", 60)+`", "severity": "must", "text": "t"}]}`), 0o644))
	l = ReadPackLayer("secfix", long)
	require.Error(t, l.Err)
	assert.Empty(t, l.Rules)
}
