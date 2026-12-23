package config

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// NeedsPersonConfig is needs_person (#387): the kinds of needs-person item a
// run may raise with the run-output marker, and whom each one is for.
// Load-time config, read-only after it (NOT in the cfgMu allowlist).
type NeedsPersonConfig struct {
	// Kinds maps a kind (lower case: letters, digits, '_' and '-', at most
	// 32) to whom its items are for: a Slack user ID (U…, W…) or user group
	// ID (S…), which the hub's Slack channel mentions, or a short label.
	// Empty: any well-formed kind is accepted and nobody is named. Set: a
	// marker whose kind is not a key is recorded with kind "other".
	Kinds map[string]string
}

// NeedsPersonOtherKind is the kind a marker gets when it names none, or one
// needs_person.kinds does not list.
const NeedsPersonOtherKind = "other"

// needsPersonMentionMaxRunes caps a kind's "whom" value.
const needsPersonMentionMaxRunes = 64

// needsPersonKindRe is a well-formed kind (the marker parser's alphabet,
// lower case).
var needsPersonKindRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// slackMentionRe is a Slack user (U…, W…) or user group (S…) ID.
var slackMentionRe = regexp.MustCompile(`^[UWS][A-Z0-9]{2,30}$`)

// IsSlackMentionID reports whether who is a Slack user or user group ID,
// which a Slack message can mention.
func IsSlackMentionID(who string) bool { return slackMentionRe.MatchString(who) }

// parseNeedsPersonConfig reads needs_person. A malformed kind or value fails
// the load.
func parseNeedsPersonConfig(m map[string]any) (NeedsPersonConfig, error) {
	var c NeedsPersonConfig
	raw := nestedMapValue(m, "kinds")
	if v, ok := m["kinds"]; ok && v != nil {
		if _, isMap := v.(map[string]any); !isMap {
			if _, isAnyMap := v.(map[any]any); !isAnyMap {
				return c, fmt.Errorf("config: needs_person.kinds must be an object of kind to whom (got %T)", v)
			}
		}
	}
	for kind, v := range raw {
		if v == nil {
			// A null would be dropped, and a map of nulls would turn the
			// kind list off (any kind accepted): refused, never widened.
			return c, fmt.Errorf("config: needs_person.kinds.%s has no value: give whom it is for, or \"\" to name nobody", kind)
		}
		if _, ok := v.(string); !ok {
			return c, fmt.Errorf("config: needs_person.kinds.%s must be a string (got %T)", kind, v)
		}
	}
	c.Kinds = stringMapField(m, "kinds", nil)
	for kind, who := range c.Kinds {
		if !needsPersonKindRe.MatchString(kind) {
			return c, fmt.Errorf("config: needs_person.kinds: %q is not a kind (lower case letters, digits, _ and -, starting with a letter, at most 32)", kind)
		}
		who = strings.TrimSpace(who)
		c.Kinds[kind] = who
		if utf8.RuneCountInString(who) > needsPersonMentionMaxRunes {
			return c, fmt.Errorf("config: needs_person.kinds.%s: at most %d characters", kind, needsPersonMentionMaxRunes)
		}
		if strings.ContainsAny(who, "<>") || strings.ContainsFunc(who, unicode.IsControl) {
			return c, fmt.Errorf("config: needs_person.kinds.%s: %q holds a control character, < or >", kind, who)
		}
	}
	return c, nil
}

// NeedsPersonKind is the kind a needs-person item a run's output raised with
// kind is recorded with: kind itself when no kinds are configured or kind
// is one of them, else NeedsPersonOtherKind.
func (c NeedsPersonConfig) NeedsPersonKind(kind string) string {
	if len(c.Kinds) == 0 {
		return kind
	}
	if _, ok := c.Kinds[kind]; ok {
		return kind
	}
	return NeedsPersonOtherKind
}

// Mention is whom kind's items are for ("" when nobody is named).
func (c NeedsPersonConfig) Mention(kind string) string { return c.Kinds[kind] }
