package playbook

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
)

// Pack playbooks (docs/design/packs.md §7): an enabled pack's playbooks join
// the project's under the namespaced name "<packname>.<name>". They have the
// lowest precedence: a project playbook with the same full name wins (a
// project file name holds no dot, so in practice the two never meet).

// refRe is a namespaced pack playbook name.
var refRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}\.[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidRef reports whether s names a playbook: a project playbook
// (ValidName) or a pack playbook ("<packname>.<name>").
func ValidRef(s string) bool { return ValidName(s) || refRe.MatchString(s) }

// LoadFor reads the playbooks of cfg: the project directory (Dir) and the
// enabled packs' playbooks, parsed from the bytes the load checked against
// the pack lock (never re-read). Empty when playbooks are off.
func LoadFor(cfg *config.Config) (Set, []FileError) {
	dir := Dir(cfg)
	if dir == "" {
		return Set{}, nil
	}
	set, errs := Load(dir)
	for _, p := range cfg.Packs {
		for _, pb := range p.Playbooks {
			if _, taken := set.Get(pb.Name); taken {
				continue
			}
			if len(pb.Data) > MaxFileBytes {
				errs = append(errs, FileError{Path: pb.Path, Message: fmt.Sprintf("playbook: larger than %d bytes", MaxFileBytes)})
				continue
			}
			parsed, err := Parse(pb.Name, pb.Data)
			if err != nil {
				errs = append(errs, FileError{Path: pb.Path, Message: err.Error()})
				continue
			}
			set.Playbooks = append(set.Playbooks, parsed)
		}
	}
	slices.SortFunc(set.Playbooks, func(a, b Playbook) int { return strings.Compare(a.Name, b.Name) })
	return set, errs
}
