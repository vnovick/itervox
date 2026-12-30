package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/server"
)

// `itervox task` (#251): create a New task on the running daemon, from the
// terminal. The daemon creates it (a local task file by default, or a
// tracker issue with --tracker) and dispatches it through its normal
// admission path; --start asks for that at once. --plan ("Create and
// plan") makes it wait for an approved plan and starts drafting one; it is
// the default when agent.new_task_plan_first is on or the template says
// plan, unless --start or --no-plan. --attach uploads files the planner
// and the task's runs get.
//
//	itervox task "<title>" [--instructions <text|@file>] [--profile NAME]
//	    [--backend claude|codex] [--playbook NAME] [--base BRANCH]
//	    [--tracker] [--start | --plan | --no-plan] [--attach PATH ...]
//	    [--template NAME] [--var key=value ...]
//	itervox task --templates

const taskUsage = `usage: itervox task "<title>" [--instructions <text|@file>] [--profile NAME] [--backend claude|codex] [--playbook NAME] [--base BRANCH] [--tracker] [--start | --plan | --no-plan] [--attach PATH ...] [--template NAME] [--var key=value ...]
       itervox task --templates`

func runTask(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fatalExit(taskCommand(ctx, args, os.Stdout, os.Stderr))
}

// varFlags collects repeated --var key=value flags.
type varFlags map[string]string

func (v varFlags) String() string { return "" }

func (v varFlags) Set(s string) error {
	key, value, ok := strings.Cut(s, "=")
	key = strings.TrimSpace(key)
	if !ok || key == "" {
		return fmt.Errorf("--var wants key=value, got %q", s)
	}
	v[key] = value
	return nil
}

// pathFlags collects repeated --attach paths.
type pathFlags []string

func (p *pathFlags) String() string { return strings.Join(*p, ",") }

func (p *pathFlags) Set(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("--attach wants a file path")
	}
	*p = append(*p, s)
	return nil
}

// taskFlags are the flags of `itervox task` besides the daemon's.
type taskFlags struct {
	instructions, profile, backend, playbook, base, template string
	tracker, start, plan, noPlan, templates                  bool
	vars                                                     varFlags
	attach                                                   pathFlags
}

func (f *taskFlags) register(fs *flag.FlagSet) {
	f.vars = varFlags{}
	fs.StringVar(&f.instructions, "instructions", "", "custom instructions (Markdown) for this task; @path reads them from a file, @- from stdin")
	fs.StringVar(&f.profile, "profile", "", "the agent profile to run the task with")
	fs.StringVar(&f.backend, "backend", "", "the backend to run the task on: claude or codex")
	fs.StringVar(&f.playbook, "playbook", "", "the playbook to attach (a name, or none)")
	fs.StringVar(&f.base, "base", "", "the branch the task's worktree starts from and its pull request targets")
	fs.BoolVar(&f.tracker, "tracker", false, "create the task as an issue in the project's tracker instead of a local task")
	fs.BoolVar(&f.start, "start", false, "dispatch the task at once (it still waits for a free slot, guardrails, budgets and dependencies)")
	fs.BoolVar(&f.plan, "plan", false, "plan first: the task waits for an approved plan, and drafting starts now")
	fs.BoolVar(&f.noPlan, "no-plan", false, "do not plan first, whatever agent.new_task_plan_first or the template says")
	fs.Var(&f.attach, "attach", "a file for the planner and the task's runs: a screenshot, a log, a spec (repeatable)")
	fs.StringVar(&f.template, "template", "", "start from the saved template .itervox/tasks/NAME.md")
	fs.Var(f.vars, "var", "a template placeholder value, key=value (repeatable)")
	fs.BoolVar(&f.templates, "templates", false, "list the saved task templates and exit")
}

// taskRequest builds the POST /api/v1/tasks body from the flags and the
// positional title. stdin is read for --instructions @-.
func (f *taskFlags) taskRequest(pos []string, stdin io.Reader) (server.TaskCreateRequest, error) {
	if len(pos) > 1 {
		return server.TaskCreateRequest{}, errors.New("give the title as one argument (quote it)")
	}
	switch {
	case f.start && f.plan:
		return server.TaskCreateRequest{}, errors.New("--start and --plan do not go together: plan first, or start now")
	case f.plan && f.noPlan:
		return server.TaskCreateRequest{}, errors.New("--plan and --no-plan do not go together")
	}
	req := server.TaskCreateRequest{
		Profile: f.profile, Backend: f.backend, Playbook: f.playbook, BaseBranch: f.base,
		Template: f.template, Start: f.start, Plan: f.plan, Where: server.TaskWhereLocal,
	}
	if len(pos) == 1 {
		req.Title = strings.TrimSpace(pos[0])
	}
	if req.Title == "" && req.Template == "" {
		return req, errors.New("a task needs a title (or --template)")
	}
	if f.tracker {
		req.Where = server.TaskWhereTracker
	}
	if len(f.vars) > 0 {
		if req.Template == "" {
			return req, errors.New("--var fills a template's placeholders; pass --template too")
		}
		req.Vars = map[string]string(f.vars)
	}
	text, err := readInstructions(f.instructions, stdin)
	if err != nil {
		return req, err
	}
	req.Instructions = text
	return req, nil
}

// readInstructions returns v, the file @path names, or stdin for @-.
func readInstructions(v string, stdin io.Reader) (string, error) {
	path, isFile := strings.CutPrefix(v, "@")
	if !isFile {
		return v, nil
	}
	if path == "-" {
		raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return "", fmt.Errorf("read the instructions from stdin: %w", err)
		}
		return string(raw), nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the instructions: %w", err)
	}
	return string(raw), nil
}

// taskCommand runs `itervox task` and returns its exit code: 0 created, 1
// the daemon refused or could not be reached, 2 usage.
func taskCommand(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("task", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var df daemonFlags
	df.register(fs)
	var tf taskFlags
	tf.register(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(errOut, "itervox task: "+err.Error())
		return 1
	}
	var req server.TaskCreateRequest
	if !tf.templates {
		if req, err = tf.taskRequest(pos, os.Stdin); err != nil {
			_, _ = fmt.Fprintln(errOut, "itervox task: "+err.Error()+"\n"+taskUsage)
			return 2
		}
	}
	c, err := df.client()
	if err != nil {
		return fail(err)
	}
	rctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	if tf.templates || (!tf.start && !tf.plan && !tf.noPlan) {
		var list server.TaskTemplatesResponse
		if err := c.request(rctx, http.MethodGet, "/task-templates", nil, &list); err != nil {
			return fail(err)
		}
		if tf.templates {
			printTaskTemplates(out, list)
			return 0
		}
		req.Plan = planByDefault(list, req.Template)
	}
	for _, path := range tf.attach {
		id, err := uploadAttachment(rctx, c, path)
		if err != nil {
			return fail(err)
		}
		req.Attachments = append(req.Attachments, id)
	}
	var res server.TaskCreateResult
	if err := c.request(rctx, http.MethodPost, "/tasks", req, &res); err != nil {
		return fail(err)
	}
	where := "a local task"
	if !res.Local {
		where = "a tracker issue"
	}
	if res.State != "" {
		_, _ = fmt.Fprintf(out, "Created %s (%s) in %s: %s\n", res.Identifier, where, res.State, res.Title)
	} else { // a partial create in project mode has no state yet
		_, _ = fmt.Fprintf(out, "Created %s (%s): %s\n", res.Identifier, where, res.Title)
	}
	if res.Attachments > 0 {
		_, _ = fmt.Fprintf(out, "Attached %d file(s).\n", res.Attachments)
	}
	switch {
	case req.Plan && res.Planning:
		_, _ = fmt.Fprintln(out, "Planning: it waits for its plan. Answer the planner and approve on the issue's Plan tab.")
	case req.Plan:
		_, _ = fmt.Fprintf(out, "It waits for a plan, but drafting did not start: %s. Draft it from the issue's Plan tab.\n", res.PlanError)
	case res.Started:
		_, _ = fmt.Fprintln(out, "Dispatch requested; it starts when a slot is free.")
	case res.Warning == "":
		_, _ = fmt.Fprintln(out, "It is picked up by the next poll.")
	}
	if res.Warning != "" {
		// Created, but a write after the create failed (a project board's
		// status): it is not picked up until that is fixed.
		_, _ = fmt.Fprintf(out, "A step after creating it failed: %s. It is not picked up until that is fixed.\n", res.Warning)
	}
	return 0
}

// planByDefault: with neither --start, --plan nor --no-plan, a task plans
// first when agent.new_task_plan_first is on or its template says so, and
// a planner is configured.
func planByDefault(list server.TaskTemplatesResponse, template string) bool {
	if !list.Planner {
		return false
	}
	if list.PlanFirst {
		return true
	}
	for _, t := range list.Templates {
		if t.Name == template {
			return t.Plan
		}
	}
	return false
}

// uploadAttachment uploads the file at path and returns its id.
func uploadAttachment(ctx context.Context, c *daemonClient, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("attach %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("attach %s: not a regular file", path)
	}
	if info.Size() > attachments.MaxBytes {
		return "", fmt.Errorf("attach %s: a file can be at most %d MiB", path, attachments.MaxBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("attach %s: %w", path, err)
	}
	var a attachments.Attachment
	if err := c.upload(ctx, "/attachments?name="+url.QueryEscape(filepath.Base(path)), data, &a); err != nil {
		return "", fmt.Errorf("attach %s: %w", path, err)
	}
	return a.ID, nil
}

func printTaskTemplates(out io.Writer, list server.TaskTemplatesResponse) {
	if len(list.Templates) == 0 {
		_, _ = fmt.Fprintln(out, "No task templates (save one from the New task form, or add .itervox/tasks/<name>.md).")
	}
	for _, t := range list.Templates {
		line := t.Name + " — " + t.Title
		if len(t.Vars) > 0 {
			line += " (vars: " + strings.Join(t.Vars, ", ") + ")"
		}
		_, _ = fmt.Fprintln(out, line)
	}
	for _, p := range list.Problems {
		_, _ = fmt.Fprintf(out, "WARNING: %s: %s\n", p.Path, p.Message)
	}
}
