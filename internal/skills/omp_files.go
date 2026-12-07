package skills

import (
	"bytes"
	"path/filepath"
	"sort"
	"strings"
)

// The omp agent and command file rules shared by the inventory
// (readOmpAgents, readOmpCommands) and `itervox init --from-omp`, so the
// two never disagree on which files omp loads.

// utf8BOM is the byte order mark an editor may put first in a file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// SplitOmpFrontmatter splits an omp Markdown file (agent or command) into
// its YAML frontmatter and body: a leading UTF-8 BOM is dropped, CRLF line
// ends are read as LF, and an empty `---`/`---` block is frontmatter. ok is
// false when the file has no (closed) frontmatter; body is then the whole
// text.
func SplitOmpFrontmatter(data []byte) (front []byte, body string, ok bool) {
	text := strings.ReplaceAll(string(bytes.TrimPrefix(data, utf8BOM)), "\r\n", "\n")
	rest, found := strings.CutPrefix(text, "---\n")
	if !found {
		return nil, text, false
	}
	if strings.HasPrefix(rest, "---") {
		// Empty frontmatter.
		_, after, _ := strings.Cut(rest, "\n")
		return []byte{}, after, true
	}
	head, tail, closed := strings.Cut(rest, "\n---")
	if !closed {
		return nil, text, false
	}
	_, body, _ = strings.Cut(tail, "\n")
	return []byte(head), body, true
}

// OmpMarkdownFiles lists the omp agent or command files directly in dir
// (not recursing): the *.md files, dotfiles excluded, sorted by path. A
// missing directory, or a path that is not one, has none.
func OmpMarkdownFiles(dir string) ([]string, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	sort.Strings(out)
	return out, nil
}

// OmpAgentSkipReason is why omp does not load an agent with this
// frontmatter name and description ("" when it does): both are required,
// and `main` and `sub` are reserved.
func OmpAgentSkipReason(name, description string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.TrimSpace(description) == "" {
		return "no name or description"
	}
	if l := strings.ToLower(name); l == "main" || l == "sub" {
		return `the reserved name "` + name + `"`
	}
	return ""
}
