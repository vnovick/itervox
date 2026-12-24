package slack

import (
	"regexp"
	"strings"
)

// Mentions (#376). A post can name the people it is for: hub.slack.mentions
// maps a notification kind to Slack user (U…, W…) or user group (S…) IDs,
// and hub.slack.topic_mentions maps a question's topic — its last line,
// "needs: <topic>" — to the IDs an input request on that topic mentions
// instead of its kind's (an unknown or missing topic falls back to the
// kind's). The IDs come from settings only: a question's text picks a
// configured topic, never an ID, and only an ID of the form above is ever
// rendered, so neither a typo nor issue text becomes a mention.

// slackMentionRe is a Slack user (U…, W…) or user group (S…) ID.
var slackMentionRe = regexp.MustCompile(`^[UWS][A-Z0-9]{2,30}$`)

// mentionRef is Slack's mention of id: <@U…> for a user, <!subteam^S…>
// for a user group; ok is false for anything else.
func mentionRef(id string) (string, bool) {
	switch {
	case !slackMentionRe.MatchString(id):
		return "", false
	case id[0] == 'S':
		return "<!subteam^" + id + ">", true
	default:
		return "<@" + id + ">", true
	}
}

// mentionText is the line that names whom a needs-person item is for: a
// Slack user or user group ID is mentioned, anything else is plain text.
func mentionText(who string) string {
	if ref, ok := mentionRef(who); ok {
		return "For " + ref
	}
	return "For " + escape(who)
}

// topicRe is a question's last line naming its topic.
var topicRe = regexp.MustCompile(`(?i)^needs:\s*([a-z][a-z0-9_-]{0,31})$`)

// questionTopic is the topic a question names in its last non-empty line
// ("needs: product"); "" when it names none.
func questionTopic(question string) string {
	lines := strings.Split(strings.TrimSpace(question), "\n")
	m := topicRe.FindStringSubmatch(strings.TrimSpace(lines[len(lines)-1]))
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1])
}

// mentionBlock is the line that mentions whom a post of kind is for: the
// question's topic's valid IDs when topic_mentions has any, else the
// kind's. Each valid ID once; ok is false when there is none to mention.
func (c *Channel) mentionBlock(kind, question string) (block, bool) {
	if topic := questionTopic(question); topic != "" {
		if refs := mentionRefs(c.cfg.TopicMentions[topic]); len(refs) > 0 {
			return section("For " + strings.Join(refs, " ")), true
		}
	}
	refs := mentionRefs(c.cfg.Mentions[kind])
	if len(refs) == 0 {
		return nil, false
	}
	return section("For " + strings.Join(refs, " ")), true
}

// mentionRefs are the mentions of the valid IDs among ids, each once.
func mentionRefs(ids []string) []string {
	var refs []string
	seen := map[string]bool{}
	for _, id := range ids {
		ref, ok := mentionRef(strings.TrimSpace(id))
		if !ok || seen[ref] {
			continue
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	return refs
}
