package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/server"
)

// itervox plan (#410): drive an issue's plan from a script or another agent
// CLI over the routes the dashboard's Plan tab uses, with the same daemon
// flags, auth and error handling as the other client commands. Exit codes:
// 0 done, 1 the daemon refused (its message printed) or could not be
// reached, 2 usage.

const planUsage = `usage: itervox plan show <issue> [--json]
       itervox plan draft <issue> [--note-file PATH|-] [--attach PATH ...] [--json]
       itervox plan answer <issue> [--answer Q1=2 ...] [--other Q2=<text> ...] [--message-file PATH|-] [--attach PATH ...] [--json]
       itervox plan approve <issue> [--answer Q1=2 ...] [--other Q2=<text> ...] [--move-to-active=false] [--json]
       itervox plan split <issue> [--answer Q1=2 ...] [--other Q2=<text> ...] [--dispatch=false] [--json]
  --url, --workflow or --project choose the daemon, as for the other commands.`

func runPlan(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fatalExit(planCommand(ctx, args, os.Stdin, os.Stdout, os.Stderr))
}

// answerFlags collects repeated QUESTION=value flags (--answer, --other).
type answerFlags struct {
	name  string
	pairs [][2]string
}

func (a *answerFlags) String() string { return "" }

func (a *answerFlags) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if k = strings.TrimSpace(k); !ok || k == "" {
		return fmt.Errorf("--%s wants QUESTION=value, such as Q1=2", a.name)
	}
	a.pairs = append(a.pairs, [2]string{k, v})
	return nil
}

// planCommand runs `itervox plan <subcommand>` and returns its exit code.
func planCommand(ctx context.Context, args []string, stdin io.Reader, out, errOut io.Writer) int {
	usage := func(msg string) int {
		if msg != "" {
			_, _ = fmt.Fprintln(errOut, "itervox plan: "+msg)
		}
		_, _ = fmt.Fprintln(errOut, planUsage)
		return 2
	}
	if len(args) == 0 {
		return usage("")
	}
	sub := args[0]
	fs := flag.NewFlagSet("plan "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	var df daemonFlags
	df.register(fs)
	asJSON := fs.Bool("json", false, "print the API's answer as JSON, as it returns it")
	picks, words := &answerFlags{name: "answer"}, &answerFlags{name: "other"}
	var attach pathFlags
	var noteFile, messageFile *string
	var moveToActive, dispatch *bool
	switch sub {
	case "show":
	case "draft":
		noteFile = fs.String("note-file", "", "guidance for the planner from a file (- for stdin)")
		fs.Var(&attach, "attach", "a file for the planner: a screenshot, a log, a spec (repeatable)")
	case "answer", "approve", "split":
		fs.Var(picks, "answer", "QUESTION=N: answer with option N, as `itervox plan show` numbers them (repeatable)")
		fs.Var(words, "other", "QUESTION=text: answer in your own words (repeatable)")
		switch sub {
		case "answer":
			messageFile = fs.String("message-file", "", "what you write to the planner, from a file (- for stdin)")
			fs.Var(&attach, "attach", "a file for the planner (repeatable)")
		case "approve":
			moveToActive = fs.Bool("move-to-active", true, "move an issue outside the active states to the first one, so it is dispatched")
		case "split":
			dispatch = fs.Bool("dispatch", true, "create the sub-issues in the first active state (false: the first backlog state)")
		}
	default:
		return usage("unknown subcommand " + strconv.Quote(sub))
	}
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		return usage("give one issue identifier")
	}
	id := pos[0]
	fail := func(err error) int {
		_, _ = fmt.Fprintln(errOut, "itervox plan "+sub+": "+err.Error())
		return 1
	}
	c, err := df.client()
	if err != nil {
		return fail(err)
	}
	rctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	path := "/issues/" + url.PathEscape(id) + "/plan"
	printJSON := func(raw json.RawMessage) int {
		_, _ = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
		return 0
	}

	var raw json.RawMessage
	var cur server.PlanResponse
	if sub != "draft" { // every other subcommand reads the plan first
		if err := c.request(rctx, http.MethodGet, path, nil, &raw); err != nil {
			return fail(err)
		}
		if err := json.Unmarshal(raw, &cur); err != nil {
			return fail(fmt.Errorf("the daemon's plan does not parse: %w", err))
		}
	}
	answers, err := planAnswers(cur, picks, words)
	if err != nil {
		return usage(err.Error())
	}
	switch sub {
	case "show":
		if *asJSON {
			return printJSON(raw)
		}
		printPlan(out, cur)
		return 0
	case "draft", "answer":
		file := noteFile
		if sub == "answer" {
			file = messageFile
		}
		text, err := readPlanText(*file, stdin)
		if err != nil {
			return usage(err.Error())
		}
		var ids []string
		for _, p := range attach {
			aid, err := uploadAttachment(rctx, c, p)
			if err != nil {
				return fail(err)
			}
			ids = append(ids, aid)
		}
		var body any = server.PlanDraftRequest{Note: text, Attachments: ids}
		route := path
		if sub == "answer" {
			body, route = server.PlanContinueRequest{Answers: answers, Message: text, Attachments: ids}, path+"/continue"
		}
		if err := c.request(rctx, http.MethodPost, route, body, &raw); err != nil {
			return fail(err)
		}
		if *asJSON {
			return printJSON(raw)
		}
		var p server.PlanResponse
		_ = json.Unmarshal(raw, &p)
		_, _ = fmt.Fprintf(out, "Drafting plan v%d for %s; `itervox plan show %s` shows it when it is ready.\n", p.Revision, id, id)
	case "approve":
		if err := c.request(rctx, http.MethodPost, path+"/approve", server.PlanApproveRequest{Answers: answers, MoveToActive: moveToActive}, &raw); err != nil {
			return fail(err)
		}
		if *asJSON {
			return printJSON(raw)
		}
		var res server.PlanApproveResponse
		_ = json.Unmarshal(raw, &res)
		_, _ = fmt.Fprintf(out, "Approved plan v%d for %s; the issue's next worker run takes it.\n", res.Plan.Revision, id)
		switch {
		case res.Resumed:
			_, _ = fmt.Fprintln(out, "It resumes in place.")
		case res.MovedTo != "":
			_, _ = fmt.Fprintf(out, "Moved to %s; it is dispatched when a slot is free.\n", res.MovedTo)
		}
	case "split":
		if err := c.request(rctx, http.MethodPost, path+"/split", server.PlanSplitRequest{Answers: answers, Dispatch: dispatch}, &raw); err != nil {
			return fail(err)
		}
		if *asJSON {
			return printJSON(raw)
		}
		var res struct {
			Plan server.PlanResponse `json:"plan"`
		}
		_ = json.Unmarshal(raw, &res)
		_, _ = fmt.Fprintf(out, "Split %s into %d sub-issues:\n", id, len(res.Plan.Children))
		for _, ch := range res.Plan.Children {
			_, _ = fmt.Fprintf(out, "  %s  (step %s)\n", ch.Identifier, ch.StepID)
		}
	}
	return 0
}

// planAnswers is each question's answer as the dashboard sends it: what
// the flags give (an option by its number in `itervox plan show`, or the
// person's own words), else the answer saved on the plan, else the option
// the planner recommended. A question none of them answers is left out.
func planAnswers(p server.PlanResponse, picks, words *answerFlags) (map[string]string, error) {
	byID := map[string]issueplan.Question{}
	ids := make([]string, 0, len(p.Questions))
	for _, q := range p.Questions {
		byID[strings.ToLower(q.ID)] = q
		ids = append(ids, q.ID)
	}
	question := func(name string) (issueplan.Question, error) {
		q, ok := byID[strings.ToLower(strings.TrimSpace(name))]
		if !ok {
			if len(ids) == 0 {
				return q, fmt.Errorf("the plan has no open question %s", name)
			}
			return q, fmt.Errorf("the plan has no question %s; its questions are %s", name, strings.Join(ids, ", "))
		}
		return q, nil
	}
	given := map[string]string{}
	for _, kv := range picks.pairs {
		q, err := question(kv[0])
		if err != nil {
			return nil, err
		}
		if len(q.Options) == 0 {
			return nil, fmt.Errorf("question %s has no options: answer it with --other %s=<text>", q.ID, kv[0])
		}
		n, err := strconv.Atoi(strings.TrimSpace(kv[1]))
		if err != nil || n < 1 || n > len(q.Options) {
			return nil, fmt.Errorf("--answer %s=%s: pick an option from 1 to %d (`itervox plan show` lists them)", kv[0], kv[1], len(q.Options))
		}
		given[q.ID] = q.Options[n-1]
	}
	for _, kv := range words.pairs {
		q, err := question(kv[0])
		if err != nil {
			return nil, err
		}
		if _, twice := given[q.ID]; twice {
			return nil, fmt.Errorf("question %s is answered twice", q.ID)
		}
		text := strings.TrimSpace(kv[1])
		if text == "" {
			return nil, fmt.Errorf("--other %s= needs your answer", kv[0])
		}
		given[q.ID] = text
	}
	out := map[string]string{}
	for _, q := range p.Questions {
		switch {
		case given[q.ID] != "":
			out[q.ID] = given[q.ID]
		case p.Answers[q.ID] != "":
			out[q.ID] = p.Answers[q.ID]
		case q.Recommended != nil && *q.Recommended >= 0 && *q.Recommended < len(q.Options):
			out[q.ID] = q.Options[*q.Recommended]
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// readPlanText is the text of path ("" for none, "-" for stdin), at most
// issueplan.MaxNoteBytes: the routes refuse more.
func readPlanText(path string, stdin io.Reader) (string, error) {
	if path == "" {
		return "", nil
	}
	r := stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, issueplan.MaxNoteBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > issueplan.MaxNoteBytes {
		return "", errors.New("the text is over 16 KiB, which the daemon refuses: attach it as a file with --attach instead")
	}
	return string(raw), nil
}

// printPlan writes the plan for a person: its status, steps, the open
// questions with their options numbered as --answer takes them, the
// assumptions, risks and checks.
func printPlan(out io.Writer, p server.PlanResponse) {
	w := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	w("%s plan v%d: %s\n", p.Identifier, p.Revision, p.Status)
	if p.Error != "" {
		w("Error: %s\n", p.Error)
	}
	if p.Summary != "" {
		w("\n%s\n", p.Summary)
	}
	if p.Reply != "" {
		w("\nPlanner: %s\n", p.Reply)
	}
	if len(p.Steps) > 0 {
		w("\nSteps:\n")
		for i, st := range p.Steps {
			w("  %d. %s", i+1, st.Title)
			if st.Size != "" {
				w(" (%s)", st.Size)
			}
			w("\n")
			if len(st.Files) > 0 {
				w("     files: %s\n", strings.Join(st.Files, ", "))
			}
			if len(st.DependsOn) > 0 {
				w("     after: %s\n", strings.Join(st.DependsOn, ", "))
			}
		}
	}
	if len(p.Questions) > 0 {
		w("\nOpen questions (answer with --answer ID=N or --other ID=text; the planner's pick stands otherwise):\n")
		for _, q := range p.Questions {
			w("  %s  %s\n", q.ID, q.Text)
			for i, opt := range q.Options {
				w("      %d. %s", i+1, opt)
				if q.Recommended != nil && *q.Recommended == i {
					w(" (recommended)")
				}
				w("\n")
			}
			if a := p.Answers[q.ID]; a != "" {
				w("      answered: %s\n", a)
			}
		}
	}
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		w("\n%s:\n", title)
		for _, it := range items {
			w("  - %s\n", it)
		}
	}
	list("Assumptions", p.Assumptions)
	list("Risks", p.Risks)
	list("Done means", p.Checks)
	if len(p.Children) > 0 {
		w("\nSub-issues:\n")
		for _, ch := range p.Children {
			w("  %s  (step %s)\n", ch.Identifier, ch.StepID)
		}
	}
}
