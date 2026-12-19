package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vnovick/itervox/internal/knowledge"
)

// knowledgeUsage is `itervox knowledge` with no or a bad subcommand.
const knowledgeUsage = `usage: itervox knowledge <command> [--workflow WORKFLOW.md]
  status             every project's brief: stale sections, pending proposal, last check
  show <slug>        print the approved brief (--proposal: the pending proposal)
  approve <slug>     make the pending proposal the brief (.itervox/knowledge/<slug>.md)
  reject <slug>      discard the pending proposal (the same sources and answers are not proposed again)
  refresh [slug]     ask the running daemon to re-read the tracker now (all projects without a slug)`

// runKnowledge is `itervox knowledge` (the project brief).
func runKnowledge(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fatalExit(knowledgeCommand(ctx, args, os.Stdout, os.Stderr))
}

// knowledgeCommand runs one subcommand and returns its exit code: 0 done,
// 1 failed, 2 usage. status, show, approve and reject work on the files and
// need no daemon; refresh asks the daemon.
func knowledgeCommand(ctx context.Context, args []string, out, errOut io.Writer) int {
	usage := func(msg string) int {
		if msg != "" {
			_, _ = fmt.Fprintln(errOut, "itervox knowledge: "+msg)
		}
		_, _ = fmt.Fprintln(errOut, knowledgeUsage)
		return 2
	}
	if len(args) == 0 {
		return usage("")
	}
	sub := args[0]
	fs := flag.NewFlagSet("knowledge "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	var df daemonFlags
	df.register(fs)
	proposal := fs.Bool("proposal", false, "show: print the pending proposal instead of the brief")
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return 2
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(errOut, "itervox knowledge "+sub+": "+err.Error())
		return 1
	}
	store := knowledge.Store{WorkflowPath: df.workflow}
	oneSlug := func() (string, bool) {
		if len(pos) != 1 {
			return "", false
		}
		return pos[0], true
	}
	switch sub {
	case "status":
		if len(pos) != 0 {
			return usage("status takes no arguments")
		}
		printKnowledgeStatus(store.List(), out)
	case "show":
		slug, ok := oneSlug()
		if !ok {
			return usage("show takes one project slug")
		}
		if !knowledge.ValidSlug(slug) {
			return fail(knowledge.ErrBadSlug)
		}
		// Read only the file asked for, and report a file that exists but
		// cannot be read or parsed as that, not as "none".
		if *proposal {
			p, err := store.Proposal(slug)
			if err != nil {
				return fail(err)
			}
			if p == nil {
				return fail(knowledge.ErrNoProposal)
			}
			_, _ = fmt.Fprint(out, p.Brief)
			return 0
		}
		brief, err := store.Brief(slug)
		if err != nil {
			return fail(fmt.Errorf("read %s's brief: %w", slug, err))
		}
		if brief == "" {
			return fail(fmt.Errorf("%s has no approved brief (itervox knowledge status shows proposals)", slug))
		}
		_, _ = fmt.Fprint(out, brief)
	case "approve", "reject":
		slug, ok := oneSlug()
		if !ok {
			return usage(sub + " takes one project slug")
		}
		act := store.Reject
		if sub == "approve" {
			act = store.Approve
		}
		p, err := act(slug)
		if err != nil {
			return fail(err)
		}
		if sub == "approve" {
			_, _ = fmt.Fprintf(out, "Approved the %s brief (drafted by %s): %s — review and commit it.\n", slug, p.DraftedBy, store.BriefPath(slug))
		} else {
			_, _ = fmt.Fprintf(out, "Rejected the %s proposal; %s.\n", slug, rejectedWhat(p, store, slug))
		}
	case "refresh":
		if len(pos) > 1 {
			return usage("refresh takes at most one project slug")
		}
		slug := ""
		if len(pos) == 1 {
			slug = pos[0]
			if !knowledge.ValidSlug(slug) {
				return fail(knowledge.ErrBadSlug)
			}
		}
		c, err := df.client()
		if err != nil {
			return fail(err)
		}
		rctx, cancel := context.WithTimeout(ctx, clientTimeout)
		defer cancel()
		if err := c.request(rctx, http.MethodPost, "/knowledge/refresh", map[string]string{"slug": slug}, nil); err != nil {
			return fail(err)
		}
		what := "every project"
		if slug != "" {
			what = slug
		}
		_, _ = fmt.Fprintf(out, "Asked the daemon to refresh %s; check with itervox knowledge status.\n", what)
	default:
		return usage("unknown command " + sub)
	}
	return 0
}

// rejectedWhat says what a rejected proposal keeps from being proposed
// again: its tracker sources, the answers it added (the answers the
// manager keeps using), or both.
func rejectedWhat(p knowledge.Proposal, store knowledge.Store, slug string) string {
	if p.Reason == knowledge.ReasonFacts {
		return "the answers it added will not be proposed again"
	}
	if brief, err := store.Brief(slug); err == nil && len(knowledge.AddedAnswers(p.Brief, brief)) > 0 {
		return "neither the same sources nor the answers it added will be proposed again"
	}
	return "the same sources will not be proposed again"
}

// printKnowledgeStatus prints one block per project.
func printKnowledgeStatus(views []knowledge.ProjectView, out io.Writer) {
	if len(views) == 0 {
		_, _ = fmt.Fprintln(out, "No project briefs yet. Turn on knowledge.enabled; the daemon proposes one per Linear project it polls.")
		return
	}
	for _, v := range views {
		state := "no brief"
		if v.Brief != "" {
			state = fmt.Sprintf("brief, %d cited sources", len(v.Citations))
		}
		_, _ = fmt.Fprintf(out, "%s: %s\n", v.Slug, state)
		if s := knowledgeStaleLine(v.Status.Staleness); s != "" {
			_, _ = fmt.Fprintf(out, "  stale: %s\n", s)
		}
		if p := v.Proposal; p != nil {
			_, _ = fmt.Fprintf(out, "  proposal waiting (%s, drafted by %s, %s): itervox knowledge show %s --proposal\n",
				p.Reason, p.DraftedBy, p.CreatedAt.Format(time.RFC3339), v.Slug)
		}
		if n := len(v.AddedAnswers); n > 0 {
			ids := make([]string, 0, n)
			for _, c := range v.AddedAnswers {
				ids = append(ids, c.Key())
			}
			what := "1 answer"
			if n != 1 {
				what = fmt.Sprintf("%d answers", n)
			}
			_, _ = fmt.Fprintf(out, "  it adds %s the manager keeps using: %s\n", what, strings.Join(ids, ", "))
		}
		if !v.Status.CheckedAt.IsZero() {
			_, _ = fmt.Fprintf(out, "  last checked %s\n", v.Status.CheckedAt.Format(time.RFC3339))
		}
		if v.Status.Error != "" {
			_, _ = fmt.Fprintf(out, "  last refresh failed: %s\n", v.Status.Error)
		}
		if v.Err != "" {
			_, _ = fmt.Fprintf(out, "  unreadable: %s\n", v.Err)
		}
	}
}

// knowledgeStaleLine summarises a staleness report ("" when nothing
// changed).
func knowledgeStaleLine(s knowledge.Staleness) string {
	var parts []string
	if len(s.Stale) > 0 {
		parts = append(parts, "changed "+strings.Join(s.Stale, ", "))
	}
	if len(s.Removed) > 0 {
		parts = append(parts, "removed "+strings.Join(s.Removed, ", "))
	}
	if len(s.New) > 0 {
		parts = append(parts, "new "+strings.Join(s.New, ", "))
	}
	return strings.Join(parts, "; ")
}

// staleKnowledgeBriefs is the doctor's view: the projects whose approved
// brief the last refresh found stale.
func staleKnowledgeBriefs(workflowPath string) []string {
	var out []string
	for _, v := range (knowledge.Store{WorkflowPath: workflowPath}).List() {
		if v.Brief != "" && v.Status.Staleness.Any() {
			out = append(out, v.Slug+" ("+knowledgeStaleLine(v.Status.Staleness)+")")
		}
	}
	return out
}
