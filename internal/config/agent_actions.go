package config

import (
	"slices"
	"strings"
)

const (
	AgentActionComment     = "comment"
	AgentActionCommentPR   = "comment_pr"
	AgentActionCreateIssue = "create_issue"
	AgentActionMergePR     = "merge_pr"
	// AgentActionMemorySearch is the read-only memory search a running
	// agent calls (`itervox action memory-search`).
	AgentActionMemorySearch = "memory_search"
	AgentActionMoveState    = "move_state"
	AgentActionProvideInput = "provide_input"
	// AgentActionSuggestInput attaches a drafted answer to the issue's
	// waiting question for a person to send (`itervox action
	// suggest-input`). It never answers or resumes anything.
	AgentActionSuggestInput = "suggest_input"
	// AgentActionResearch is the read-only research a running agent calls
	// (`itervox action search-work` / `read-work`): search and read the
	// project's other issues, plans, handoffs, pull requests, memory and
	// answered questions, returned as untrusted data to that agent only.
	AgentActionResearch = "research"
)

var supportedAgentActions = []string{
	AgentActionComment,
	AgentActionCommentPR,
	AgentActionCreateIssue,
	AgentActionMemorySearch,
	AgentActionMergePR,
	AgentActionMoveState,
	AgentActionProvideInput,
	AgentActionResearch,
	AgentActionSuggestInput,
}

var supportedAgentActionSet = map[string]struct{}{
	AgentActionComment:      {},
	AgentActionCommentPR:    {},
	AgentActionCreateIssue:  {},
	AgentActionMemorySearch: {},
	AgentActionMergePR:      {},
	AgentActionMoveState:    {},
	AgentActionProvideInput: {},
	AgentActionResearch:     {},
	AgentActionSuggestInput: {},
}

func SupportedAgentActions() []string {
	return slices.Clone(supportedAgentActions)
}

func InvalidAgentActions(actions []string) []string {
	if len(actions) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(actions))
	invalid := make([]string, 0, len(actions))
	for _, action := range actions {
		normalized := strings.TrimSpace(strings.ToLower(action))
		if normalized == "" {
			continue
		}
		if _, ok := supportedAgentActionSet[normalized]; ok {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		invalid = append(invalid, normalized)
	}
	if len(invalid) == 0 {
		return nil
	}
	slices.Sort(invalid)
	return invalid
}

func NormalizeAllowedActions(actions []string) []string {
	if len(actions) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(actions))
	normalized := make([]string, 0, len(actions))
	for _, action := range actions {
		value := strings.TrimSpace(strings.ToLower(action))
		if value == "" {
			continue
		}
		if _, ok := supportedAgentActionSet[value]; !ok {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	if len(normalized) == 0 {
		return nil
	}
	slices.Sort(normalized)
	return normalized
}

// NormalizeCreateIssueLabels cleans a profile's create_issue_labels
// allow-list (#253): entries are trimmed, blanks dropped and duplicates
// (ignoring case) dropped, keeping the first spelling and the given order.
// Nil when nothing is left.
func NormalizeCreateIssueLabels(labels []string) []string {
	var out []string
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if l == "" || slices.ContainsFunc(out, func(have string) bool { return strings.EqualFold(have, l) }) {
			continue
		}
		out = append(out, l)
	}
	return out
}
