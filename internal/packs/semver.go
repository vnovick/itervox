package packs

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Version is a semantic version (semver 2.0: MAJOR.MINOR.PATCH, an optional
// -prerelease; build metadata is accepted and ignored for ordering).
type Version struct {
	Major, Minor, Patch int
	Pre                 []string
}

var versionRe = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// ParseVersion parses a semantic version ("1.2.0", "v0.3.5", "2.0.0-rc.1").
func ParseVersion(s string) (Version, error) {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Version{}, fmt.Errorf("packs: %q is not a semantic version (MAJOR.MINOR.PATCH)", s)
	}
	v := Version{}
	for i, dst := range []*int{&v.Major, &v.Minor, &v.Patch} {
		n, err := parseVersionPart(m[i+1])
		if err != nil {
			return Version{}, fmt.Errorf("packs: %q: %w", s, err)
		}
		*dst = n
	}
	if m[4] != "" {
		pre, err := parsePre(m[4])
		if err != nil {
			return Version{}, fmt.Errorf("packs: %q: %w", s, err)
		}
		v.Pre = pre
	}
	return v, nil
}

// parseVersionPart reads a MAJOR, MINOR or PATCH number. One too large for
// an int (or equal to the largest, which a range's upper bound would
// overflow) is refused instead of being clamped.
func parseVersionPart(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n == math.MaxInt {
		return 0, fmt.Errorf("version part %s is out of range", s)
	}
	return n, nil
}

// parsePre splits a pre-release into its identifiers. A numeric identifier
// (all digits) must not have a leading zero (semver 2.0 §9).
func parsePre(s string) ([]string, error) {
	pre := strings.Split(s, ".")
	for _, id := range pre {
		if isNumericIdent(id) && len(id) > 1 && id[0] == '0' {
			return nil, fmt.Errorf("pre-release identifier %q has a leading zero", id)
		}
	}
	return pre, nil
}

// isNumericIdent reports whether a pre-release identifier is numeric: only
// ASCII digits. One holding a hyphen ("-1") or a letter is alphanumeric.
func isNumericIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// comparePreIdent orders two pre-release identifiers (semver 2.0 §11):
// numeric ones numerically (as digit strings, so no size limit), below
// every alphanumeric one; alphanumeric ones in ASCII order.
func comparePreIdent(a, b string) int {
	an, bn := isNumericIdent(a), isNumericIdent(b)
	switch {
	case an && bn:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	case an:
		return -1
	case bn:
		return 1
	}
	return cmp.Compare(a, b)
}

// String formats v without a leading "v".
func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}

// Compare orders versions by semver precedence: -1, 0 or 1.
func (v Version) Compare(o Version) int {
	if c := cmp.Or(cmp.Compare(v.Major, o.Major), cmp.Compare(v.Minor, o.Minor), cmp.Compare(v.Patch, o.Patch)); c != 0 {
		return c
	}
	switch {
	case len(v.Pre) == 0 && len(o.Pre) == 0:
		return 0
	case len(v.Pre) == 0:
		return 1 // a release ranks above its pre-releases
	case len(o.Pre) == 0:
		return -1
	}
	for i := 0; i < len(v.Pre) && i < len(o.Pre); i++ {
		if c := comparePreIdent(v.Pre[i], o.Pre[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(v.Pre), len(o.Pre))
}

// SelectVersion is the newest of versions that rng matches, "" when none
// does; a version that does not parse is skipped. A nil rng matches every
// version, pre-releases included. It is the one choice of an installed
// version: the config load, `pack list`, `pack enable` and `pack update`
// all make it here.
func SelectVersion(versions []string, rng *Range) string {
	best := ""
	var bestV Version
	for _, raw := range versions {
		v, err := ParseVersion(raw)
		if err != nil || (rng != nil && !rng.Match(v)) {
			continue
		}
		if best == "" || v.Compare(bestV) > 0 {
			best, bestV = raw, v
		}
	}
	return best
}

// Range is a version range: alternatives joined by "||", each a set of
// comparators that must all hold (separated by spaces). A comparator is
// "1.2.3" or "=1.2.3" (exact), ">=", ">", "<=", "<" with a version, "^1.2"
// (compatible: same major, or same minor below 1.0), "~1.2" (same minor),
// "1.x" / "1.2.x" / "*" wildcards. A partial version ("1", "1.2") fills the
// missing parts with 0 for >= / > / < / <= and widens for = and wildcards.
type Range struct {
	src  string
	alts [][]comparator
}

type comparator struct {
	op string // "=", ">=", ">", "<=", "<"
	v  Version
}

// String is the range as written.
func (r Range) String() string { return r.src }

// ParseRange parses a version range.
func ParseRange(s string) (Range, error) {
	src := strings.TrimSpace(s)
	if src == "" {
		return Range{}, fmt.Errorf("packs: an empty version range")
	}
	r := Range{src: src}
	for _, alt := range strings.Split(src, "||") {
		fields := strings.Fields(alt)
		if len(fields) == 0 {
			return Range{}, fmt.Errorf("packs: version range %q has an empty alternative", s)
		}
		var cs []comparator
		for _, f := range fields {
			parsed, err := parseComparator(f)
			if err != nil {
				return Range{}, fmt.Errorf("packs: version range %q: %w", s, err)
			}
			cs = append(cs, parsed...)
		}
		r.alts = append(r.alts, cs)
	}
	return r, nil
}

var partialRe = regexp.MustCompile(`^v?(0|[1-9]\d*|[xX*])(?:\.(0|[1-9]\d*|[xX*]))?(?:\.(0|[1-9]\d*|[xX*]))?(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

// partial is a possibly incomplete version: n is how many parts were given
// before the first wildcard.
type partial struct {
	v Version
	n int
}

func parsePartial(s string) (partial, error) {
	m := partialRe.FindStringSubmatch(s)
	if m == nil {
		return partial{}, fmt.Errorf("%q is not a version", s)
	}
	p := partial{}
	parts := []*int{&p.v.Major, &p.v.Minor, &p.v.Patch}
	for i := 0; i < 3; i++ {
		x := m[i+1]
		if x == "" || x == "x" || x == "X" || x == "*" {
			break
		}
		n, err := parseVersionPart(x)
		if err != nil {
			return partial{}, fmt.Errorf("%q: %w", s, err)
		}
		*parts[i] = n
		p.n = i + 1
	}
	if m[4] != "" {
		if p.n < 3 {
			return partial{}, fmt.Errorf("%q: a pre-release needs a full version", s)
		}
		pre, err := parsePre(m[4])
		if err != nil {
			return partial{}, fmt.Errorf("%q: %w", s, err)
		}
		p.v.Pre = pre
	}
	return p, nil
}

// upper is the exclusive upper bound of a partial version with n parts:
// 1 → 2.0.0, 1.2 → 1.3.0.
func (p partial) upper() Version {
	switch p.n {
	case 1:
		return Version{Major: p.v.Major + 1}
	case 2:
		return Version{Major: p.v.Major, Minor: p.v.Minor + 1}
	}
	return p.v
}

func parseComparator(f string) ([]comparator, error) {
	op := ""
	for _, o := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
		if strings.HasPrefix(f, o) {
			op, f = o, strings.TrimPrefix(f, o)
			break
		}
	}
	p, err := parsePartial(f)
	if err != nil {
		return nil, err
	}
	if p.n == 0 {
		// A bare wildcard ("*", "x"): any version after "", "=", "^", "~",
		// ">=" and "<="; after "<" or ">" it could match nothing (or only
		// what a wildcard already means), so it is refused.
		switch op {
		case "", "=", "^", "~", ">=", "<=":
			return nil, nil
		}
		return nil, fmt.Errorf("%q: %s followed by a wildcard matches no version; use \"*\" for any version", op+f, op)
	}
	lo := []comparator{{">=", p.v}}
	switch op {
	case "", "=":
		if p.n == 3 {
			return []comparator{{"=", p.v}}, nil
		}
		return append(lo, comparator{"<", p.upper()}), nil
	case ">=":
		return lo, nil
	case ">":
		if p.n < 3 {
			return []comparator{{">=", p.upper()}}, nil
		}
		return []comparator{{">", p.v}}, nil
	case "<":
		return []comparator{{"<", p.v}}, nil
	case "<=":
		if p.n < 3 {
			return []comparator{{"<", p.upper()}}, nil
		}
		return []comparator{{"<=", p.v}}, nil
	case "~":
		if p.n >= 2 {
			return append(lo, comparator{"<", Version{Major: p.v.Major, Minor: p.v.Minor + 1}}), nil
		}
		return append(lo, comparator{"<", Version{Major: p.v.Major + 1}}), nil
	case "^":
		switch {
		case p.v.Major > 0 || p.n == 1:
			return append(lo, comparator{"<", Version{Major: p.v.Major + 1}}), nil
		case p.v.Minor > 0 || p.n == 2:
			return append(lo, comparator{"<", Version{Minor: p.v.Minor + 1}}), nil
		default:
			return append(lo, comparator{"<", Version{Patch: p.v.Patch + 1}}), nil
		}
	}
	return nil, fmt.Errorf("unknown operator in %q", f)
}

// Match reports whether v is in the range. A pre-release matches only a
// comparator that names a pre-release of the same MAJOR.MINOR.PATCH (the
// usual semver range rule), so "^1.2" never picks "2.0.0-rc.1".
func (r Range) Match(v Version) bool {
	for _, alt := range r.alts {
		if matchAll(alt, v) {
			return true
		}
	}
	return false
}

func matchAll(cs []comparator, v Version) bool {
	preAllowed := len(v.Pre) == 0
	for _, c := range cs {
		d := v.Compare(c.v)
		ok := false
		switch c.op {
		case "=":
			ok = d == 0
		case ">=":
			ok = d >= 0
		case ">":
			ok = d > 0
		case "<=":
			ok = d <= 0
		case "<":
			ok = d < 0
		}
		if !ok {
			return false
		}
		if len(c.v.Pre) > 0 && c.v.Major == v.Major && c.v.Minor == v.Minor && c.v.Patch == v.Patch {
			preAllowed = true
		}
	}
	return preAllowed
}
