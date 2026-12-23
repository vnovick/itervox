package orchestrator

import "time"

func automationTriggerBindings(automation *AutomationDispatch) map[string]any {
	if automation == nil {
		return nil
	}
	trigger := automation.Trigger
	return map[string]any{
		"trigger": map[string]any{
			"type":                     trigger.Type,
			"fired_at":                 trigger.FiredAt.Format(time.RFC3339),
			"automation_id":            trigger.AutomationID,
			"cron":                     trigger.Cron,
			"timezone":                 trigger.Timezone,
			"trigger_state":            trigger.TriggerState,
			"input_context":            trigger.InputContext,
			"blocked_profile":          trigger.BlockedProfile,
			"blocked_backend":          trigger.BlockedBackend,
			"previous_state":           trigger.PreviousState,
			"current_state":            trigger.CurrentState,
			"error_message":            trigger.ErrorMessage,
			"will_retry":               trigger.WillRetry,
			"retry_attempt":            trigger.RetryAttempt,
			"retry_backoff_ms":         trigger.RetryBackoffMs,
			"comment_id":               trigger.CommentID,
			"comment_body":             trigger.CommentBody,
			"comment_author_id":        trigger.CommentAuthorID,
			"comment_author_name":      trigger.CommentAuthorName,
			"comment_created_at":       trigger.CommentCreatedAt,
			"pr_url":                   trigger.PRURL,
			"pr_branch":                trigger.PRBranch,
			"pr_base_branch":           trigger.PRBaseBranch,
			"pr_number":                trigger.PRNumber,
			"head_sha":                 trigger.HeadSHA,
			"check_name":               trigger.CheckName,
			"check_conclusion":         trigger.CheckConclusion,
			"check_completed_at":       formatOptionalTriggerTime(trigger.CheckCompletedAt),
			"base_also_failing":        trigger.BaseAlsoFailing,
			"mergeable_state":          trigger.MergeableState,
			"previous_mergeable_state": trigger.PreviousMergeableState,
			"review_id":                trigger.ReviewID,
			"review_author":            trigger.ReviewAuthor,
			"review_state":             trigger.ReviewState,
			"review_submitted_at":      formatOptionalTriggerTime(trigger.ReviewSubmittedAt),
			"event_source":             trigger.EventSource,
			"failed_profile":           trigger.FailedProfile,
			"failed_backend":           trigger.FailedBackend,
			"prompt_tokens_total":      trigger.PromptTokensTotal,
			"completion_tokens_total":  trigger.CompletionTokensTotal,
			"switched_to_profile":      trigger.SwitchedToProfile,
			"switched_to_backend":      trigger.SwitchedToBackend,
			"resolved_blockers":        trigger.ResolvedBlockers,
			"previously_blocked_by":    trigger.PreviouslyBlockedBy,
			"dependency_audit_version": trigger.DependencyAuditVersion,
			"dependency_unblocked_at":  formatOptionalTriggerTime(trigger.DependencyUnblockedAt),
			"move_to_state":            trigger.MoveToState,
			// #389: a PR lane's run; empty or zero for any other run.
			"events":                prLaneEventBindings(trigger.Events),
			"round":                 trigger.Round,
			"rounds_by_kind":        prLaneRoundBindings(trigger.RoundsByKind),
			"previous_runs_on_head": trigger.PreviousRunsOnHead,
			"comment": map[string]any{
				"id":          trigger.CommentID,
				"body":        trigger.CommentBody,
				"author_id":   trigger.CommentAuthorID,
				"author_name": trigger.CommentAuthorName,
				"created_at":  trigger.CommentCreatedAt,
			},
		},
	}
}

func formatOptionalTriggerTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.Format(time.RFC3339)
}

// prLaneEventBindings is trigger.events (#389): one map per event a PR lane
// coalesced into the run, oldest first; empty for any other run.
func prLaneEventBindings(events []PRLaneEvent) []map[string]any {
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		out = append(out, map[string]any{
			"type":             e.Type,
			"kind":             e.Kind,
			"automation_id":    e.AutomationID,
			"check_name":       e.CheckName,
			"check_conclusion": e.CheckConclusion,
			"head_sha":         e.HeadSHA,
			"review_state":     e.ReviewState,
			"review_author":    e.ReviewAuthor,
			"mergeable_state":  e.MergeableState,
			"fired_at":         formatOptionalTriggerTime(e.FiredAt),
		})
	}
	return out
}

// prLaneRoundBindings is trigger.rounds_by_kind (#389): the PR lane's
// rounds per kind before the run; empty for any other run.
func prLaneRoundBindings(rounds map[string]int) map[string]any {
	out := make(map[string]any, len(rounds))
	for kind, n := range rounds {
		out[kind] = n
	}
	return out
}
