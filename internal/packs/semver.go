package packs

import (
	"cmp"
	"fmt"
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
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	v.Patch, _ = strconv.Atoi(m[3])
	if m[4] != "" {
		v.Pre = strings.Split(m[4], ".")
	}
	return v, nil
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
		a, b := v.Pre[i], o.Pre[i]
		an, aErr := strconv.Atoi(a)
		bn, bErr := strconv.Atoi(b)
		var c int
		switch {
		case aErr == nil && bErr == nil:
			c = cmp.Compare(an, bn)
		case aErr == nil:
			c = -1 // numeric identifiers rank below alphanumeric ones
		case bErr == nil:
			c = 1
		default:
			c = cmp.Compare(a, b)
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(v.Pre), len(o.Pre))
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
		*parts[i], _ = strconv.Atoi(x)
		p.n = i + 1
	}
	if m[4] != "" {
		if p.n < 3 {
			return partial{}, fmt.Errorf("%q: a pre-release needs a full version", s)
		}
		p.v.Pre = strings.Split(m[4], ".")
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
	lo := []comparator{{">=", p.v}}
	switch op {
	case "", "=":
		if p.n == 0 {
			return nil, nil // "*": any version
		}
		if p.n == 3 {
			return []comparator{{"=", p.v}}, nil
		}
		return append(lo, comparator{"<", p.upper()}), nil
	case ">=":
		return lo, nil
	case ">":
		if p.n < 3 && p.n > 0 {
			return []comparator{{">=", p.upper()}}, nil
		}
		return []comparator{{">", p.v}}, nil
	case "<":
		return []comparator{{"<", p.v}}, nil
	case "<=":
		if p.n < 3 && p.n > 0 {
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
