package packs

import (
	"bytes"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/vnovick/itervox/internal/config"
)

// maxSkillDescriptionBytes bounds the description a `## Skills` block
// carries for one skill.
const maxSkillDescriptionBytes = 512

// skillFiles reads every skill the pack provides (design §5.2): the files
// of each skill folder, checked against the scan's digests, and SKILL.md's
// front-matter description. Runs deliver these bytes, never a re-read.
func (p Pack) skillFiles() ([]config.PackSkill, error) {
	var out []config.PackSkill
	for _, rel := range p.Manifest.Provides.Skills {
		clean, err := CleanRel(rel)
		if err != nil {
			return nil, err
		}
		sk := config.PackSkill{Name: path.Base(clean), Rel: clean}
		prefix := clean + "/"
		for _, f := range p.Files {
			inner, ok := strings.CutPrefix(f.Rel, prefix)
			if !ok {
				continue
			}
			data, err := p.readVerified(f.Rel)
			if err != nil {
				return nil, err
			}
			sk.Files = append(sk.Files, config.PackFile{Rel: inner, Data: data})
			if inner == "SKILL.md" {
				sk.Description = SkillDescription(data)
			}
		}
		if len(sk.Files) == 0 {
			return nil, fmt.Errorf("%s holds no files", clean)
		}
		out = append(out, sk)
	}
	return out, nil
}

// SkillDescription is the `description` of a SKILL.md's YAML front matter,
// on one line and bounded; "" when there is none or it does not parse.
func SkillDescription(data []byte) string {
	front, _, ok := splitFrontMatter(data)
	if !ok {
		return ""
	}
	var fm struct {
		Description string `yaml:"description"`
	}
	if yaml.Unmarshal(front, &fm) != nil {
		return ""
	}
	d := strings.Join(strings.Fields(fm.Description), " ")
	if len(d) > maxSkillDescriptionBytes {
		d = strings.ToValidUTF8(d[:maxSkillDescriptionBytes], "") + "…"
	}
	return d
}

// splitFrontMatter splits a Markdown file's leading `---` YAML block from
// its body. ok is false when the file has none.
func splitFrontMatter(data []byte) (front, body []byte, ok bool) {
	text := bytes.ReplaceAll(bytes.TrimPrefix(data, []byte("\ufeff")), []byte("\r\n"), []byte("\n"))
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
