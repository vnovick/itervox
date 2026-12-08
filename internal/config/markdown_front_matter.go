package config

import "bytes"

// utf8BOM is the byte order mark an editor may put at a file's start.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// SplitMarkdownFrontMatter splits a Markdown file's leading `---` YAML block
// from its body: the one splitter for SKILL.md, agent and command files
// (internal/packs, internal/skills). A UTF-8 BOM is dropped and CRLF line
// ends are read as LF; an empty block (`---` right after `---`) is front
// matter with nothing in it. ok is false when the file has no closed block
// (body is then the whole normalised text).
func SplitMarkdownFrontMatter(data []byte) (front, body []byte, ok bool) {
	text := bytes.ReplaceAll(bytes.TrimPrefix(data, utf8BOM), []byte("\r\n"), []byte("\n"))
	rest, found := bytes.CutPrefix(text, []byte("---\n"))
	if !found {
		return nil, text, false
	}
	if after, empty := bytes.CutPrefix(rest, []byte("---")); empty {
		_, after, _ = bytes.Cut(after, []byte("\n"))
		return nil, after, true
	}
	if head, tail, closed := bytes.Cut(rest, []byte("\n---")); closed {
		_, after, _ := bytes.Cut(tail, []byte("\n"))
		return head, after, true
	}
	return nil, text, false
}
