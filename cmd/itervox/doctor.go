package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/packs"
	"github.com/vnovick/itervox/internal/profiles"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/skills"
	"github.com/vnovick/itervox/internal/tracker/local"
)

// runDoctor is the entrypoint for `itervox doctor`. It runs a fast preflight
// against WORKFLOW.md (yaml parse + schema-2 validation + dispatch checks)
// AND reports binary-resolution drift between the running daemon's binary
// and whatever `which itervox` would find on the user's PATH. Exits 0 on
// clean, 1 on any check failing or warning, 2 on a hard error during
// preflight itself. P0-D + P0-G.
func runDoctor(args []string) {
	workflowPath := "WORKFLOW.md"
	clearStartupError := false
	deploy := false
	fix := false
	assumeYes := false
	upgrade := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--workflow" && i+1 < len(args):
			workflowPath = args[i+1]
			i++
		case strings.HasPrefix(a, "--workflow="):
			workflowPath = strings.TrimPrefix(a, "--workflow=")
		case a == "--clear-startup-error":
			clearStartupError = true
		case a == "--deploy":
			deploy = true
		case a == "--fix":
			fix = true
		case a == "--yes" || a == "-y":
			assumeYes = true
		case a == "--upgrade":
			upgrade = true
		case a == "-h" || a == "--help":
			printDoctorUsage(os.Stdout)
			return
		default:
			// CORE-063: an unknown flag used to be ignored silently, so a
			// typo (or `--deploy` on an older binary) looked like a pass.
			fmt.Fprintf(os.Stderr, "doctor: unknown flag %q\n", a)
			printDoctorUsage(os.Stderr)
			fatalExit(2)
		}
	}
	if clearStartupError {
		clearStartupErrorMarker(workflowPath)
	}
	// #119: check agent CLIs against the PATH the daemon would resolve
	// (login shell when not started from one); the report names the source.
	applyLoginShellPATH(workflowPath)
	if upgrade {
		// #82: only the v0.2.1 upgrade notes that apply, judged against the
		// environment the daemon would have (.itervox/.env loaded, never
		// overriding variables already set).
		if deploy || fix {
			fmt.Fprintln(os.Stderr, "doctor: --upgrade runs on its own; run --deploy or --fix separately")
			fatalExit(2)
		}
		loadDotEnvFrom(filepath.Dir(workflowPath))
		report, code := runUpgradeDoctor(workflowPath)
		dst := os.Stdout
		if code == 2 {
			dst = os.Stderr // the check could not run
		}
		if _, err := io.WriteString(dst, report); err != nil {
			fmt.Fprintf(os.Stderr, "doctor: write report: %v\n", err)
		}
		if code != 0 {
			fatalExit(code)
		}
		return
	}
	if deploy {
		// Probe with the credentials the daemon would have: it loads
		// .itervox/.env next to WORKFLOW.md at startup (never overriding
		// variables already set).
		loadDotEnvFrom(filepath.Dir(workflowPath))
	}
	var report string
	var exitCode int
	if fix {
		report, exitCode = runDoctorFix(workflowPath, assumeYes, os.Stdin, os.Stdout)
	} else {
		report, exitCode = runDoctorChecks(workflowPath, os.Stdout)
	}
	if deploy {
		deployReport, deployCode := runDeployDoctor(workflowPath, defaultDeployProbeEnv())
		report += deployReport
		exitCode = max(exitCode, deployCode)
	}
	if _, err := io.WriteString(os.Stdout, report); err != nil {
		fmt.Fprintf(os.Stderr, "doctor: write report: %v\n", err)
	}
	if exitCode != 0 {
		fatalExit(exitCode)
	}
}

func printDoctorUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: itervox doctor [--workflow PATH] [--clear-startup-error] [--deploy] [--fix [--yes]] [--upgrade]")
	_, _ = fmt.Fprintln(w, "  --clear-startup-error  remove .itervox/STARTUP_ERROR.md if present (use after fixing the root cause)")
	_, _ = fmt.Fprintln(w, "  --fix                  create missing GitHub state labels (asks first; --yes / -y skips the prompt for CI)")
	_, _ = fmt.Fprintln(w, "  --upgrade              print only the v0.2.1 upgrade notes that apply to this workflow and environment, each with its fix; exits 1 when any applies")
	_, _ = fmt.Fprintln(w, "  --deploy               also probe agent credentials, gh auth, git push auth (dry-run), the tracker API and the daemon's /api/v1/ready; exits 1 on any [fail]")
}

// DoctorReport is the structured outcome of `itervox doctor`. Exposed for
// tests that want to assert specific check outcomes without parsing stdout.
type DoctorReport struct {
	Workflow      string
	SchemaPassed  bool
	WorkflowError string
	RunningBinary string
	PathBinary    string
	DriftWarning  string
	DriftIsError  bool
	// HookPathWarnings: an installed Claude Code / Codex PreToolUse hook
	// runs the bare `itervox`, and the itervox on PATH is missing or is not
	// this binary (an older one makes the hook fail, which those agents
	// treat as non-blocking).
	HookPathWarnings []string
	// ItervoxBinEnv is the operator's $ITERVOX_BIN value at the time doctor
	// ran. Doctor consults it before flagging hook-PATH drift: when the
	// operator has pinned ITERVOX_BIN to the running binary, hooks (which
	// inherit the env via the workspace allowlist) ignore PATH entirely, so
	// drift is informational, not actionable.
	ItervoxBinEnv    string
	StartupErrorPath string
	// FrontMatter is what WORKFLOW.md's front matter still sets of the
	// layered sections (#239): each key deprecated there, naming where it
	// moves, and each key a settings file also sets (the file wins).
	// Notices only: they never fail doctor.
	FrontMatter config.FrontMatterReport
	// WatchedFiles are the files a running daemon watches for its config
	// (#245): WORKFLOW.md and the settings files that are not off, present
	// or not (creating one is picked up).
	WatchedFiles []watchedConfigFile
	// PortInUseWarning is the operator-facing diagnostic when WORKFLOW.md's
	// configured server.port is currently held by another process. Empty when
	// the port is free OR when no `lsof`-style probe could be performed.
	PortInUseWarning string
	// HeartbeatStaleWarning fires when .itervox/HEARTBEAT.md exists but the
	// daemon PID recorded in .itervox/daemon.pid is no longer alive — the
	// most common "I thought the daemon was running" failure mode.
	HeartbeatStaleWarning string
	// DashboardURLReachable reports whether the URL listed in
	// .itervox/dashboard_url responds to /api/v1/health. False with a
	// non-empty URL means the daemon died after writing the file.
	DashboardURL          string
	DashboardURLReachable bool
	// APIToken says where the dashboard's API token comes from — the file
	// an auto-generated token is written to, ITERVOX_API_TOKEN, or none —
	// so an operator on the login screen knows what to paste. Never the
	// token itself.
	APIToken string
	// GitignoreMissingLines reports missing required lines in .itervox/.gitignore,
	// if the file exists but is incomplete.
	GitignoreMissingLines []string
	// StaleKnowledgeBriefs are the projects whose approved brief the last
	// refresh found stale (the project brief), each with what changed.
	StaleKnowledgeBriefs []string
	// UnresolvableProfileCommands lists "profile: command" pairs whose agent
	// binary is not on PATH. Without this, a mis-resolved command surfaced
	// only at dispatch time as a runtime failure buried in the daemon log —
	// typically for a tool installed under a version manager (nvm, asdf,
	// rbenv), whose bin directory is on PATH in an interactive shell but not
	// in the environment the daemon was started from, and whose path changes
	// on every version switch.
	UnresolvableProfileCommands []string
	// Labels is the GitHub state-label check (#75). Zero value when the
	// tracker is not GitHub.
	Labels LabelCheck
	// GitHubProject is the tracker.github_project board check: zero value
	// in label mode.
	GitHubProject GitHubProjectCheck
	// LabelTransitions is the tracker.label_transitions check (#368): the
	// transitions and the labels they name that the tracker lacks. A
	// warning only.
	LabelTransitions LabelTransitionCheck
	// Assignee is the Linear assignee-scope check (#182). Zero value when
	// the tracker has no assignee scope.
	Assignee AssigneeCheck
	// Filter is the tracker.filter check (#198): validated with the
	// workflow, then its match count. Zero value without tracker.filter.
	Filter FilterCheck
	// PlanSplitGaps (#388) are the parts of the dispatch filter ("labels",
	// "assignee") that agent.plan_split would not copy to a split's
	// sub-issues, so they would never be dispatched. A warning only.
	PlanSplitGaps []string
	// MergePRUnbounded (#398) are the profiles that may call merge_pr
	// while dependencies.stacked_prs is on and agent.merge_pr.allowed_bases
	// is empty. A warning only.
	MergePRUnbounded []string
	// LabelFixError is why `doctor --fix` did not finish repairing the
	// labels (a failed create or re-check). Non-empty means exit 1.
	LabelFixError string
	// ProfileRefIssues are skill / subagent references in profile prompts
	// that do not resolve (#86). Warnings only: they never fail doctor.
	ProfileRefIssues []skills.InventoryIssue
	// LocalIssueProblems are local tracker issue files that do not parse
	// (#85). Warnings only: the daemon serves their last good version.
	LocalIssueProblems []string
	// Sync is the running daemon's tracker sync status (#117), read from a
	// live HEARTBEAT.md; nil when no live daemon wrote one. SyncLagWarning
	// is set when the lag is past the daemon's threshold. A warning only:
	// a lagging sync is an outage to look at, not a broken configuration.
	Sync           *doctorSync
	SyncLagWarning string
	// PATHSource is where PATH came from (#119): "inherited — <why>" or
	// "login shell (<shell>, <elapsed>, +N dirs) — <why>". Empty when no
	// resolution ran in this process.
	PATHSource string
	// AgentCLIs are the workflow's agent CLIs found on that PATH, as
	// "name: /abs/path"; MissingAgentCLIs those that were not. Informational:
	// the daemon's own startup validation decides whether a missing default
	// CLI is fatal.
	AgentCLIs        []string
	MissingAgentCLIs []string
	// BareFetch is the shared bare clone's fetch check (#195): a failing
	// fetch fails doctor; a stale one or the pre-#195 refspec warns.
	BareFetch BareFetchCheck
	// Readiness is the repo readiness summary (#200), the same rows as
	// GET /api/v1/repo/readiness. Its failures repeat checks above; it does
	// not change the exit code on its own.
	Readiness []server.RepoReadinessCheck
	// Isolation is the process-isolation section (#258): a profile asking
	// for a sandbox on a machine with none fails doctor.
	Isolation IsolationCheck
	// Permissions lists how each profile's agent runs and warns about the
	// ones nothing confines (see guides/safety). Never changes the exit code.
	Permissions PermissionsCheck
	// ModelServers are the model servers profile commands point their
	// agent at (ANTHROPIC_BASE_URL=… claude): one that does not answer
	// warns. Never changes the exit code.
	ModelServers ModelServerCheck
	// EmbeddingsWarning is set when the features that use hybrid search's
	// embeddings will likely fall back to words alone
	// (config.Config.EmbeddingsWarning): memory.embeddings.api_key names an
	// unset environment variable (memory search or related work), or
	// related work is on with no memory.embeddings.endpoint. One line for
	// both features. Never changes the exit code.
	EmbeddingsWarning string
	// Lanes shows the guardrails.lanes globs in effect and warns where a
	// verify check is defined by a file outside the human lane. Never
	// changes the exit code.
	Lanes LanesCheck
	// Packs are the findings about the enabled packs (docs/design/packs.md
	// §11); an error-level finding (lock mismatch, incompatible daemon
	// version, no installed version) fails doctor.
	Packs []packs.Finding
	// packsCfg is the loaded config the packs section names enabled packs
	// from; nil when the workflow did not load.
	packsCfg *config.Config
	// TerminalWriteWarning: sessions.terminal_write is set on Windows,
	// which has no live terminal, so the setting does nothing. Never
	// changes the exit code.
	TerminalWriteWarning string
	// PromptFileWarning: agent.prompt_file and WORKFLOW.md's body are both
	// set, so the body is unused. Never changes the exit code.
	PromptFileWarning string
}

// doctorGOOS is the platform doctor reports for; a variable so tests can
// pretend to be Windows.
var doctorGOOS = runtime.GOOS

func runDoctorChecks(workflowPath string, _ io.Writer) (string, int) {
	report, _ := collectDoctorReport(workflowPath)
	return renderDoctorReport(report), doctorExitCode(report)
}

// runDoctorFix runs the checks, offers to create missing GitHub state labels,
// and re-checks the labels so the printed report and exit code reflect what
// is on the repository afterwards. A repair that failed, or whose re-check
// failed, keeps the exit code non-zero and the labels still known missing.
func runDoctorFix(workflowPath string, assumeYes bool, in io.Reader, out io.Writer) (string, int) {
	report := doctorFixReport(workflowPath, assumeYes, in, out)
	return renderDoctorReport(report), doctorExitCode(report)
}

// doctorFixReport is runDoctorFix's report, before rendering: quickstart
// reads it to print only the failures (quickstart_doctor.go).
func doctorFixReport(workflowPath string, assumeYes bool, in io.Reader, out io.Writer) DoctorReport {
	report, cfg := collectDoctorReport(workflowPath)
	if len(report.Labels.Missing) > 0 {
		created, err := fixMissingLabels(cfg, report.Labels, assumeYes, in, out)
		if err != nil {
			_, _ = fmt.Fprintf(out, "ERROR: %v\n", err)
			report.LabelFixError = err.Error()
		}
		if len(created) > 0 {
			// Its own deadline: the answer to the prompt may have taken
			// any time.
			ctx, cancel := context.WithTimeout(context.Background(), labelCheckTimeout)
			recheck := checkGitHubLabels(ctx, cfg)
			cancel()
			if recheck.Ran {
				report.Labels = recheck
			} else {
				report.Labels.Missing = withoutLabels(report.Labels.Missing, created)
				report.LabelFixError = strings.TrimPrefix(strings.Join([]string{report.LabelFixError,
					"could not re-check the labels after creating some: " + cmp.Or(recheck.APIError, recheck.SkipReason)}, "; "), "; ")
			}
		}
	}
	return report
}

// doctorPortHolder names the process listening on a port and its pid ("", 0
// when the port is free or lsof is missing): the port-collision check's
// probe. Tests replace it (TestMain), so no test depends on whether this
// machine's port 8090 is held by a running itervox daemon or hub.
var doctorPortHolder = describePortHolderWithPID

// doctorAPITokenSource describes where the dashboard's API token is, the way
// the daemon picks it (ensureAPIToken): ITERVOX_API_TOKEN when set (the
// environment, or .itervox/.env, which main loads first), none with
// server.allow_unauthenticated, else the auto-generated token's file — the
// project daemon's registry token_file, or <default logs dir>/api-token.
func doctorAPITokenSource(workflowPath string, cfg *config.Config) string {
	if os.Getenv("ITERVOX_API_TOKEN") != "" {
		return "ITERVOX_API_TOKEN (set in the environment or .itervox/.env)"
	}
	if cfg != nil && cfg.Server.AllowUnauthenticatedLAN {
		return "none (server.allow_unauthenticated: true — the dashboard needs no token)"
	}
	path := ""
	if dir, err := daemonRegistryDir(); err == nil {
		projectDir, _ := resolveProjectDir(workflowPath)
		for _, rec := range readDaemonRegistry(dir) {
			if rec.TokenFile != "" && pathEquals(rec.ProjectDir, projectDir) {
				path = rec.TokenFile
				break
			}
		}
	}
	if path == "" {
		path = filepath.Join(defaultLogsDir(workflowPath), apiTokenFileName)
	}
	if _, err := os.Stat(path); err != nil {
		return "auto-generated when the daemon starts, written to " + path + " (mode 0600; not there yet)"
	}
	return "auto-generated, in " + path + " (mode 0600)"
}

// collectDoctorReport runs every check and returns the report with the
// loaded config (nil when the workflow did not load).
func collectDoctorReport(workflowPath string) (DoctorReport, *config.Config) {
	report := DoctorReport{Workflow: workflowPath, WatchedFiles: configWatchFiles(workflowPath)}

	cfg, err := config.Load(workflowPath)
	loadErr := err
	if err == nil {
		report.FrontMatter = cfg.FrontMatter
		err = config.ValidateDispatch(cfg)
	}
	report.SchemaPassed = err == nil
	if err != nil {
		report.WorkflowError = err.Error()
	}

	if r := currentPATHResolution(); r != nil {
		report.PATHSource = r.String()
	}
	report.AgentCLIs, report.MissingAgentCLIs = agentCLIReport(cfg)

	report.RunningBinary, _ = os.Executable()
	report.PathBinary = whichItervox()
	report.ItervoxBinEnv = os.Getenv("ITERVOX_BIN")
	switch {
	case report.RunningBinary == "" || report.PathBinary == "" || report.RunningBinary == report.PathBinary:
		// no drift to report
	case report.ItervoxBinEnv != "" && report.ItervoxBinEnv == report.RunningBinary:
		// Operator pinned ITERVOX_BIN to the running binary. Hooks
		// (via hookEnv allowlist, P0-F) will use it explicitly — the
		// PATH binary is irrelevant to runtime behaviour. Surface the
		// configuration but downgrade severity to info.
		report.DriftWarning = fmt.Sprintf(
			"two itervox binaries on this machine — ITERVOX_BIN=%s is pinned so hooks use it (PATH itervox at %s is shadowed).",
			report.ItervoxBinEnv, report.PathBinary,
		)
	default:
		report.DriftWarning = fmt.Sprintf(
			"hooks and debug-shells will invoke %s, but `itervox doctor` ran from %s. Set ITERVOX_BIN=%s or reorder PATH if hooks need the running binary.",
			report.PathBinary, report.RunningBinary, report.RunningBinary,
		)
		// Version drift is ERROR only in the "dev vs stable" case where the
		// version strings differ AND one binary is on a release tag while
		// the other is `dev`. Two stable binaries with different SHAs is
		// just "two installs" — annoying but not actionable. Doctor should
		// avoid crying wolf.
		report.DriftIsError = doctorBinaryVersionDriftIsSerious(report.RunningBinary, report.PathBinary)
	}
	if w := hookPathWarning(); w != "" {
		for _, f := range installedBareHookFiles(filepath.Dir(workflowPath)) {
			report.HookPathWarnings = append(report.HookPathWarnings, fmt.Sprintf("the itervox PreToolUse hook in %s: %s", f, w))
		}
	}

	if dir := filepath.Dir(workflowPath); dir != "" {
		path := filepath.Join(dir, ".itervox", "STARTUP_ERROR.md")
		if _, statErr := os.Stat(path); statErr == nil {
			report.StartupErrorPath = path
		}
	}

	// Port-collision check: when WORKFLOW.md names a port AND that port is
	// held by a process that is NOT this WORKFLOW.md's recorded daemon, the
	// operator either left a stray daemon running or has the Vite proxy /
	// `localhost:<port>` open against the wrong process.
	//
	// The holder PID is compared against this WORKFLOW.md's recorded daemon,
	// because the `cfg.Server.Port != nil` guard no longer means "the
	// operator named a port": server.port now defaults to 8090, so config
	// load ALWAYS populates it. Without the PID check every healthy daemon
	// reported its own listening socket as a collision — a warning plus
	// exit 1 from `itervox doctor` on a perfectly good setup.
	if cfg != nil && cfg.Server.Port != nil {
		port := *cfg.Server.Port
		holder, holderPID := doctorPortHolder(port)
		ownPID, _, _, pidErr := readPIDFile(workflowPath)
		selfHeld := pidErr == nil && holderPID != 0 && holderPID == ownPID
		if holder != "" && !selfHeld {
			report.PortInUseWarning = fmt.Sprintf(
				"port %d in use%s — if this is not your expected itervox daemon, the dashboard URL will reach the wrong process",
				port, holder)
		}
	}

	// Agent command resolution: every configured profile's binary must be
	// findable, or that profile fails at dispatch time with nothing but a
	// shell "command not found" in the log.
	if cfg != nil {
		report.UnresolvableProfileCommands = unresolvableProfileCommands(cfg)
	}

	// Stale HEARTBEAT.md detection: file exists, but the recorded daemon PID
	// is gone. This is the canonical "I thought it was running" trap.
	if dir := filepath.Dir(workflowPath); dir != "" {
		hbPath := filepath.Join(dir, ".itervox", "HEARTBEAT.md")
		if _, hbErr := os.Stat(hbPath); hbErr == nil {
			pid, _, _, pidErr := readPIDFile(workflowPath)
			if pidErr != nil || !processAlive(pid) {
				report.HeartbeatStaleWarning = fmt.Sprintf(
					"%s exists but no live daemon owns it (pid in daemon.pid = %d, alive = %v) — delete the stale file or `itervox` to start fresh",
					hbPath, pid, pidErr == nil && processAlive(pid))
			} else {
				report.Sync, report.SyncLagWarning = collectDoctorSync(hbPath, time.Now())
			}
		}
	}

	// Dashboard URL reachability: when `.itervox/dashboard_url` is present,
	// hit /api/v1/health and report whether the URL actually serves.
	if dir := filepath.Dir(workflowPath); dir != "" {
		urlPath := filepath.Join(dir, ".itervox", "dashboard_url")
		if data, urlErr := os.ReadFile(urlPath); urlErr == nil {
			report.DashboardURL = strings.TrimSpace(string(data))
			report.DashboardURLReachable = probeDashboardHealth(report.DashboardURL)
		}
	}
	report.APIToken = doctorAPITokenSource(workflowPath, cfg)
	report.StaleKnowledgeBriefs = staleKnowledgeBriefs(workflowPath) // the project brief: files only

	// Gitignore completeness check: verify that .itervox/.gitignore contains
	// all required lines. If the file exists but is incomplete (e.g., after a
	// binary upgrade), warn the operator.
	requiredGitignoreLines := []string{".env", "HEARTBEAT.md", "daemon.pid", "dashboard_url", "STARTUP_ERROR.md", "logs/", "runtime/", "/*.json", "bin/", "*.db"}
	if dir := filepath.Dir(workflowPath); dir != "" {
		gitignorePath := filepath.Join(dir, ".itervox", ".gitignore")
		if data, gitErr := os.ReadFile(gitignorePath); gitErr == nil {
			content := string(data)
			for _, line := range requiredGitignoreLines {
				if !strings.Contains(content, line) {
					report.GitignoreMissingLines = append(report.GitignoreMissingLines, line)
				}
			}
		}
	}

	// Skill and subagent references in profile prompts.
	if cfg != nil {
		report.ProfileRefIssues = checkProfileRefs(cfg, workflowPath)
	}

	// Local tracker issue files that do not parse (#85).
	if cfg != nil && cfg.Tracker.Kind == "local" {
		for _, p := range local.New(local.Config{Dir: config.LocalIssuesDir(cfg)}).Problems() {
			report.LocalIssueProblems = append(report.LocalIssueProblems, p.Path+": "+p.Err)
		}
	}

	// GitHub state labels: one read through the tracker client. An API
	// failure is reported but never fails doctor.
	if cfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), labelCheckTimeout)
		report.Labels = checkGitHubLabels(ctx, cfg)
		report.GitHubProject = checkGitHubProject(ctx, cfg)
		cancel()
	}

	// tracker.label_transitions (#368): one label listing. A missing label
	// is a warning; an API failure is reported, never fatal.
	if cfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), labelTransitionCheckTimeout)
		report.LabelTransitions = checkLabelTransitions(ctx, cfg)
		cancel()
	}

	// Shared bare clone fetch (#195): local git only, no network.
	if cfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		report.BareFetch = checkBareFetch(ctx, cfg, time.Now())
		cancel()
	}

	// Linear assignee scope (#182): the user resolves, and its issues are
	// readable. An unresolvable user or unknown team fails doctor.
	if cfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), assigneeCheckTimeout)
		report.Assignee = checkLinearAssignee(ctx, cfg)
		cancel()
	}

	// tracker.filter (#198): its assignees resolve, and how many issues it
	// matches. An unresolvable assignee fails doctor.
	if cfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), filterCheckTimeout)
		report.Filter = checkTrackerFilter(ctx, cfg, report.SchemaPassed)
		cancel()
		report.PlanSplitGaps = splitFilterGaps(cfg.Tracker.EffectiveFilter(), cfg.Agent.PlanSplit)
		report.MergePRUnbounded = mergePRUnboundedProfiles(cfg)
	}

	// Process isolation (#258): local probes only.
	report.Isolation = checkIsolation(cfg)
	report.Permissions = checkPermissions(cfg)
	report.ModelServers = checkModelServers(cfg)
	if cfg != nil {
		report.EmbeddingsWarning = cfg.EmbeddingsWarning()
	}
	report.Lanes = checkLanes(cfg)
	report.Packs, report.packsCfg = checkPacks(workflowPath, cfg), cfg
	if cfg != nil {
		report.TerminalWriteWarning = config.TerminalWriteIgnored(cfg.Sessions, doctorGOOS)
		report.PromptFileWarning = config.PromptFileShadowsBodyMessage(cfg)
	}

	// Repo readiness (#200): the rows GET /api/v1/repo/readiness serves,
	// built from the checks above.
	report.Readiness = buildRepoReadiness(context.Background(), workflowPath, repoReadinessInputs{
		cfg: cfg, loadErr: loadErr, bareFetch: report.BareFetch, refIssues: report.ProfileRefIssues,
	}, doctorReadinessEnv())

	return report, cfg
}

// doctorExitCode maps a report to doctor's exit code: 1 when any check found
// a broken configuration, 0 otherwise.
func doctorExitCode(report DoctorReport) int {
	exitCode := 0
	switch {
	case !report.SchemaPassed:
		exitCode = 1
	case report.DriftIsError:
		// Only the dev-vs-stable drift case is severe enough to exit non-
		// zero. Plain "two installs with different SHAs" is reported as
		// info and does not change the exit code.
		exitCode = 1
	case report.StartupErrorPath != "":
		exitCode = 1
	case len(report.UnresolvableProfileCommands) > 0:
		// A profile that cannot start is a broken configuration, not a note:
		// the daemon runs and silently fails every dispatch to that profile.
		exitCode = 1
	case report.PortInUseWarning != "":
		exitCode = 1
	case report.HeartbeatStaleWarning != "":
		exitCode = 1
	case report.DashboardURL != "" && !report.DashboardURLReachable:
		exitCode = 1
	case len(report.Labels.Missing) > 0:
		// A missing state label means issues in that state are never
		// dispatched or moved, with no error anywhere else.
		exitCode = 1
	case len(report.GitHubProject.Check.Missing) > 0:
		// The same for a state the project board has no option for.
		exitCode = 1
	case report.LabelFixError != "":
		exitCode = 1
	case report.BareFetch.Failing:
		// #195: every new worktree starts from a base that no longer moves.
		exitCode = 1
	case assigneeCheckFailed(report.Assignee):
		// #182: the daemon's polls fail until the assignee resolves.
		exitCode = 1
	case filterCheckFailed(report.Filter):
		// #198: likewise for a tracker.filter assignee.
		exitCode = 1
	case report.Isolation.Failing():
		// #258: every run of those profiles is refused.
		exitCode = 1
	case packs.HasErrors(report.Packs):
		// A pack the daemon refuses (lock mismatch, incompatible version).
		exitCode = 1
	}
	return exitCode
}

// probeDashboardHealth GETs `<url>api/v1/health` with a short timeout.
// Returns true only on a 2xx response. Used by doctor to confirm the URL
// written to `.itervox/dashboard_url` reaches a live daemon.
func probeDashboardHealth(url string) bool {
	if url == "" {
		return false
	}
	if !strings.HasSuffix(url, "/") {
		url += "/"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "curl", "-fsS", "-o", "/dev/null",
		"-w", "%{http_code}", url+"api/v1/health")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	code := strings.TrimSpace(string(out))
	return strings.HasPrefix(code, "2")
}

func renderDoctorReport(r DoctorReport) string {
	var b strings.Builder
	b.WriteString("itervox doctor\n")
	b.WriteString("==============\n\n")
	fmt.Fprintf(&b, "workflow: %s\n", r.Workflow)
	if r.SchemaPassed {
		b.WriteString("schema: OK\n")
	} else {
		fmt.Fprintf(&b, "schema: FAILED — %s\n", r.WorkflowError)
	}
	fmt.Fprintf(&b, "running binary: %s\n", r.RunningBinary)
	fmt.Fprintf(&b, "PATH itervox:   %s\n", or(r.PathBinary, "(none on system PATH)"))
	if r.PATHSource != "" {
		fmt.Fprintf(&b, "PATH source: %s\n", r.PATHSource)
	}
	for _, cli := range r.AgentCLIs {
		fmt.Fprintf(&b, "agent CLI %s\n", cli)
	}
	for _, name := range r.MissingAgentCLIs {
		fmt.Fprintf(&b, "WARNING: agent CLI %s not found on PATH — install it, set the command to an absolute path, or check %s\n", name, loginShellPATHEnv)
	}
	// P0-A — surface the built-in profiles so operators know what `profile:
	// merge-bot {}` expands to.
	if names := profiles.Names(); len(names) > 0 {
		fmt.Fprintf(&b, "built-in profiles: %s\n", strings.Join(names, ", "))
	}
	if r.DriftWarning != "" {
		if r.DriftIsError {
			fmt.Fprintf(&b, "ERROR: %s (running and PATH versions differ — dev vs stable)\n", r.DriftWarning)
		} else {
			fmt.Fprintf(&b, "info: %s\n", r.DriftWarning)
		}
	}
	for _, w := range r.HookPathWarnings {
		fmt.Fprintf(&b, "WARNING: %s\n", w)
	}
	renderFrontMatterReport(&b, r.FrontMatter)
	renderWatchedFiles(&b, r.WatchedFiles)
	if r.StartupErrorPath != "" {
		fmt.Fprintf(&b, "last startup error: %s — investigate the file, then `itervox doctor --clear-startup-error` once resolved\n", r.StartupErrorPath)
	}
	for _, pair := range r.UnresolvableProfileCommands {
		fmt.Fprintf(&b, "ERROR: agent command not found on PATH: %s — set the profile's `command` to an absolute path, or start the daemon from a shell where it resolves\n", pair)
	}
	if r.PortInUseWarning != "" {
		fmt.Fprintf(&b, "WARNING: %s\n", r.PortInUseWarning)
	}
	if r.HeartbeatStaleWarning != "" {
		fmt.Fprintf(&b, "WARNING: %s\n", r.HeartbeatStaleWarning)
	}
	if r.DashboardURL != "" {
		if r.DashboardURLReachable {
			fmt.Fprintf(&b, "dashboard URL: %s (reachable)\n", r.DashboardURL)
		} else {
			fmt.Fprintf(&b, "dashboard URL: %s (NOT reachable — daemon may have died after writing this file)\n", r.DashboardURL)
		}
	}
	if r.APIToken != "" {
		fmt.Fprintf(&b, "API token: %s — `itervox open` opens the dashboard logged in\n", r.APIToken)
	}
	renderDoctorSync(&b, r.Sync, r.SyncLagWarning)
	renderBareFetchCheck(&b, r.BareFetch)
	renderLabelCheck(&b, r.Labels)
	renderGitHubProjectCheck(&b, r.GitHubProject)
	renderLabelTransitionCheck(&b, r.LabelTransitions)
	renderAssigneeCheck(&b, r.Assignee)
	renderFilterCheck(&b, r.Filter)
	renderPlanSplitGaps(&b, r.PlanSplitGaps)
	renderMergePRUnboundedProfiles(&b, r.MergePRUnbounded)
	if r.LabelFixError != "" {
		fmt.Fprintf(&b, "ERROR: label repair incomplete — %s\n", r.LabelFixError)
	}
	renderProfileRefIssues(&b, r.ProfileRefIssues)
	for _, p := range r.LocalIssueProblems {
		fmt.Fprintf(&b, "WARNING: issue file does not parse (Itervox keeps using its last good version and will not write to it until it is fixed): %s\n", p)
	}
	renderRepoReadiness(&b, r.Readiness)
	renderIsolationCheck(&b, r.Isolation)
	renderPermissionsCheck(&b, r.Permissions)
	renderModelServerCheck(&b, r.ModelServers)
	if r.EmbeddingsWarning != "" {
		fmt.Fprintf(&b, "WARNING: %s\n", r.EmbeddingsWarning)
	}
	renderLanesCheck(&b, r.Lanes)
	renderPacksCheck(&b, r.Packs, r.packsCfg)
	if r.TerminalWriteWarning != "" {
		fmt.Fprintf(&b, "WARNING: %s\n", r.TerminalWriteWarning)
	}
	if r.PromptFileWarning != "" {
		fmt.Fprintf(&b, "WARNING: %s\n", r.PromptFileWarning)
	}
	for _, s := range r.StaleKnowledgeBriefs {
		fmt.Fprintf(&b, "WARNING: project brief is stale: %s — review the proposal with `itervox knowledge status`\n", s)
	}
	if len(r.GitignoreMissingLines) > 0 {
		fmt.Fprintf(&b, "WARNING: .itervox/.gitignore missing lines (add to prevent accidental commits): %s — run `itervox init --update --workflow %s` to fix\n",
			strings.Join(r.GitignoreMissingLines, ", "), r.Workflow)
	}
	return b.String()
}

// renderFrontMatterReport lists the deprecated front-matter keys, each with
// where it moves, and the keys a settings file overrides (#239).
func renderFrontMatterReport(b *strings.Builder, r config.FrontMatterReport) {
	for _, key := range r.Deprecated {
		fmt.Fprintf(b, "deprecated: %s\n", config.DeprecationMessage(key))
	}
	for _, c := range r.Conflicts {
		fmt.Fprintf(b, "WARNING: %s\n", c.Message())
	}
}

// renderWatchedFiles lists the files a running daemon reloads on (#245).
func renderWatchedFiles(b *strings.Builder, files []watchedConfigFile) {
	for _, f := range files {
		label := f.Layer + " settings"
		if f.Layer == config.LayerWorkflow {
			label = "workflow"
		}
		state := ""
		if !f.Exists {
			state = " (not present; creating it is picked up)"
		}
		fmt.Fprintf(b, "watched: %s %s%s\n", label, f.Path, state)
	}
	if !slices.ContainsFunc(files, func(f watchedConfigFile) bool { return f.Layer == config.LayerUser }) {
		fmt.Fprintf(b, "watched: user settings off (%s=off, or no home directory)\n", config.UserSettingsEnv)
	}
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func whichItervox() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "bash", "-lc", "command -v itervox").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// doctorBinaryVersionDriftIsSerious decides whether a version-string mismatch
// between the running binary and the PATH binary warrants an ERROR (exit
// non-zero) rather than just a WARNING. Heuristic:
//
//   - identical version strings → no drift (returns false)
//   - one binary says `version=dev` (the unreleased local build marker) AND
//     the other reports a non-dev release tag → SERIOUS (returns true). This
//     is the canonical "I'm testing a dev build but my hooks invoke the
//     stable release" trap.
//   - any other shape of mismatch → WARNING only (returns false). Two stable
//     binaries with different SHAs is just "two installs", which doctor
//     should surface but not flag as a failed boot.
func doctorBinaryVersionDriftIsSerious(running, path string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	getVersion := func(bin string) string {
		out, err := exec.CommandContext(ctx, bin, "--version").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	a, b := getVersion(running), getVersion(path)
	if a == "" || b == "" || a == b {
		return false
	}
	aHasDev := strings.Contains(a, "version=dev") || strings.Contains(a, " dev ") || strings.HasSuffix(a, " dev")
	bHasDev := strings.Contains(b, "version=dev") || strings.Contains(b, " dev ") || strings.HasSuffix(b, " dev")
	// Only one side is dev → the dev/stable split case → serious.
	return aHasDev != bHasDev
}
