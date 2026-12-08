package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
)

// `itervox quickstart` (#74): one command from a repository to a first run.
// For a new workflow it detects the tracker, agent CLIs, local model
// servers, CI, deploy tools and test commands, shows the plan and asks
// before writing anything (quickstart_plan.go; --yes answers, no terminal
// prints the plan and stops). Then it writes the workflow, gets the tracker
// credential in place, creates missing GitHub labels and runs doctor,
// printing only its failures. A new local workflow gets a demo issue and
// the command that runs it (quickstart_demo.go); otherwise quickstart starts
// the daemon in the background and waits for it to report ready.
//
// Re-running is safe: an existing schema-2 workflow is kept as is, an older
// one is migrated only after confirmation, nothing is overwritten without
// asking, and a daemon that is already running is reported instead of
// started twice.

const quickstartDefaultReadyTimeout = 90 * time.Second

type quickstartOptions struct {
	Dir          string
	Workflow     string
	Tracker      string
	Runner       string
	Yes          bool
	NoStart      bool
	ReadyTimeout time.Duration
	// ModelServer adds a `local` profile on this model server without
	// asking (quickstart_local_model.go); NoLocalModel skips the step.
	ModelServer  string
	NoLocalModel bool
	// NoDemo skips the demo issue a new local workflow gets
	// (quickstart_demo.go); quickstart then starts the daemon as before.
	NoDemo bool
	// NonInteractive: nobody can answer the plan's confirmation (stdin is
	// not a terminal and --yes is not set). The plan is printed and nothing
	// is written.
	NonInteractive bool

	// The plan's model-server probe, reused by the local-model step so
	// the ports are probed once.
	detectedModelServers []detectedModelServer
	modelServersProbed   bool
}

// quickstartGHTokenTimeout bounds `gh auth token`.
const quickstartGHTokenTimeout = 10 * time.Second

// Seams tests replace: PATH lookup, `gh auth token`, and the daemon command.
var (
	quickstartLookPath = exec.LookPath
	quickstartGHToken  = func(ctx context.Context) (string, error) {
		out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(out)), nil
	}
	// quickstartDaemonCommand builds the command that runs the daemon for
	// workflowPath (absolute): this same binary with -workflow.
	quickstartDaemonCommand = func(workflowPath string) (*exec.Cmd, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return exec.Command(exe, "-workflow", workflowPath), nil
	}
)

func runQuickstart(args []string) {
	opts, err := quickstartOptionsFromArgs(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		_, _ = fmt.Fprintf(os.Stderr, "itervox quickstart: %v\n", err)
		fatalExit(2)
	}
	if code := quickstart(opts, os.Stdin, os.Stdout); code != 0 {
		fatalExit(code)
	}
}

// quickstartStdinIsTerminal is stdinIsTerminal; tests replace it.
var quickstartStdinIsTerminal = stdinIsTerminal

// quickstartOptionsFromArgs parses the flags and decides whether anyone can
// answer the plan's confirmation: not when stdin is not a terminal and
// --yes is not set.
func quickstartOptionsFromArgs(args []string) (quickstartOptions, error) {
	opts, err := parseQuickstartFlags(args)
	if err != nil {
		return opts, err
	}
	opts.NonInteractive = !opts.Yes && !quickstartStdinIsTerminal()
	return opts, nil
}

func parseQuickstartFlags(args []string) (quickstartOptions, error) {
	fs := flag.NewFlagSet("quickstart", flag.ContinueOnError)
	opts := quickstartOptions{ReadyTimeout: quickstartDefaultReadyTimeout}
	fs.StringVar(&opts.Dir, "dir", ".", "repository directory")
	fs.StringVar(&opts.Workflow, "workflow", "", "workflow path (default <dir>/WORKFLOW.md)")
	fs.StringVar(&opts.Tracker, "tracker", "", "tracker kind for a new workflow: github, linear or local (default: detected)")
	fs.StringVar(&opts.Runner, "runner", "", "agent CLI for a new workflow: claude or codex (default: detected)")
	fs.BoolVar(&opts.Yes, "yes", false, "answer yes to every confirmation")
	fs.BoolVar(&opts.Yes, "y", false, "shorthand for --yes")
	fs.BoolVar(&opts.NoStart, "no-start", false, "stop after the checks; do not start the daemon")
	fs.DurationVar(&opts.ReadyTimeout, "ready-timeout", quickstartDefaultReadyTimeout, "how long to wait for the daemon to report ready")
	fs.StringVar(&opts.ModelServer, "model-server", "", "add a profile named local whose agent uses the model server at `URL`, without asking; the URL includes its port, http://127.0.0.1:<port> (no port is assumed)")
	fs.BoolVar(&opts.NoLocalModel, "no-local-model", false, "do not look for or ask about a local model server")
	fs.BoolVar(&opts.NoDemo, "no-demo", false, "with the local tracker, do not write the demo issue DEMO-1 (and start the daemon instead of printing the demo command)")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() > 0 {
		return opts, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if opts.ModelServer != "" && opts.NoLocalModel {
		return opts, errors.New("--model-server and --no-local-model exclude each other")
	}
	if err := config.CheckModelServerValue(opts.ModelServer); err != nil {
		return opts, fmt.Errorf("--model-server %q: %w", opts.ModelServer, err)
	}
	switch opts.Tracker {
	case "", "github", "linear", "local":
	default:
		return opts, fmt.Errorf("unknown --tracker %q (github, linear or local)", opts.Tracker)
	}
	switch opts.Runner {
	case "", "claude", "codex":
	default:
		return opts, fmt.Errorf("unknown --runner %q (claude or codex)", opts.Runner)
	}
	return opts, nil
}

// quickstart runs every step and returns the exit code.
func quickstart(opts quickstartOptions, in io.Reader, out io.Writer) int {
	reader := bufio.NewReader(in)
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		return 1
	}
	workflowPath := opts.Workflow
	if workflowPath == "" {
		workflowPath = filepath.Join(dir, "WORKFLOW.md")
	}
	if workflowPath, err = filepath.Abs(workflowPath); err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		return 1
	}
	if opts.Workflow != "" && opts.Dir == "." {
		// --workflow alone: the repository is the workflow's directory.
		dir = filepath.Dir(workflowPath)
	}
	itervoxDir := filepath.Join(filepath.Dir(workflowPath), ".itervox")
	// main() loads .itervox/.env relative to the current directory; with
	// --dir/--workflow the project's own file must be loaded too, or a token
	// already saved there is not seen. Variables already set win.
	loadDotEnvFrom(filepath.Dir(workflowPath))

	// 1. Workflow: keep, migrate (asked) or create (after the plan is
	// confirmed).
	demo := false
	if _, statErr := os.Stat(workflowPath); statErr == nil {
		if code := quickstartExistingWorkflow(workflowPath, opts.Yes, reader, out); code != 0 {
			return code
		}
	} else if !os.IsNotExist(statErr) {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", statErr)
		return 1
	} else {
		det, err := detectQuickstart(dir, opts.Tracker, opts.Runner)
		if err != nil {
			_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
			return 1
		}
		findings := detectQuickstartFindings(dir, det, opts)
		if opts.ModelServer == "" && !opts.NoLocalModel {
			opts.detectedModelServers, opts.modelServersProbed = findings.ModelServers, true
		}
		renderQuickstartPlan(out, findings, workflowPath)
		if code, proceed := quickstartConfirmPlan(opts, reader, out); !proceed {
			return code
		}
		if err := scaffoldWorkflow(workflowPath, dir, det.Tracker, det.Runner, initOptions{}, out); err != nil {
			_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
			return 1
		}
		ensureEnvStub(itervoxDir, det.Tracker)
		if det.Tracker == "local" {
			seedLocalIssues(filepath.Join(itervoxDir, "issues"), out)
			if findings.Demo {
				demo = writeDemoIssue(filepath.Join(itervoxDir, "issues"), firstTestCommand(findings.Checks), out)
			}
		}
		if err := finalizeItervoxGitignore(itervoxDir); err != nil {
			_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		}
		scaffoldPlaybooks(itervoxDir, "itervox quickstart", out) // #218
		offerIssueTemplate(dir, det.Tracker, opts.Yes, reader, out)
	}

	// 2. A daemon already running for this workflow is the end state.
	if url, running := quickstartRunningDaemon(workflowPath); running {
		_, _ = fmt.Fprintf(out, "itervox quickstart: the daemon is already running for %s\n", workflowPath)
		quickstartPrintAccess(out, workflowPath, url)
		return 0
	}

	// A daemon that died without cleaning up leaves HEARTBEAT.md and
	// dashboard_url behind; the next daemon rewrites both, and doctor would
	// otherwise stop here on them.
	quickstartClearStaleRuntimeFiles(workflowPath, out)

	// 3. Tracker credential.
	if code := quickstartCredential(workflowPath, itervoxDir, opts.Yes, reader, out); code != 0 {
		return code
	}

	// 4. Missing GitHub labels (asked) and the doctor checks, in-process;
	// only failures are printed, with their fixes.
	if code := quickstartDoctor(workflowPath, opts.Yes, reader, out); code != 0 {
		return code
	}

	// 5. Optional: a `local` profile on a model server (asked).
	if code := quickstartLocalModel(workflowPath, opts, reader, out); code != 0 {
		return code
	}

	// 6a. A new local workflow with its demo issue: the first run is one
	// command away. The daemon is not started here, or it would pick up
	// DEMO-1 itself while `itervox run` runs it.
	if demo {
		printDemoNextSteps(out, workflowPath)
		return 0
	}

	if opts.NoStart {
		_, _ = fmt.Fprintf(out, "itervox quickstart: not starting the daemon (--no-start); run `itervox -workflow %s`\n", workflowPath)
		printTrackerNextSteps(out, workflowPath, false)
		return 0
	}

	// 6. Start the daemon and wait for it to be ready.
	url, err := quickstartStartDaemon(workflowPath, itervoxDir, opts.ReadyTimeout, out)
	if err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		return 1
	}
	quickstartPrintAccess(out, workflowPath, url)
	_, _ = fmt.Fprintf(out, "Stop it with: itervox stop -workflow %s\n", workflowPath)
	printTrackerNextSteps(out, workflowPath, true)
	return 0
}

// quickstartConfirmPlan asks whether to write the plan's setup. It returns
// proceed, or the exit code to stop with: without a terminal (and without
// --yes) nothing is written and the way to go on is printed.
func quickstartConfirmPlan(opts quickstartOptions, in *bufio.Reader, out io.Writer) (int, bool) {
	switch {
	case opts.Yes:
		_, _ = fmt.Fprintln(out, "Write this setup? [Y/n] y (preset)")
		return 0, true
	case opts.NonInteractive:
		_, _ = fmt.Fprintln(out, "itervox quickstart: nothing was written: there is no terminal to confirm the plan on.")
		_, _ = fmt.Fprintln(out, "  Re-run in a terminal to confirm it, or with --yes to write it as shown (add --tracker/--runner to change a choice).")
		return 1, false
	}
	_, _ = fmt.Fprint(out, "Write this setup? [Y/n] ")
	line, err := in.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	if (answer == "" && err == nil) || answer == "y" || answer == "yes" {
		return 0, true
	}
	_, _ = fmt.Fprintln(out, "\nitervox quickstart: nothing was written. Change a choice with --tracker or --runner and run it again.")
	return 1, false
}

// quickstartExistingWorkflow keeps a schema-2 workflow and migrates an older
// one after confirmation.
func quickstartExistingWorkflow(workflowPath string, yes bool, in *bufio.Reader, out io.Writer) int {
	version, err := workflowSchemaVersion(workflowPath)
	if err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		return 1
	}
	if version == config.LatestWorkflowSchemaVersion {
		_, _ = fmt.Fprintf(out, "itervox quickstart: using the existing %s\n", workflowPath)
		return 0
	}
	if !confirmPrompt(in, out, yes, fmt.Sprintf("%s uses workflow schema %d; migrate it to schema %d with `itervox init --update` (a .bak copy is kept)?", workflowPath, version, config.LatestWorkflowSchemaVersion)) {
		_, _ = fmt.Fprintf(out, "itervox quickstart: left %s unchanged; migrate it with `itervox init --update --workflow %s`, then re-run.\n", workflowPath, workflowPath)
		return 1
	}
	result, err := migrateWorkflowToSchema2(workflowPath, false, time.Now().UTC())
	if err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(out, "itervox quickstart: migrated %s (backup %s)\n", workflowPath, result.BackupPath)
	itervoxDir := filepath.Join(filepath.Dir(workflowPath), ".itervox")
	fm, _ := readQuickstartFrontMatter(workflowPath)
	ensureEnvStub(itervoxDir, fm.Tracker.Kind)
	if err := finalizeItervoxGitignore(itervoxDir); err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
	}
	return 0
}

// quickstartFrontMatter is the part of the front matter quickstart reads
// before the workflow is valid (config.Load rejects a workflow whose tracker
// token is not set yet, which is exactly the state quickstart fixes).
type quickstartFrontMatter struct {
	Version int `yaml:"itervox_schema_version"`
	Tracker struct {
		Kind string `yaml:"kind"`
	} `yaml:"tracker"`
}

func readQuickstartFrontMatter(workflowPath string) (quickstartFrontMatter, error) {
	var doc quickstartFrontMatter
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		return doc, err
	}
	front, _, ok := splitWorkflowFrontMatter(string(raw))
	if !ok {
		return doc, fmt.Errorf("%s has no YAML front matter", workflowPath)
	}
	if err := yaml.Unmarshal([]byte(front), &doc); err != nil {
		return doc, fmt.Errorf("parse %s: %w", workflowPath, err)
	}
	// #239: tracker.kind may live in a settings file, which wins. The
	// merge reads raw maps, so it works before the workflow is valid.
	if merged, _, err := config.MergedFrontMatter(workflowPath); err == nil {
		if tr, ok := merged["tracker"].(map[string]any); ok {
			if kind, ok := tr["kind"].(string); ok {
				doc.Tracker.Kind = kind
			}
		}
	}
	return doc, nil
}

// workflowSchemaVersion reads itervox_schema_version (0 when absent).
func workflowSchemaVersion(workflowPath string) (int, error) {
	doc, err := readQuickstartFrontMatter(workflowPath)
	return doc.Version, err
}

// quickstartCredential makes sure the tracker credential the workflow needs
// is set. For GitHub it offers the gh CLI's token, saved to the gitignored
// .itervox/.env after confirmation.
func quickstartCredential(workflowPath, itervoxDir string, yes bool, in *bufio.Reader, out io.Writer) int {
	envPath := filepath.Join(itervoxDir, ".env")
	doc, err := readQuickstartFrontMatter(workflowPath)
	if err != nil {
		_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
		return 1
	}
	if trackerAPIKeyResolved(workflowPath) {
		return 0
	}
	switch doc.Tracker.Kind {
	case "github":
		if isRealSecret(os.Getenv("GITHUB_TOKEN")) {
			return 0 // set, but the workflow reads another variable: doctor reports it
		}
		ctx, cancel := context.WithTimeout(context.Background(), quickstartGHTokenTimeout)
		token, err := quickstartGHToken(ctx)
		ctxErr := ctx.Err()
		cancel()
		if err != nil || !isRealSecret(token) {
			why := quickstartGHTokenFailure(err, ctxErr, quickstartGHTokenTimeout)
			fix := "Run `gh auth login`"
			if why == quickstartGHNotInstalled {
				fix = "Install gh (https://cli.github.com) and run `gh auth login`"
			}
			_, _ = fmt.Fprintf(out, "itervox quickstart: no GitHub token (%s). %s, or set GITHUB_TOKEN in %s, then re-run.\n", why, fix, envPath)
			return 1
		}
		if !confirmPrompt(in, out, yes, fmt.Sprintf("Use your gh CLI token for the tracker and save it to %s (gitignored)?", envPath)) {
			_, _ = fmt.Fprintf(out, "itervox quickstart: set GITHUB_TOKEN in %s, then re-run.\n", envPath)
			return 1
		}
		if err := setEnvFileVar(envPath, "GITHUB_TOKEN", token); err != nil {
			_, _ = fmt.Fprintf(out, "itervox quickstart: %v\n", err)
			return 1
		}
		_ = os.Setenv("GITHUB_TOKEN", token)
		_, _ = fmt.Fprintf(out, "itervox quickstart: saved GITHUB_TOKEN to %s\n", envPath)
	case "linear":
		if !isRealSecret(os.Getenv("LINEAR_API_KEY")) {
			_, _ = fmt.Fprintf(out, "itervox quickstart: set LINEAR_API_KEY in %s (create a key under Linear → Settings → API), then re-run.\n", envPath)
			return 1
		}
	}
	return 0
}

// trackerAPIKeyResolved reports whether the workflow loads with a real
// tracker.api_key (a literal or a $VAR that is set).
func trackerAPIKeyResolved(workflowPath string) bool {
	cfg, err := config.Load(workflowPath)
	return err == nil && isRealSecret(cfg.Tracker.APIKey)
}

// isRealSecret rejects empty values and the ensureEnvStub placeholders.
func isRealSecret(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !strings.Contains(v, "xxxxxxxx")
}

// setEnvFileVar sets key=value in a dotenv file: it replaces an existing
// placeholder or empty line for key, appends otherwise, and refuses to
// replace a real value. The file is written 0600.
func setEnvFileVar(path, key, value string) error {
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(raw) == 0 {
		lines = nil
	}
	replaced := false
	for i, line := range lines {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(strings.TrimPrefix(k, "export ")) != key {
			continue
		}
		if isRealSecret(strings.Trim(v, `"' `)) {
			return fmt.Errorf("%s already sets %s; not overwriting it", path, key)
		}
		lines[i] = key + "=" + value
		replaced = true
	}
	if !replaced {
		lines = append(lines, key+"="+value)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// WriteFile's mode applies only to a new file: make an existing one
	// private before the secret goes into it.
	if err := os.Chmod(path, 0o600); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// confirmPrompt asks a [y/N] question; anything but y/yes (including
// EOF) is no. yes answers it without reading.
func confirmPrompt(in *bufio.Reader, out io.Writer, yes bool, question string) bool {
	if yes {
		_, _ = fmt.Fprintf(out, "%s [y/N] y (preset)\n", question)
		return true
	}
	_, _ = fmt.Fprintf(out, "%s [y/N] ", question)
	line, _ := in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	_, _ = fmt.Fprintln(out)
	return false
}

// quickstartRunningDaemon reports whether a live daemon owns this workflow,
// with the dashboard URL it published.
func quickstartRunningDaemon(workflowPath string) (string, bool) {
	if !daemonOwnsWorkflow(workflowPath) {
		return "", false
	}
	raw, _ := os.ReadFile(dashboardURLFilePath(workflowPath))
	return strings.TrimSpace(string(raw)), true
}

// daemonOwnsWorkflow reports whether a live daemon owns workflowPath's PID
// record, by the rule `itervox stop` uses: a record written with the lock
// counts only while a process holds the lock (its PID may belong to an
// unrelated process after a crash); a legacy record, or one on a platform
// without the lock, by its PID alone.
func daemonOwnsWorkflow(workflowPath string) bool {
	pidPath, err := pidFilePath(workflowPath)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return false
	}
	rec, err := parsePIDRecord(data)
	if err != nil || rec.pid <= 0 {
		return false
	}
	if rec.locked {
		state, release, _ := probePIDLock(pidPath)
		release()
		switch state {
		case lockHeldByOther:
			return true
		case lockFree:
			return false
		}
	}
	return processAlive(rec.pid)
}

// quickstartClearStaleRuntimeFiles removes HEARTBEAT.md and dashboard_url
// when no live daemon owns this workflow. Both are runtime state the daemon
// writes on every start (gitignored, never edited by hand), so removing a
// dead daemon's copies loses nothing.
func quickstartClearStaleRuntimeFiles(workflowPath string, out io.Writer) {
	if daemonOwnsWorkflow(workflowPath) {
		return
	}
	for _, p := range []string{heartbeatPath(workflowPath), dashboardURLFilePath(workflowPath)} {
		if err := os.Remove(p); err == nil {
			_, _ = fmt.Fprintf(out, "itervox quickstart: removed %s left by a daemon that is no longer running\n", p)
		}
	}
}

// quickstartStartDaemon starts the daemon in its own session with output in
// .itervox/logs/quickstart-daemon.log, then waits until it has published its
// dashboard URL and GET /api/v1/ready returns 200.
func quickstartStartDaemon(workflowPath, itervoxDir string, timeout time.Duration, out io.Writer) (string, error) {
	logPath := filepath.Join(itervoxDir, "logs", "quickstart-daemon.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return "", err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { _ = logFile.Close() }()

	cmd, err := quickstartDaemonCommand(workflowPath)
	if err != nil {
		return "", err
	}
	cmd.Dir = filepath.Dir(workflowPath)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Its own session: the daemon outlives this command and the terminal.
	detachDaemon(cmd)
	// A stale URL file from an earlier daemon must not be mistaken for this one.
	_ = os.Remove(dashboardURLFilePath(workflowPath))
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start daemon: %w", err)
	}
	_, _ = fmt.Fprintf(out, "itervox quickstart: started the daemon (pid %d, log %s); waiting for it to be ready...\n", cmd.Process.Pid, logPath)
	exited := make(chan error, 1)
	go func() {
		defer orchestrator.RecoverGoroutine("quickstart-daemon-wait", "", func() {
			exited <- errors.New("waiting for the daemon panicked")
		})
		exited <- cmd.Wait()
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			return "", fmt.Errorf("the daemon exited before it was ready (%v); see %s", err, logPath)
		default:
		}
		if raw, err := os.ReadFile(dashboardURLFilePath(workflowPath)); err == nil {
			url := strings.TrimSpace(string(raw))
			if url != "" && quickstartReady(client, url) {
				return url, nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "", fmt.Errorf("the daemon did not report ready within %s; it is still running (pid %d), see %s", timeout, cmd.Process.Pid, logPath)
}

func quickstartReady(client *http.Client, dashboardURL string) bool {
	resp, err := client.Get(strings.TrimRight(dashboardURL, "/") + "/api/v1/ready")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// quickstartPrintAccess prints the dashboard URL and where its token is.
func quickstartPrintAccess(out io.Writer, workflowPath, url string) {
	if url == "" {
		url = "(not published yet — see " + dashboardURLFilePath(workflowPath) + ")"
	}
	_, _ = fmt.Fprintf(out, "\nDashboard: %s\n", url)
	cfg, err := config.Load(workflowPath)
	switch {
	case err == nil && cfg.Server.AllowUnauthenticatedLAN:
		_, _ = fmt.Fprintf(out, "API token: none (server.allow_unauthenticated is true)\n")
	case os.Getenv("ITERVOX_API_TOKEN") != "":
		_, _ = fmt.Fprintf(out, "API token: the ITERVOX_API_TOKEN you set (environment or .itervox/.env)\n")
	default:
		_, _ = fmt.Fprintf(out, "API token: %s (a new one is generated on every daemon start)\n",
			filepath.Join(defaultLogsDir(workflowPath), "api-token"))
	}
}
