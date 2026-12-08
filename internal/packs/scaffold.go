package packs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// New writes a starter pack named name (publisher/name) into dir, which
// must not exist yet or be empty. The result passes ValidateDir.
func New(dir, name string) error {
	if !packNameRe.MatchString(name) {
		return fmt.Errorf("packs: %q is not publisher/name (lowercase letters, digits and '-')", name)
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("packs: %s is not empty", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, short, _ := strings.Cut(name, "/")
	files := map[string]string{
		ManifestFile: fmt.Sprintf(`{
  "$schema": %q,
  "schema": 1,
  "name": %q,
  "version": "0.1.0",
  "title": "",
  "description": "",
  "authors": [],
  "license": "Apache-2.0",
  "itervox": ">=0.3.0",
  "backends": { "claude": "native", "codex": "native" },
  "provides": {
    "profiles": {
      "worker": {
        "soul_file": "profiles/worker/SOUL.md",
        "instructions_file": "profiles/worker/INSTRUCTIONS.md"
      }
    },
    "playbooks": ["playbooks/default.md"],
    "rules": "rules.json"
  },
  "requires": { "tools": [], "env": [] },
  // The envelope bounds the pack's agents; a project cannot loosen it by accident.
  "permissions": {
    "isolation": "process",
    "push": "daemon",
    "permission_mode": "sandbox"
  }
}
`, SchemaURL, name),
		"profiles/worker/SOUL.md":         "You are " + short + "'s worker: careful, small changes, proven by tests.\n",
		"profiles/worker/INSTRUCTIONS.md": "1. Read the issue and the code it names.\n2. Make the smallest change that solves it.\n3. Run the tests and record the evidence.\n",
		"playbooks/default.md":            "---\ndescription: The default approach.\nkeywords: []\n---\nReproduce first, then fix, then prove it.\n",
		"rules.json":                      "{\n  \"rules\": [\n    { \"id\": \"small-diffs\", \"severity\": \"should\", \"text\": \"Keep each change small and focused.\" }\n  ]\n}\n",
		"README.md":                       "# " + name + "\n\nAn Itervox pack. Validate it with `itervox pack validate .`.\n",
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}
