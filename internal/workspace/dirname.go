package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DirName is the folder name of identifier's workspace, in every layout:
// <root>/<DirName>, <root>/worktrees/<DirName> and itervox run's
// <checkout>/.itervox/run/worktrees/<DirName> (#400). It holds only
// [A-Za-z0-9._-], so `#`, `?`, `%`, spaces and slashes never reach a path
// (Vite cannot serve a project under a `#` folder), and distinct
// identifiers always have distinct names. Three disjoint forms:
//
//   - an identifier already made of [A-Za-z0-9._-] that does not start
//     with `_` (and is not "." or "..") is its own name: "ENG-12",
//     "MY_PROJ-3";
//   - "#" followed by such characters, not starting with `_`, is `_` and
//     the rest: "#12" → "_12" (the name SanitizeKey always gave it);
//   - anything else is "__", SanitizeKey's name, ".", then for each `_` in
//     that name the character it stands for: an ASCII byte as two hex
//     digits, another rune as U and six, a byte that is not UTF-8 as X and
//     two. "_12" → "___12.5F", "owner/repo#12" → "__owner_repo_12.2F23".
//
// IdentifierFromDirName reverses it.
func DirName(identifier string) string {
	if ownName(identifier) {
		return identifier
	}
	if rest, ok := strings.CutPrefix(identifier, "#"); ok && (rest == "" || (safeChars(rest) && rest[0] != '_')) {
		return "_" + rest
	}
	var name, codes strings.Builder
	name.WriteString("__")
	for i := 0; i < len(identifier); {
		r, size := utf8.DecodeRuneInString(identifier[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			name.WriteByte('_')
			fmt.Fprintf(&codes, "X%02X", identifier[i])
		case r != '_' && r < utf8.RuneSelf && safeByte(byte(r)):
			name.WriteByte(byte(r))
		case r < utf8.RuneSelf:
			name.WriteByte('_')
			fmt.Fprintf(&codes, "%02X", r)
		default:
			name.WriteByte('_')
			fmt.Fprintf(&codes, "U%06X", r)
		}
		i += size
	}
	return name.String() + "." + codes.String()
}

// IdentifierFromDirName is the identifier whose DirName is name; false
// when name is no DirName (as a folder an earlier version named after the
// identifier as is: "#12").
func IdentifierFromDirName(name string) (string, bool) {
	switch {
	case ownName(name):
		return name, true
	case name == "" || name[0] != '_' || !safeChars(name):
		return "", false
	case !strings.HasPrefix(name, "__"):
		return "#" + name[1:], true
	}
	dot := strings.LastIndexByte(name, '.')
	if dot < 2 {
		return "", false
	}
	sanitized, codes := name[2:dot], name[dot+1:]
	var id strings.Builder
	for i := 0; i < len(sanitized); i++ {
		if sanitized[i] != '_' {
			id.WriteByte(sanitized[i])
			continue
		}
		var ok bool
		if codes, ok = decodeCode(&id, codes); !ok {
			return "", false
		}
	}
	out := id.String()
	if codes != "" || DirName(out) != name {
		return "", false // codes left over, or a code DirName never writes
	}
	return out, true
}

// decodeCode writes the character codes starts with to id and returns the
// codes after it.
func decodeCode(id *strings.Builder, codes string) (string, bool) {
	kind, digits := byte(0), 2
	if codes != "" && (codes[0] == 'U' || codes[0] == 'X') {
		kind, codes = codes[0], codes[1:]
		if kind == 'U' {
			digits = 6
		}
	}
	if len(codes) < digits {
		return "", false
	}
	v, err := strconv.ParseUint(codes[:digits], 16, 32)
	if err != nil {
		return "", false
	}
	switch kind {
	case 'U':
		id.WriteRune(rune(v))
	default:
		id.WriteByte(byte(v))
	}
	return codes[digits:], true
}

// ownName: an identifier that is its own folder name.
func ownName(s string) bool {
	return s != "" && s != "." && s != ".." && s[0] != '_' && safeChars(s)
}

// safeChars: s holds only [A-Za-z0-9._-].
func safeChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if !safeByte(s[i]) {
			return false
		}
	}
	return true
}

func safeByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// legacyWorktreePath is the folder an earlier version made for
// identifier's worktree, named after the identifier as is
// (<root>/worktrees/#12), when it may be one: only for an identifier with
// a character no DirName has, so the folder can be no other issue's (a
// folder named like "_12" may be "#12"'s new one and is never taken), and
// whose path stays a plain path under worktrees/.
func legacyWorktreePath(root, identifier string) (string, bool) {
	if safeChars(identifier) || !filepath.IsLocal(identifier) || filepath.Clean(identifier) != identifier {
		return "", false
	}
	return filepath.Join(root, "worktrees", identifier), true
}

// worktreeDir is identifier's worktree folder: <root>/worktrees/<DirName>,
// or, while only it exists, the git worktree an earlier version made under
// the identifier's own name (#400). That one is kept where it is and still
// used, never moved: an agent, an editor or a dev server may have it open.
// A worktree made from now on gets the DirName.
func worktreeDir(root, identifier string) string {
	path := worktreePath(root, identifier)
	if _, err := os.Lstat(path); err == nil {
		return path
	}
	legacy, ok := legacyWorktreePath(root, identifier)
	if !ok {
		return path
	}
	if info, err := os.Lstat(legacy); err != nil || !info.IsDir() {
		return path
	}
	if _, err := os.Lstat(filepath.Join(legacy, ".git")); err != nil {
		return path // not a worktree: some other folder
	}
	return legacy
}
