package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/prwatch"
	"github.com/vnovick/itervox/internal/tracker"
)

// reviewMarker marks a GitHub review itervox review posted.
const reviewMarker = "<!-- itervox:review -->"

// Bounds of a posted review: GitHub caps a body at 65536 characters.
const (
	maxReviewBodyChars    = 60000
	maxReviewComments     = 50
	maxReviewCommentChars = 4000
)

// postReview posts the verdicts as one GitHub review on the head commit
// and returns its URL and event. GitHub refuses (422) a line comment it
// cannot place on the pull request's diff, and a "request changes" on a
// pull request its token opened; each is retried once without it: the
// comments folded into the body, then as a plain comment.
func (s *reviewSession) postReview(ctx context.Context, verdicts []orchestrator.ReviewVerdict, outcome orchestrator.ReviewOutcome) (string, string, error) {
	r := buildReview(s.head, s.pr.Base.Ref, outcome, verdicts, outcome.Blocked && s.opts.requestChanges, true)
	created, err := s.gh.CreateReview(ctx, s.ref, r)
	if unprocessable(err) && len(r.Comments) > 0 {
		r = buildReview(s.head, s.pr.Base.Ref, outcome, verdicts, r.Event == prwatch.ReviewRequestChanges, false)
		created, err = s.gh.CreateReview(ctx, s.ref, r)
	}
	if unprocessable(err) && r.Event == prwatch.ReviewRequestChanges {
		r.Event = prwatch.ReviewComment
		created, err = s.gh.CreateReview(ctx, s.ref, r)
	}
	if err != nil {
		return "", "", err
	}
	return created.HTMLURL, r.Event, nil
}

// unprocessable reports whether GitHub refused the request as invalid.
func unprocessable(err error) bool {
	var apiErr *prwatch.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusUnprocessableEntity
}

// buildReview is the GitHub review of the verdicts: a comment (or, with
// requestChanges, a "request changes") whose body gives the quorum's
// outcome, each reviewer's verdict and reasons, and each line comment
// either on its line (inline) or, when not inline or GitHub could not
// place it, listed in the body. Every text is redacted and bounded. It
// never approves.
func buildReview(head, base string, outcome orchestrator.ReviewOutcome, verdicts []orchestrator.ReviewVerdict, requestChanges, inline bool) prwatch.NewReview {
	r := prwatch.NewReview{CommitID: head, Event: prwatch.ReviewComment}
	if requestChanges {
		r.Event = prwatch.ReviewRequestChanges
	}
	var b strings.Builder
	headline := "passed"
	if outcome.Blocked {
		headline = "changes requested"
	}
	short := head
	if len(short) > 12 {
		short = short[:12]
	}
	fmt.Fprintf(&b, "### Itervox review: %s\n\nReviewed `%s` against `%s`.", headline, short, base)
	if len(verdicts) > 1 {
		fmt.Fprintf(&b, " Quorum `%s`: %d approve, %d block.", outcome.Quorum, outcome.Approvals, outcome.Blocks)
	}
	b.WriteString("\n\n")
	for _, v := range verdicts {
		fmt.Fprintf(&b, "- **%s**: %s", v.Profile, v.Verdict)
		if len(v.Reasons) > 0 {
			fmt.Fprintf(&b, " — %s", oneLine(strings.Join(v.Reasons, "; ")))
		}
		b.WriteString("\n")
	}
	var listed []string
	for _, v := range verdicts {
		for _, c := range v.Comments {
			text := reviewCommentText(c)
			if inline && c.Path != "" && c.Line > 0 && len(r.Comments) < maxReviewComments {
				r.Comments = append(r.Comments, prwatch.LineComment{Path: c.Path, Line: c.Line, Side: prwatch.SideRight, Body: text})
				continue
			}
			where := c.Path
			if c.Line > 0 {
				where = fmt.Sprintf("%s:%d", c.Path, c.Line)
			}
			if where != "" {
				where = "`" + strings.ReplaceAll(where, "`", "'") + "` "
			}
			listed = append(listed, "- "+where+oneLine(text))
		}
	}
	if len(listed) > 0 {
		b.WriteString("\n#### Comments\n\n" + strings.Join(listed, "\n") + "\n")
	}
	b.WriteString("\n_Posted by `itervox review`, which comments and never approves: a person decides the merge._\n\n" + reviewMarker)
	r.Body = tracker.MarkManagedComment(clipChars(logging.RedactString(b.String()), maxReviewBodyChars))
	return r
}

// reviewCommentText is a line comment's text: its priority, then its
// body, redacted and bounded.
func reviewCommentText(c orchestrator.ReviewComment) string {
	text := c.Body
	if c.Priority != "" {
		text = "**" + c.Priority + "** " + text
	}
	return clipChars(logging.RedactString(text), maxReviewCommentChars)
}

// clipChars cuts s to at most n characters, ending a cut text with "…".
func clipChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n-1]) + "…"
}
