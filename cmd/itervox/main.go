package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/charmbracelet/x/term"
	"github.com/joho/godotenv"
	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/agentactions"
	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/app"
	"github.com/vnovick/itervox/internal/attachments"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/depsanalysis"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/outbox"
	"github.com/vnovick/itervox/internal/prwatch"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/github"
	"github.com/vnovick/itervox/internal/tracker/linear"
	"github.com/vnovick/itervox/internal/tracker/local"
	"github.com/vnovick/itervox/internal/workspace"
	"gopkg.in/natefinch/lumberjack.v2"
)

// Set by GoReleaser via ldflags — empty when built with `go build`
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func newAppSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func configuredBackend(command, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if backend := agent.BackendFromCommand(command); backend != "" {
		return backend
	}
	return "claude"
}

// validateBackend checks that the CLI for the requested agent backend is
// present and accessible. validatedBackends is a dedup set so each backend
// is validated at most once per startup. profileName is "" for the default
// agent and non-empty for named profiles (affects log messages only).
// Returns a non-nil error when the default backend fails validation so the
// caller can abort startup rather than silently waiting until dispatch time.
func validateBackend(backend, profileName string, validatedBackends map[string]struct{}, cfg *config.Config) error {
	switch backend {
	case "", "claude":
		if _, ok := validatedBackends["claude"]; ok {
			return nil
		}
		validatedBackends["claude"] = struct{}{}
		// Use the already-resolved command (absolute path or bare name) so
		// validation runs the same binary that will actually be executed,
		// not the bare name which may not be on PATH in a login shell.
		resolvedCmd := cfg.Agent.Command
		if profileName != "" {
			if p, ok := cfg.Agent.Profiles[profileName]; ok && p.Command != "" {
				resolvedCmd = p.Command
			}
		}
		if err := agent.ValidateClaudeCLICommand(resolvedCmd); err != nil {
			if profileName != "" {
				slog.Warn("claude CLI validation failed for profile", "profile", profileName, "error", err)
				return nil // profile failures are non-fatal
			}
			return fmt.Errorf("claude CLI not found or not executable: %w", err)
		}
		if profileName != "" {
			slog.Info("claude CLI validated successfully for profile", "profile", profileName)
		} else {
			slog.Info("claude CLI validated successfully")
		}
	case "codex":
		if _, ok := validatedBackends["codex"]; ok {
			return nil
		}
		validatedBackends["codex"] = struct{}{}
		resolvedCmd := cfg.Agent.Command
		if profileName != "" {
			if p, ok := cfg.Agent.Profiles[profileName]; ok && p.Command != "" {
				resolvedCmd = p.Command
			}
		}
		if err := agent.ValidateCodexCLICommand(resolvedCmd); err != nil {
			if profileName != "" {
				slog.Warn("codex CLI validation failed for profile", "profile", profileName, "error", err)
				return nil // profile failures are non-fatal
			}
			return fmt.Errorf("codex CLI not found or not executable: %w", err)
		}
		if profileName != "" {
			slog.Info("codex CLI validated successfully for profile", "profile", profileName)
		} else {
			slog.Info("codex CLI validated successfully")
		}
	case config.BackendOpenCode, config.BackendCursor, config.BackendOMP, config.BackendCustom:
		resolvedCmd := cfg.Agent.Command
		if profileName != "" {
			if p, ok := cfg.Agent.Profiles[profileName]; ok && p.Command != "" {
				resolvedCmd = p.Command
			}
		}
		// A custom backend is one command per profile, so it is
		// validated per command; the others once per backend.
		key := backend
		if backend == config.BackendCustom {
			key = backend + ":" + resolvedCmd
		}
		if _, ok := validatedBackends[key]; ok {
			return nil
		}
		validatedBackends[key] = struct{}{}
		if err := validateExtraBackendCLI(backend, resolvedCmd); err != nil {
			if profileName != "" {
				slog.Warn(backend+" CLI validation failed for profile", "profile", profileName, "error", err)
				return nil // profile failures are non-fatal
			}
			return fmt.Errorf("%s CLI not found or not executable: %w", backend, err)
		}
		slog.Info(backend+" CLI validated successfully", "profile", profileName)
	default:
		if profileName != "" {
			slog.Warn("unsupported backend in profile, will fall back to default runner", "profile", profileName, "backend", backend)
		} else {
			slog.Warn("unsupported default backend, will fall back to default runner", "backend", backend)
		}
	}
	return nil
}

// validateExtraBackendCLI checks the CLI of an OpenCode, Cursor, omp or custom
// backend. A var so tests can stub the checks.
var validateExtraBackendCLI = func(backend, command string) error {
	switch backend {
	case config.BackendOpenCode:
		return agent.ValidateOpenCodeCLICommand(command)
	case config.BackendCursor:
		return agent.ValidateCursorCLICommand(command)
	case config.BackendOMP:
		return agent.ValidateOMPCLICommand(command)
	default:
		return agent.ValidateCustomCommand(command, exec.LookPath)
	}
}

// generateAPIToken returns a cryptographically random 32-byte hex token
// suitable for use as an ephemeral ITERVOX_API_TOKEN. Matches the entropy
// of `openssl rand -hex 32`.
func generateAPIToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// shouldGenerateToken decides whether the daemon should auto-generate an
// ephemeral API token before binding. It is deliberately host-independent
// (see #48): bind address is not a security boundary — a loopback daemon
// sitting behind a tunnel or reverse proxy is exactly as exposed to the
// public internet as one bound to a non-loopback address, and the daemon
// has no way to detect that from inside the process. So generation is now
// gated purely on "is there already a token" and "did the operator
// explicitly opt out", regardless of what cfg.Server.Host is.
func shouldGenerateToken(allowUnauthenticated bool, envToken string) bool {
	if envToken != "" {
		return false
	}
	return !allowUnauthenticated
}

// secretEnvKeys names environment variables whose presence is interesting
// from a security/auth posture standpoint. When loadDotEnv populates one of
// these, an additional INFO line is emitted naming the keys (NEVER values)
// so an operator skimming stderr can confirm bearer-auth or tracker auth
// was wired up by the dotenv. The routine "dotenv: loaded" line stays at
// DEBUG to avoid log spam at the default verbosity level.
var secretEnvKeys = []string{
	"ITERVOX_API_TOKEN",
	"LINEAR_API_KEY",
	"GITHUB_TOKEN",
	"ANTHROPIC_API_KEY",
	// CORE-104: the Codex and Claude Code subscription credentials.
	"OPENAI_API_KEY",
	"CLAUDE_CODE_OAUTH_TOKEN",
}

// loadDotEnv silently loads .itervox/.env then .env from the current working
// directory, injecting missing variables into the process environment.
// Existing environment variables are never overwritten.
func loadDotEnv() {
	candidates := []string{
		filepath.Join(".itervox", ".env"),
		".env",
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		// Snapshot which sensitive keys are absent BEFORE the load so we can
		// diff after and report only newly-set keys. godotenv.Load doesn't
		// overwrite existing vars, so a key already present in the env was
		// not contributed by this file and we shouldn't credit it.
		absentBefore := make(map[string]struct{}, len(secretEnvKeys))
		for _, k := range secretEnvKeys {
			if _, present := os.LookupEnv(k); !present {
				absentBefore[k] = struct{}{}
			}
		}

		if err := godotenv.Load(p); err != nil {
			slog.Warn("dotenv: failed to load", "path", p, "err", err)
			return
		}
		slog.Debug("dotenv: loaded", "path", p)

		var setKeys []string
		for k := range absentBefore {
			if _, present := os.LookupEnv(k); present {
				setKeys = append(setKeys, k)
			}
		}
		if len(setKeys) > 0 {
			slog.Info("env: bearer auth / API key configured from dotenv",
				"path", p, "keys", setKeys)
		}
		return // stop at first file found
	}
}

// bootCrash is the crash left by the previous run, detected once by
// armCrashOutput in main() before any run() generation starts (so it is
// written before any reader exists and read-only afterwards). Every run()
// generation of this boot reports it in HEARTBEAT.md (CORE-007).
var bootCrash crashReport

// noPrintToken is --no-print-token, set once in main() from flag.Parse before
// any run() generation starts and read-only afterwards (same lifecycle as
// bootCrash). It suppresses the tokenised dashboard URL on stderr in every
// mode (CORE-012); see announceDashboardToken.
var noPrintToken bool

func main() {
	// #258: the Landlock launcher re-executes this binary; it restricts
	// itself and execs the agent before anything else runs.
	if code, ok := agent.RunIsolationHelper(os.Args); ok {
		exitWithoutCleanup(code)
	}
	runGuardrailEntrypoint(os.Args) // #204: shims and hooks, before any daemon start-up work
	// M4-close D8: redacting, format-aware stderr logging from the first
	// line, until bootLogHandlers installs the full stderr+file handler.
	slog.SetDefault(slog.New(earlyLogHandler(os.Stderr, os.Args, os.Getenv("ITERVOX_LOG_FORMAT"))))
	runHookEntrypoint(os.Args)    // itervox hook: the session's own environment, no daemon start-up
	runRefereeEntrypoint(os.Args) // itervox referee: CI referee, before .env is loaded
	loadDotEnv()                  // must run before config.LoadConfig / os.Getenv calls
	installSupervisorToken()      // #119: before anything reads ITERVOX_API_TOKEN
	// Drop GIT_DIR / GIT_WORK_TREE / … that git exports into hooks (and that
	// a .env could carry): itervox may be started from a git hook, and every
	// subprocess it spawns — git, gh, hooks, agent CLIs — must act on the
	// repository its working directory names, never the enclosing one.
	// gitexec.Command scrubs per call as well; this covers every other spawn.
	gitexec.UnsetInProcess()
	// Register a pre-set ITERVOX_API_TOKEN (from the real environment or
	// loaded above via .itervox/.env) for exact-value log redaction. See
	// logging.RegisterSecret's doc comment: agent subprocesses inherit this
	// env var, and its bare-hex shape doesn't match any pattern-based
	// redaction rule. No-ops when unset (loadDotEnv leaves it empty in that
	// case) — the auto-generated-token path below registers separately once
	// a value actually exists.
	logging.RegisterSecret(os.Getenv("ITERVOX_API_TOKEN"))
	setItervoxBinEnv()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "init":
			runInit(os.Args[2:])
			return
		case "run": // #252: one issue, then exit (CI)
			runIssueCLI(os.Args[2:])
			return
		case "clear":
			runClear(os.Args[2:])
			return
		case "action":
			runAction(os.Args[2:])
			return
		case "stop":
			runStop(os.Args[2:])
			return
		case "status":
			runStatus(os.Args[2:])
			return
		case "open":
			runOpen(os.Args[2:])
			return
		case "doctor":
			runDoctor(os.Args[2:])
			return
		case "quickstart":
			runQuickstart(os.Args[2:])
			return
		case "demo":
			runArgs, ok, err := prepareDemo(os.Args[2:], os.Stdout)
			if err != nil {
				fmt.Fprintf(os.Stderr, "itervox demo: %v\n", err)
				fatalExit(2)
			}
			if !ok {
				return
			}
			// Continue into run mode against the scratch workflow.
			os.Args = runArgs
		case "models":
			runModels(os.Args[2:])
			return
		case "deps":
			runDeps(os.Args[2:])
			return
		case "secret":
			runSecret(os.Args[2:])
			return
		case "hub": // #228
			runHub(os.Args[2:])
			return
		case "token": // #214
			runToken(os.Args[2:])
			return
		case "evals": // profile evals: recorded (free) / live / record / promote
			runEvals(os.Args[2:])
			return
		case "attest": // signed checks
			runAttest(os.Args[2:])
			return
		case "mcp": // #216
			runMCP(os.Args[2:])
			return
		case "config":
			runConfig(os.Args[2:])
			return
		case "pack": // packs (docs/design/packs.md)
			runPack(os.Args[2:])
			return
		case "import":
			runImport(os.Args[2:])
			return
		case "export":
			runExport(os.Args[2:])
			return
		case "report":
			runReport(os.Args[2:])
			return
		case "task": // #251
			runTask(os.Args[2:])
			return
		case "knowledge": // the project brief
			runKnowledge(os.Args[2:])
			return
		case "watch", "logs", "pause", "resume", "halt", "dispatch", "workers", "reply", "approve", "evidence": // #120, #240, #375
			runClientCommand(os.Args[1], os.Args[2:])
			return
		case "--version", "-version":
			fmt.Printf("itervox %s (commit: %s, built: %s)\n", version, commit, date)
			return
		case "help", "--help", "-help", "-h":
			printUsage()
			return
		}
	}

	flag.Usage = printUsage
	workflowPath := flag.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md")
	logsDir := flag.String("logs-dir", "", "directory for rotating log files (default: a per-project dir under ~/.itervox/logs)")
	verbose := flag.Bool("verbose", false, "enable DEBUG-level logging (includes Claude output)")
	shutdownGrace := flag.Duration("shutdown-grace", 30*time.Second, "how long a drain waits for in-flight agent turns on SIGINT/SIGTERM (or before applying an operator edit to WORKFLOW.md) before cancelling them; a second signal stops at once")
	logFormatFlag := flag.String("log-format", "", "log format: text|json for the log file and stderr (default: text; env: ITERVOX_LOG_FORMAT; flag wins over env)")
	flag.BoolVar(&noPrintToken, "no-print-token", false, "never print the tokenised dashboard URL on stderr (by default it is printed only when stderr is a terminal; ITERVOX_PRINT_TOKEN=1 forces it; an auto-generated token is always written to <logs-dir>/api-token, mode 0600)")
	flag.BoolVar(&tuiFlag, "tui", false, "removed in v0.3: the terminal UI is gone; watch a running daemon with itervox watch")
	flag.BoolVar(&noHubFlag, "no-hub", false, "do not become or join the machine's itervox hub (#228; same as hub.enabled: false)")
	flag.BoolVar(&headlessFlag, "headless", false, "never print the tokenised dashboard URL, even on a terminal (watch with: itervox watch)")
	flag.Parse()
	exitIfTUIRequested() // #240: --tui is gone; point to itervox watch

	logLevel := slog.LevelInfo
	if *verbose {
		logLevel = slog.LevelDebug
	}

	// Resolve the file-sink log format. requestedLogFormat mirrors the
	// picked-before-validation value so we can warn exactly once when it
	// falls back to text because of an unrecognized value — resolveLogFormat
	// itself is pure and silently normalizes, so the warn lives here instead.
	// envLogFormat is captured once (wave-1 polish nit) rather than calling
	// os.Getenv("ITERVOX_LOG_FORMAT") twice for what must be the same value
	// within a single process invocation.
	envLogFormat := os.Getenv("ITERVOX_LOG_FORMAT")
	requestedLogFormat := *logFormatFlag
	if requestedLogFormat == "" {
		requestedLogFormat = envLogFormat
	}
	logFormat := resolveLogFormat(*logFormatFlag, envLogFormat)
	if requestedLogFormat != "" && requestedLogFormat != logFormat {
		slog.Warn("invalid --log-format/ITERVOX_LOG_FORMAT value, falling back to text",
			"value", requestedLogFormat, "valid_values", "text, json")
	}

	// Resolve the logs directory.  When --logs-dir is not set we derive a
	// per-project path under ~/.itervox/logs/<kind>/<slug> so that logs are
	// co-located with workspaces and automatically scoped to the project.
	// We do a lightweight early config read solely to get the tracker kind and
	// project slug; failures are non-fatal and fall back to a per-project default.
	resolvedLogsDir := *logsDir
	if resolvedLogsDir == "" {
		resolvedLogsDir = defaultLogsDir(*workflowPath)
	}

	// Refuse a second daemon BEFORE touching any shared state.
	//
	// This check used to run after the logs directory was created and the
	// rotating file handler installed, so a daemon that was about to be
	// rejected had already written to the log file the live daemon owns —
	// interleaving two daemons' output in one file and rotating it out from
	// under the running one. Nothing below this point may precede the guard.
	if pid, recorded, pidPath, err := claimPIDFile(*workflowPath); err != nil {
		// Deliberately NOT writeStartupErrorMarker: that writes
		// STARTUP_ERROR.md into the directory the LIVE daemon owns, and the
		// heartbeat writer reads it to report "Daemon: degraded". A refused
		// second start would therefore flip a perfectly healthy daemon to
		// degraded with someone else's error, until an operator ran
		// `itervox doctor --clear-startup-error`.
		//
		// This is also not a startup CONFIG error — the config is fine; the
		// operator simply started twice. stderr is the right and only channel.
		fmt.Fprintln(os.Stderr, err.Error())
		_ = pid
		_ = recorded
		_ = pidPath
		fatalExit(1)
	}
	// The claim above WROTE the pid file, so this process now owns it from
	// here rather than from the later write. Every exit path between this
	// point and the fuller cleanup block below must release it, or a refused
	// start would strand a claim no live process backs (issue #64).
	defer removePIDFile(*workflowPath)
	onFatalExit = func() { removePIDFile(*workflowPath) }

	// Tee logs to stderr and a rotating file under <logs-dir>/itervox.log.
	if err := os.MkdirAll(resolvedLogsDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "failed to create logs dir %s: %v\n", resolvedLogsDir, err)
		fatalExit(1)
	}
	// CORE-114: retention is operator-tunable through the environment:
	//   ITERVOX_LOG_MAX_SIZE_MB   rotate at this size (default 10)
	//   ITERVOX_LOG_MAX_BACKUPS   rotated files kept (default 5)
	//   ITERVOX_LOG_MAX_AGE_DAYS  delete rotated files older than this (default 0 = off)
	logRetention, retentionErr := daemonLogRetentionFromEnv(os.Getenv)
	if retentionErr != nil {
		// Logging is not set up yet: stderr is the only channel (M6-close V2).
		fmt.Fprintf(os.Stderr, "itervox: %v\n", retentionErr)
		fatalExit(1)
	}
	rotatingFile := &lumberjack.Logger{
		Filename:   filepath.Join(resolvedLogsDir, "itervox.log"),
		MaxSize:    logRetention.MaxSizeMB,
		MaxBackups: logRetention.MaxBackups,
		MaxAge:     logRetention.MaxAgeDays,
		Compress:   true,
	}
	// CORE-059: stderr uses the resolved --log-format, so `json` yields one
	// JSON object per slog record on stderr too; text is human (charmlog).
	// Both sinks sit behind the RedactingHandler (T-29 / F-NEW-A): any
	// string attr or msg matching a known secret pattern (Bearer tokens,
	// lin_api_*, ghp_*, …) is rewritten to "***" before reaching either.
	bootHandler, stderrHandler := bootLogHandlers(os.Stderr, rotatingFile, logLevel, logFormat)
	slog.SetDefault(slog.New(bootHandler))
	// stderrOnly bypasses the rotating-file sink. Use it for any record that
	// must NEVER hit disk — e.g. the dashboard URL that intentionally carries
	// the bearer token for copy/paste once at startup (and only when stderr
	// is a terminal or ITERVOX_PRINT_TOKEN=1 — see announceDashboardToken,
	// CORE-012). NOT wrapped in
	// RedactingHandler because that one emit is the explicit secret-display
	// path; redacting it would defeat the purpose of showing the URL to the
	// operator. Every other slog default goes through the redacting wrapper.
	stderrOnly := slog.New(stderrHandler)
	slog.Info("itervox starting", "version", version, "commit", commit, "date", date)
	slog.Info("logging to file", "path", rotatingFile.Filename,
		"max_size_mb", logRetention.MaxSizeMB, "max_backups", logRetention.MaxBackups, "max_age_days", logRetention.MaxAgeDays)
	// CORE-007: capture crash dumps from every goroutine in crash.log and
	// report a crash left by the previous run once, in HEARTBEAT.md.
	// The report is kept on the error path too: prepareCrashLog has already
	// moved the marker by the time arming can fail, so dropping it here
	// would lose the previous run's crash for good (M0-close fix-G).
	report, err := armCrashOutput(resolvedLogsDir)
	if err != nil {
		slog.Warn("crash: crash output not armed", "error", err)
	}
	bootCrash = report
	logPATHResolution(applyLoginShellPATH(*workflowPath)) // #119: before any agent CLI lookup

	// Top-level context: cancelled on first SIGINT/SIGTERM to begin graceful drain.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	// CORE-042: reap the process groups a kill -9'd previous daemon left
	// behind (the pid-file claim above makes us the only owner), then record
	// this daemon's local agent/hook groups for the next start.
	pgidLedger := startAgentPGIDLedger(*workflowPath)
	go func() {
		defer failFastOnPanic("agent-pgid-ledger")
		pgidLedger.Run(ctx)
	}()

	// Refuse to start when a previous daemon is still running for this
	// workflow. Without this guard a second daemon would silently stomp the
	// first's HEARTBEAT.md, automation_queue.json, and per-issue logs,
	// producing the symptom triad: "stale HEARTBEAT.md", "lost queue
	// entries", "dashboard URL points at a daemon I can't find".

	// Write a per-project PID file so `itervox stop` can find and terminate
	// this daemon. Cleaned up on graceful shutdown (see defer below).
	// The pid file was already written by claimPIDFile's atomic claim above;
	// re-writing it here would reintroduce the unconditional overwrite that
	// made the guard racy. This block now only registers cleanup.
	if pidPath, err := pidFilePath(*workflowPath); err != nil {
		slog.Warn("itervox: could not resolve PID file path", "error", err)
	} else {
		slog.Info("itervox: holding PID file claim", "path", pidPath, "pid", os.Getpid())
		// Clean shutdown removes pidfile, dashboard_url, and HEARTBEAT.md
		// together so a future operator never sees stale state from this
		// run. Doctor / `itervox status` rely on these files being either
		// fresh or absent to give accurate "is it alive" verdicts.
		defer removePIDFile(*workflowPath)
		defer removeHeartbeatFile(*workflowPath)
		defer removeDaemonRegistryEntry() // never outlive daemon.pid
		// dashboard_url goes before the registry record, the reverse of
		// startup: a process scan never sees this pid with a port but no
		// record (a pre-registry daemon with an unknown token).
		defer removeDashboardURLFile(*workflowPath)
		defer stopHub() // #228: hand the hub over before the record goes
		// os.Exit skips the defers above, so every fatalExit path — a failed
		// rebind, an invalid config on the first iteration — used to leave
		// these files behind and make doctor report a daemon that had died.
		// Same cleanup, reachable from fatalExit. See exit.go's onFatalExit.
		onFatalExit = func() {
			removeDashboardURLFile(*workflowPath)
			removeDaemonRegistryEntry()
			removeHeartbeatFile(*workflowPath)
			removePIDFile(*workflowPath)
		}
	}

	// Outer loop: restart when WORKFLOW.md changes.
	// firstIter gates the os.Exit on config-load/validation failure: a typo at
	// boot is fatal (the user has no good config to fall back on), but a typo
	// during a live edit must NOT kill the daemon — the watcher will fire
	// again when the user fixes the file, and we'll retry on the next tick.
	// reloadAttempt feeds reloadBackoff for exponential retry timing (T-26):
	// resets to 0 on every successful load so transient errors don't compound.
	firstIter := true
	reloadAttempt := 0
	// The HTTP socket outlives run(): it is bound once here and handed to each
	// run() as a per-generation view, so a config reload keeps the port and
	// never races EADDRINUSE against the previous server's shutdown. Rebinding
	// happens only when a reload actually changes server.host/server.port.
	var srvPersist *persistentListener
	var srvAddr string
	for {
		// M1-close C2: load under the settings lock and advance the settings
		// generation in the same critical section, so a settings save still
		// in flight from the previous generation either lands before this
		// load reads the file or is refused (503, nothing written) after it.
		loaded, _, err := loadSettingsGeneration(*workflowPath)
		if err == nil {
			err = config.ValidateDispatch(loaded)
		}
		if err != nil {
			if firstIter {
				slog.Error("startup: config invalid", "path", *workflowPath, "error", err)
				writeStartupErrorMarker(*workflowPath, err)
				fatalExit(1)
			}
			wait := reloadBackoff(reloadAttempt)
			retryAt := time.Now().Add(wait)
			publishConfigInvalid(&server.ConfigInvalidStatus{
				Path:         *workflowPath,
				Error:        err.Error(),
				RetryAttempt: reloadAttempt + 1,
				RetryAt:      retryAt.Format(time.RFC3339),
			})
			slog.Warn("reload: config invalid, keeping daemon alive — fix WORKFLOW.md to resume",
				"path", *workflowPath, "error", err, "retry_attempt", reloadAttempt+1, "retry_in", wait.String())
			// CORE-057: no generation runs here, so nothing to drain — but the
			// signal must still be honoured (a bare Sleep ignored SIGTERM for
			// as long as the file stayed invalid).
			select {
			case <-time.After(wait):
			case sig := <-sigCh:
				slog.Info("shutdown: signal while WORKFLOW.md is invalid; no generation is running, exiting", "signal", sig)
				return
			}
			reloadAttempt++
			continue
		}
		cfg := loaded
		logFrontMatterReport(*workflowPath, cfg.FrontMatter) // #239: once per notice
		maybeStartHub(ctx, cfg, *workflowPath, noHubFlag)    // #228: once, outside the event loop
		logIsolationDirectoryMode(cfg)
		firstIter = false
		reloadAttempt = 0         // reset on every successful load
		publishConfigInvalid(nil) // clear the banner

		// Auto-discover models at startup when WORKFLOW.md doesn't have available_models.
		// This ensures the dashboard model dropdown is populated even for pre-existing configs.
		if len(cfg.Agent.AvailableModels) == 0 {
			claudeModels := agent.ListClaudeModels()
			codexModels := agent.ListCodexModels()
			cfg.Agent.AvailableModels = map[string][]config.ModelOption{
				"claude": make([]config.ModelOption, len(claudeModels)),
				"codex":  make([]config.ModelOption, len(codexModels)),
			}
			for i, m := range claudeModels {
				cfg.Agent.AvailableModels["claude"][i] = config.ModelOption{ID: m.ID, Label: m.Label}
			}
			for i, m := range codexModels {
				cfg.Agent.AvailableModels["codex"][i] = config.ModelOption{ID: m.ID, Label: m.Label}
			}
			slog.Info("models auto-discovered", "claude", len(claudeModels), "codex", len(codexModels))
		}

		// Bind — or rebind, when a reload changed server.host/server.port —
		// the shared HTTP socket. A bind failure is fatal on the first
		// iteration and on reload alike: the operator must free the port or
		// change `server.port`; retrying every second would just spam.
		host := cfg.Server.Host
		port := 0
		if cfg.Server.Port != nil {
			port = *cfg.Server.Port
		}
		// Rebind only when the RESOLVED socket actually changes. Comparing
		// the literal "host:port" treated `127.0.0.1` -> `localhost` as a
		// move, even though it is the same socket.
		if srvPersist == nil || !sameBindTarget(srvAddr, host, port) {
			// Release the old socket BEFORE binding the new one. The previous
			// order (bind, then close) assumed a changed key implied a
			// different socket, so the two could never collide; the alias
			// case above disproves that, and the daemon hit EADDRINUSE
			// against its own listener and called fatalExit -> os.Exit,
			// skipping the deferred cleanup of daemon.pid / dashboard_url /
			// HEARTBEAT.md and leaving `itervox doctor` reporting a live
			// daemon that had died. Closing first cannot regress the failure
			// path: a failed bind was already fatal either way.
			if srvPersist != nil {
				_ = srvPersist.Close()
				srvPersist = nil
			}
			raw, addr, err := listenStrict(host, port)
			if err != nil {
				fmt.Fprintln(os.Stderr, err.Error())
				fmt.Fprintln(os.Stderr,
					"hint: to run two itervox daemons in parallel, set a distinct `server.port` per repo in WORKFLOW.md, or `server.port: 0` to let the OS pick a free port.")
				writeStartupErrorMarker(*workflowPath, err)
				fatalExit(1)
			}
			srvPersist = newPersistentListener(raw)
			srvAddr = addr
			// CORE-058: say which source chose the bind (env vars beat WORKFLOW.md).
			slog.Info("HTTP server listening", "addr", addr,
				"host_source", cfg.Server.HostSource, "port_source", cfg.Server.PortSource)
		}

		runCtx, runCancel := context.WithCancel(ctx)
		// CORE-057: one drain control per generation; reloadReq carries an
		// operator edit (self-writes are suppressed by CORE-116) to the loop
		// below, which drains before reloading instead of cancelling turns.
		dc := newDrainControl()
		reloadReq := make(chan []string, 1) // the changed files

		// Watch WORKFLOW.md and the settings files (#245); request a
		// drain-then-reload on a change that loads. An edit that does not
		// load keeps this generation running and shows on the banner.
		go func() {
			defer failFastOnPanic("workflow-watcher")
			// Baselines = the bytes cfg was parsed from, not the watcher's
			// own first readings: an edit between the load above and this
			// start still reloads (M1-close C2).
			onChange := func(changed []string) {
				// The only sender: a pending request is merged with this
				// one, so the drain names every file that changed. The
				// reload re-reads all of them either way.
				select {
				case pending := <-reloadReq:
					changed = mergeChangedFiles(pending, changed)
				default:
				}
				reloadReq <- changed
			}
			if err := watchConfigFiles(runCtx, *workflowPath, cfg, onChange, configWatchOptions{}); err != nil && runCtx.Err() == nil {
				slog.Warn("workflow watcher stopped", "error", err)
			}
		}()

		runDone := make(chan error, 1)
		go func() {
			defer failFastOnPanic("run-generation")
			runDone <- run(runCtx, cfg, *workflowPath, rotatingFile.Filename, rotatingFile, logLevel, logFormat, stderrOnly, srvPersist.generation(), srvAddr, dc)
		}()

		var runErr error
		// Wait for run to finish, an operator edit, or a signal.
		select {
		case err := <-runDone:
			runCancel()
			if ctx.Err() != nil {
				return // top-level shutdown already in progress
			}
			runErr = err
		case changed := <-reloadReq:
			var shutdown bool
			runErr, shutdown = reloadDrain(ctx, dc, changedConfigFilesLabel(*workflowPath, changed), *shutdownGrace, sigCh, runDone, runCancel, cancel)
			if shutdown {
				return
			}
		case sig := <-sigCh:
			shutdownDrain(sig, dc, *shutdownGrace, sigCh, runDone, cancel)
			return
		}

		if ctx.Err() != nil {
			return // top-level shutdown
		}

		// Bind failures — the one class of error the retry loop must never
		// spin on — are handled fatally at bind time above, before run() is
		// even started. Everything run() can return is either a clean reload
		// or something the loop can patiently re-attempt: the loop re-reads
		// WORKFLOW.md each iteration, so operator fixes take effect.
		reloadMsg, reloadDelay := reloadPlanForRunExit(runErr)
		// Real run errors WARN; a clean reload (nil or wrapped context.Canceled)
		// is Debug-level — matches internal/workflow/watcher.go's "file changed"
		// signal. Promoting it to Info would spam stderr on every save.
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			slog.Warn(reloadMsg, "error", runErr, "delay", reloadDelay.String())
		} else {
			slog.Debug(reloadMsg)
		}
		if waitBeforeReload(ctx, reloadDelay, sigCh) {
			cancel()
			return
		}
	}
}

// run starts the orchestrator (and optionally the HTTP server) and blocks until
// runCtx is cancelled. logFile is passed to the HTTP server for the /api/v1/logs endpoint.
// fileWriter is the rotating log file writer; logLevel is the configured log level;
// logFormat ("text" or "json", see resolveLogFormat) selects the file sink's
// slog.Handler via newFileLogHandler. All three are used to redirect slog away
// from stderr once the TUI takes the terminal.
//
// srvListener is a per-run view of the daemon's shared HTTP socket (see
// persistentListener) and actualAddr its bound host:port. run() does not bind:
// the socket outlives it, so reloads keep the port. run() must not return
// while its HTTP server could still accept — the next run() serves on the
// same socket.
func run(ctx context.Context, cfg *config.Config, workflowPath string, logFile string, fileWriter io.Writer, logLevel slog.Level, logFormat string, stderrOnly *slog.Logger, srvListener net.Listener, actualAddr string, dc *drainControl) error {
	// The settings generation this run's config was loaded under (the main
	// loop's loadSettingsGeneration bumped it just before calling run, and
	// nothing bumps it again until run has returned). Saves made by this
	// generation's adapter and TUI are refused once a reload supersedes it.
	settingsGen := currentSettingsGeneration(workflowPath)
	tr, err := buildTracker(cfg)
	if err != nil {
		return fmt.Errorf("build tracker: %w", err)
	}

	var runner agent.Runner = agent.NewBackendMultiRunner()
	runner = commandResolverRunner{inner: runner}
	if demoSession != nil {
		// `itervox demo` (#76): the session's memory tracker and scripted
		// runner; no agent CLI is needed, so none is validated below.
		tr = demoSession.tracker
		runner = demoSession.runner
	}
	resolveTrackerAssignee(ctx, cfg, tr) // #182: off the event loop, before the store reads through it
	tr, webhooks := withTrackerStore(ctx, cfg, workflowPath, tr)
	listsLocally := trackerListsLocally(cfg, tr) // related work: list reads cost no tracker request
	tr = withLocalSync(cfg, workflowPath, tr)    // #118
	if demoSession == nil {
		tr = withLocalTasks(cfg, tr) // #251: Itervox-only tasks next to Linear/GitHub
	}

	// T-32: apply SSH StrictHostKeyChecking config. run() executes once per
	// generation, i.e. at startup AND on every WORKFLOW.md reload.
	applySSHStrictHostConfig(cfg)

	// Validate CLI availability for the default agent command and all profiles.
	// A missing default binary is a hard error — fail before entering the
	// dispatch loop so the user sees it immediately rather than at dispatch time.
	validatedBackends := make(map[string]struct{})
	if demoSession == nil {
		if err := validateBackend(configuredBackend(cfg.Agent.Command, cfg.Agent.Backend), "", validatedBackends, cfg); err != nil {
			return fmt.Errorf("agent startup: %w", err)
		}
		for name, profile := range cfg.Agent.Profiles {
			if err := validateBackend(configuredBackend(profile.Command, profile.Backend), name, validatedBackends, cfg); err != nil {
				slog.Warn("agent startup: profile validation failed", "profile", name, "error", err)
			}
		}
	}
	wm := workspace.NewManager(cfg)

	// Remove workspaces for issues that were terminal when we last shut down.
	// T-49: capture the wait closure so shutdown can ensure cleanup finished
	// before the daemon exits (otherwise an in-flight tracker.FetchIssuesByStates
	// could be aborted mid-call when ctx is cancelled).
	// M4-close BH-M4-2: keep the worktrees of reviews a drain refused.
	pendingReviewsPath := ""
	if logFile != "" {
		pendingReviewsPath = filepath.Join(filepath.Dir(logFile), "pending_reviews.json")
	}
	keepForReview := orchestrator.LoadPendingReviewIdentifiers(pendingReviewsPath)
	cleanupWait := orchestrator.StartupTerminalCleanup(ctx, tr, cfg.Tracker.TerminalStates, func(id string) error {
		if _, keep := keepForReview[id]; keep {
			slog.Info("startup cleanup: keeping workspace for a pending review", "identifier", id)
			return nil
		}
		return wm.RemoveWorkspace(ctx, id, "")
	})
	defer cleanupWait()

	refreshChan := make(chan struct{}, 1)
	logBuf := logbuffer.New()
	// Persist per-issue logs to disk alongside the main log file so they
	// survive restarts and remain viewable after an issue completes.
	if logFile != "" {
		logBuf.SetLogDir(filepath.Join(filepath.Dir(logFile), "issues"))
	}
	orch := orchestrator.New(cfg, tr, runner, wm)
	if demoSession != nil {
		demoSession.attach(orch)
	}
	if os.Getenv("ITERVOX_DRY_RUN") == "1" {
		orch.DryRun = true
		slog.Info("itervox: dry-run mode enabled — agents will not be dispatched")
	}
	orch.SetLogBuffer(logBuf)
	defer watchPolicyChanges(orch)()                                      // approval integrity: banner + watcher reports
	orch.RevertScan = lessonRevertScan(cfg, workflowPath)                 // #217: reverted-PR lessons
	sessTmux := wireSessions(orch, cfg, workflowPath, demoSession != nil) // #178
	orch.SetDepsSidecarPath(depsanalysis.SidecarPath(filepath.Dir(workflowPath)))
	// unified-dependency-graph Task 6 — operator deps-override dismissals live
	// under the project's .itervox/ dir (not logDir) so they persist alongside
	// the sidecar they dismiss edges from, independent of --log placement.
	orch.SetDepsOverridesFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "deps_overrides.json"))
	orch.SetPlaybookOverridesFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "playbook_overrides.json")) // #218
	orch.SetPushLanesFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "push_lanes.json"))                 // guardrails.lanes
	orch.SetStackSplitsFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "stack_splits.json"))             // guardrails.lanes.split
	orch.SetTaskSpecsFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "task_specs.json"))                 // #251
	// The files attached to tasks and plan rounds (.itervox/runtime/attachments/):
	// one store for the server, the planner and the workers.
	attachStore := attachments.NewStore(attachments.DirFor(workflowPath))
	attachStore.SweepStaging()
	orch.SetAttachmentStore(attachStore)
	// Per-issue profile overrides: loaded by every generation, so they survive
	// a WORKFLOW.md / settings reload as well as a restart.
	orch.SetIssueProfilesFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "issue_profiles.json"))
	orch.SetVerifyBasesFile(filepath.Join(filepath.Dir(workflowPath), ".itervox", "verify_bases.json")) // #390

	// outbox Task 3 — write-ahead outbox for tracker state transitions and
	// comments (docs/superpowers/specs/2026-08-06-write-ahead-outbox-design.md).
	// outbox.New never fails the daemon: a missing or corrupt outbox.json
	// starts an empty in-memory outbox and logs a Warn (see its doc
	// comment) rather than blocking startup, same posture as
	// deps_overrides.json above. cfg.Tracker.Outbox (default true,
	// load-time only, not cfgMu-guarded) is the kill switch: when false,
	// the orchestrator keeps its New()-constructed directWriteSink and no
	// flusher goroutine starts, so behavior is byte-identical to
	// pre-outbox itervox — the outbox handle is still constructed (cheap,
	// and lets an operator flip the flag on a later reload without a
	// restart... though today the flag is load-time-only, so a reload
	// still requires a restart to take effect) but never wired in.
	ob, err := outbox.New(filepath.Join(filepath.Dir(workflowPath), ".itervox", "outbox.json"))
	if err != nil {
		return fmt.Errorf("build outbox: %w", err)
	}
	if cfg.Tracker.Outbox {
		orch.SetWriteSink(orchestrator.NewOutboxWriteSink(ob))
		orch.SetOutbox(ob)
		wireCoalescedPush(cfg, ob, tr) // #115
	}

	if profilesUseVerify(cfg) {
		setupAttestation(orch, workflowPath) // signed checks: key exists before any run
	}

	var agentSessionsDir string
	if logFile != "" {
		logDir := filepath.Dir(logFile)
		orch.SetHistoryFile(filepath.Join(logDir, "history.json"))
		orch.SetPausedFile(filepath.Join(logDir, "paused.json"))
		orch.SetInputRequiredFile(filepath.Join(logDir, "input_required.json"))
		orch.SetAutomationQueueFile(filepath.Join(logDir, "automation_queue.json"))
		// Gap §5.3 — persist rate_limited auto-switch overrides so a daemon
		// crash mid-flight doesn't lose them and re-dispatch under the
		// original (rate-limited) profile.
		orch.SetAutoSwitchedFile(filepath.Join(logDir, "auto_switched.json"))
		// CORE-053 — the backend circuit breakers survive a restart.
		orch.SetBackendHealthFile(filepath.Join(logDir, "backend_health.json"))
		orch.SetPendingReviewsFile(pendingReviewsPath)                                      // M4-close BH-M4-2
		orch.SetSpendFile(filepath.Join(logDir, "issue_spend.json"))                        // #136
		orch.SetPROutcomesFile(filepath.Join(logDir, "pr_outcomes.json"))                   // outcome visibility
		orch.SetPREventsFile(filepath.Join(logDir, "pr_events.json"))                       // #173
		orch.SetPRLanesFile(filepath.Join(logDir, "pr_lanes.json"))                         // #389
		orch.SetNeedsPersonFile(filepath.Join(logDir, "needs_person.json"))                 // #389
		orch.SetDeferredStateMovesFile(filepath.Join(logDir, "deferred_state_moves.json"))  // #177
		orch.SetLabelTransitionsFile(filepath.Join(logDir, "label_transitions.json"))       // #368
		orch.SetReviewContinuationsFile(filepath.Join(logDir, "review_continuations.json")) // review and continue
		orch.SetFeedFile(filepath.Join(logDir, "feed.jsonl"))                               // #213
		orch.SetAnswersLog(answers.New(filepath.Join(logDir, answers.FileName)))            // answered questions
		orch.SetDispatchPauseFile(filepath.Join(logDir, "dispatch_paused.json"))            // #213
		agentSessionsDir = filepath.Join(logDir, "sessions")
		orch.SetAgentLogDir(agentSessionsDir)
	}
	if name := cfg.Tracker.ScopeName(); cfg.Tracker.Kind != "" && name != "" {
		orch.SetHistoryKey(cfg.Tracker.Kind + ":" + name)
	}

	appSessionID := newAppSessionID()
	orch.SetAppSessionID(appSessionID)
	if fn := hubSlackThreadHookEnv(cfg, workflowPath); fn != nil {
		orch.SetHookThreadEnv(fn) // #376
	}

	// Phase 1.3 advisory — when deps_analyzer_profile is set but no sidecar
	// has been written, surface a single info-level line so operators
	// understand why the Deps tab shows tracker-only relations. The
	// dashboard's "Analyze dependencies" button (or `itervox deps analyze`
	// from the shell) closes the gap.
	advertiseMissingDepsSidecar(cfg, workflowPath)

	// depsSvc is constructed here — before buildSnapFunc, not after — because
	// runner/orch/agentSessionsDir are all already available (set above) and
	// newDepsAnalyzerService starts no goroutines of its own (work begins
	// lazily on EnqueueAnalysis); there is no real construction-order
	// problem to solve, so depsSvc is passed to buildSnapFunc as a plain,
	// always-non-nil parameter rather than threaded in via a second-phase
	// bind. bindDepsNotify is the one piece that genuinely needs two-phase
	// wiring — srv.Notify doesn't exist until `server.New` runs inside the
	// `srvListener != nil` block below — so it stays called from there.
	depsSvc, bindDepsNotify := wireDepsAnalyzerService(ctx, orch, cfg, tr, runner, workflowPath, agentSessionsDir)
	// The plan service (internal/issueplan): drafts on demand, no goroutine
	// until a plan is requested.
	planSvc := newPlanService(ctx, orch, cfg, tr, runner, workflowPath, agentSessionsDir)
	planSvc.attach = attachStore
	defer planSvc.Close()
	// The plan gate (agent.plan_required_labels): approvals from the plan
	// files, and drafts for the issues it holds.
	seedPlanGate(orch, cfg.Agent.PlanRequiredLabels, planSvc.store)
	seedSplitHolds(orch, planSvc.store) // #388
	// What an approved plan's checks require of each run: from the plan
	// files, never the worktree.
	orch.SetPlanChecksSource(planChecksSource(planSvc.store))
	wireRelatedWork(orch, cfg, tr, listsLocally, planSvc.store) // related work (docs/design/manager.md §3)
	// Labelled issues and "Create and plan" tasks both reach the hook.
	orch.SetPlanRequiredHook(planSvc.planRequired)

	// System visibility: the run monitor (sysmon_wire.go).
	runMon, removeRunMon := startRunMonitor(ctx, cfg, workflowPath, orch)
	defer removeRunMon()
	snap := withSystemSnapshot(buildSnapFunc(orch, tr, cfg, appSessionID, logBuf, workflowPath, depsSvc, ob), runMon.mon)

	// HTTP server setup. The listener was bound by main's reload loop —
	// which owns the socket across reloads — before the TUI starts, so the
	// dashboard URL for the 'w' key is already accurate.
	//
	// Explicit port from WORKFLOW.md: NEVER auto-shift on EADDRINUSE. Silent
	// shifting is the canonical "Vite proxies to 8090 but the daemon is on
	// 8091" trap — operators trust WORKFLOW.md to be the source of truth
	// for the port. If the explicit port is taken, the operator must change
	// WORKFLOW.md OR stop the conflicting process. That failure is handled
	// (loudly, fatally) at bind time in main.
	var srvDone <-chan error
	var actionTokenStore *agentactions.Store
	{
		// Secure-by-default, regardless of bind address (#48): if no token is
		// set and the user hasn't explicitly opted out via
		// server.allow_unauthenticated, auto-generate an ephemeral token and
		// install the bearer middleware. Bind address is NOT a signal here —
		// a loopback bind behind a tunnel/reverse proxy is exactly as
		// internet-exposed as a non-loopback bind, and the daemon can't tell
		// the difference from inside the process. Regenerated on every
		// restart unless the user pins one via env var.
		// tokenGenerated is PROCESS-scoped, not per-generation: a reload
		// finds the token this process generated still in the environment
		// and must keep treating it as generated, or announceDashboardToken
		// would delete <logs-dir>/api-token while that token stays live
		// (M0-close G4). See ensureAPIToken.
		tokenGenerated, freshlyGenerated, err := ensureAPIToken(cfg.Server.AllowUnauthenticatedLAN)
		if err != nil {
			return err
		}
		if freshlyGenerated {
			slog.Info("server: auto-generated ephemeral API token",
				"host", cfg.Server.Host,
				"hint", "set ITERVOX_API_TOKEN in .itervox/.env to pin a stable token, or set server.allow_unauthenticated: true to opt out")
		} else if cfg.Server.AllowUnauthenticatedLAN && os.Getenv("ITERVOX_API_TOKEN") == "" {
			slog.Warn("server: starting with no authentication (server.allow_unauthenticated: true) — anyone who can reach this bind address, including through a tunnel or reverse proxy, has full API access as admin; stored viewer/operator tokens (.itervox/tokens.json) are not consulted",
				"host", cfg.Server.Host)
		}
		// When a token is set (user-provided OR auto-generated above), tell the
		// operator how to reach the dashboard. The tokenised URL (AuthGate
		// captures ?token= on first load, persists it in sessionStorage, and
		// strips it via history.replaceState) goes to stderr ONLY when stderr
		// is a terminal or ITERVOX_PRINT_TOKEN=1, and never with
		// --no-print-token — under systemd/containers stderr is a log sink
		// (journald, CloudWatch, …), and anyone who can read it AND reach the
		// bind address would hold a valid bearer token (CORE-012). Headless,
		// an auto-generated token is discoverable at <logs-dir>/api-token
		// (0600); the log line carries only its path and a fingerprint.
		if tok := os.Getenv("ITERVOX_API_TOKEN"); tok != "" {
			announceDashboardToken(stderrOnly, slog.Default(), dashboardTokenAnnounce{
				Addr:        actualAddr,
				Token:       tok,
				Generated:   tokenGenerated,
				LogsDir:     filepath.Dir(logFile),
				NoPrintFlag: noPrintToken || headlessFlag, // #120
				PrintEnv:    os.Getenv(printTokenEnv),
				StderrIsTTY: term.IsTerminal(os.Stderr.Fd()),
				Supervised:  supervisorTokenActive,
			})
		}
		writeDaemonRegistryEntry(newDaemonRecord(workflowPath, actualAddr, filepath.Dir(logFile), cfg.Workspace.Root, os.Getenv("ITERVOX_API_TOKEN"), tokenGenerated, supervisorTokenActive))
		// Persist the bound URL for Vite's dev proxy and for `itervox doctor`.
		// Written LAST, after the token file and the registry record: a
		// process scan (`status --all`) that finds this pid with a port but
		// no record reports a pre-registry daemon with an unknown token and
		// no token_file, which made the desktop's "Add remote" ask for a
		// token that was about to be readable.
		dashboardURL := "http://" + actualAddr + "/"
		if err := writeDashboardURLFile(workflowPath, dashboardURL); err != nil {
			slog.Warn("itervox: failed to write dashboard URL file", "error", err)
		}
	}
	if actualAddr != "" {
		actionTokenStore = agentactions.NewStore()
		orch.SetAgentActionBaseURL(agentActionBaseURL(actualAddr))
		orch.SetAgentActionTokens(actionTokenStore)
		// v0.2.0 audit P1-3 — periodic janitor for expired action grants.
		// Validate() opportunistically deletes tokens it sees, but most
		// grants are issued to workers that never call the action endpoint
		// (create_issue is rare), so the map would otherwise grow forever
		// on a long-running daemon. 15-minute cadence is conservative
		// relative to the 1-hour default TTL — any expired entry is gone
		// within one cleanup interval after expiry. Goroutine self-exits
		// on ctx cancel; one trailing Cleanup pass on shutdown drains
		// what the final tick missed.
		actionStoreCleanupTicker := time.NewTicker(15 * time.Minute)
		go func() {
			defer failFastOnPanic("action-token-cleanup")
			defer actionStoreCleanupTicker.Stop()
			for {
				select {
				case <-ctx.Done():
					actionTokenStore.Cleanup(time.Now())
					return
				case t := <-actionStoreCleanupTicker.C:
					if removed := actionTokenStore.Cleanup(t); removed > 0 {
						slog.Debug("agentactions: expired grants pruned", "removed", removed)
					}
				}
			}
		}()
	}

	// Post-startup logging: stderr + the log file, both behind the
	// RedactingHandler (T-29 / F-NEW-A). The terminal UI that used to take
	// stderr over is gone (#240), so stderr never goes dark.
	slog.SetDefault(slog.New(postStartupHandler(fileWriter, logLevel, logFormat, stderrOnly.Handler())))

	if err := ensureItervoxGitignore(filepath.Join(filepath.Dir(workflowPath), ".itervox")); err != nil {
		slog.Warn("heartbeat: gitignore update failed", "error", err)
	}
	if err := refreshItervoxBinSymlink(filepath.Dir(workflowPath)); err != nil {
		slog.Warn("itervox: bin symlink refresh failed", "error", err)
	}
	heartbeatDashboardURL := ""
	if actualAddr != "" {
		heartbeatDashboardURL = fmt.Sprintf("http://%s/", actualAddr)
	}
	heartbeat := newHeartbeatWriter(heartbeatPath(workflowPath), heartbeatOptions{
		WorkflowPath:  workflowPath,
		SchemaVersion: cfg.SchemaVersion,
		DashboardURL:  heartbeatDashboardURL,
		LastCrash:     bootCrash,
	}, snap, heartbeatMinInterval)
	heartbeat.syncProbe = newSyncStatusSource(cfg, tr, ob, orch).fingerprint // #117
	if err := heartbeat.WriteNow(time.Now().UTC()); err != nil {
		slog.Warn("heartbeat: startup write failed", "path", heartbeat.path, "error", err)
	}
	orch.OnStateChange = heartbeat.Request
	go func() {
		defer failFastOnPanic("heartbeat")
		heartbeat.Run(ctx)
	}()

	// Start serving on the already-bound listener.
	//
	// #173: the PR-event watcher (poll of the open managed PRs, plus the
	// webhook receiver when pr_events.webhook_secret is set).
	// #238: the same GitHub client (and token source) serves change review.
	githubPRs := &prwatch.Client{Token: prEventsTokenSource(cfg)}
	prEventWebhooks := startPREvents(ctx, cfg, tr, orch, githubPRs)
	// #52 deferral — startDepsAutoAnalyze (below) is wired inside this
	// `srvListener != nil` block purely because that's where depsSvc,
	// adapter, and the other server-only wiring already live, not because
	// auto-analysis has any actual dependency on the HTTP server being up.
	// srvListener is always non-nil on every code path today, so the
	// scheduler always starts — but a future headless mode (no dashboard/API
	// listener) would silently disable auto-analysis as a side effect of
	// this placement. Hoisting it out is deliberately NOT done here (v0.2.0
	// scope); this comment exists so the coupling is visible instead of
	// silently assumed.
	if srvListener != nil {
		// CORE-043: anchors /ready's startup grace for this generation.
		generationStartedAt := time.Now()
		fetchIssue := func(ctx context.Context, identifier string) (*server.TrackerIssue, error) {
			issue, err := tr.FetchIssueByIdentifier(ctx, identifier)
			if err != nil {
				return nil, err
			}
			if issue == nil {
				return nil, nil
			}
			snap := orch.Snapshot()
			ti := app.EnrichIssue(*issue, snap, time.Now(), cfg)
			ti.StatusChanges = statusChangeRows(snap.IssueStatusHistory[issue.Identifier])
			ti.Review = reviewRow(snap, issue.Identifier)                // #135
			app.ApplyPlaybook(&ti, *issue, snap, orch.PlaybookChooser()) // #218
			ti.Task = issueTaskRow(orch, issue.Identifier)               // #251
			// Cost and outcome visibility: the issue's runs and PR outcome.
			ti.Outcome = server.IssueOutcome(historyRows(orch.RunHistory(), orch.PROutcomes()), issue.Identifier)
			return &ti, nil
		}

		var pm server.ProjectManager
		if tpm, ok := tr.(tracker.ProjectManager); ok {
			pm = &linearProjectManager{pm: tpm, workflowPath: workflowPath, settingsGen: settingsGen}
		}

		// logFile is rotatingFile.Filename, i.e. filepath.Join(resolvedLogsDir,
		// "itervox.log") — so its directory IS the resolved logs dir, with
		// --logs-dir already applied. Deriving it here rather than widening
		// run's signature keeps the one place that resolves the path (main)
		// authoritative (issue #65).
		adapterLogsDir := ""
		if logFile != "" {
			adapterLogsDir = filepath.Dir(logFile)
		}
		adapter := &orchestratorAdapter{
			orch:         orch,
			logBuf:       logBuf,
			cfg:          cfg,
			tr:           tr,
			workflowPath: workflowPath,
			settingsGen:  settingsGen,
			logsDir:      adapterLogsDir,
			ob:           ob,
			// CORE-120: gate new operator writes on the switch, not on ob.
			outboxEnabled: cfg.Tracker.Outbox,
		}
		adapter.initSkillsCache()
		// analyzer-autonomy Task 4 — periodic unattended dependency analysis.
		// depsSvc satisfies depsAutoAnalyzeEnqueuer; a second SidecarCache
		// instance is created here (mtime-cached, so a second instance is
		// cheap) rather than reusing buildSnapFunc's — that cache is private
		// to buildSnapFunc's closure and not returned/exported.
		// wave-2 polish Task 4 / #52 — resolveProfile used to read
		// DepsAnalyzerProfileCfg() and AgentProfileCfg(name) as two separate
		// cfgMu critical sections, which could observe a torn read across a
		// concurrent profile change (self-heals next tick, but produces a
		// spurious "no profile configured" warning in the interim). Now a
		// single atomic accessor.
		startDepsAutoAnalyze(ctx, depsSvc, func() (string, bool) {
			name, p, ok := orch.ResolveDepsAnalyzerProfileCfg()
			return name, ok && config.ProfileEnabled(p)
		}, snap, depsanalysis.NewSidecarCache(depsanalysis.SidecarPath(filepath.Dir(workflowPath))), cfg,
			orch.DepsAnalysisModeCfg,
			func() []string {
				active, _, _ := orch.TrackerStatesCfg()
				return active
			})
		// CORE-045 — opt-in Prometheus endpoint, behind the bearer token.
		var metricsHandler http.Handler
		if cfg.Server.Metrics.Enabled {
			metricsHandler = newMetricsHandler(orch, ob, cfg.Tracker.Kind, runMon.mon)
		}
		srv := server.New(server.Config{
			Snapshot:         snap,
			RefreshChan:      refreshChan,
			LogFile:          logFile,
			Client:           adapter,
			FetchIssue:       fetchIssue,
			ProjectManager:   pm,
			ScopeManager:     newScopeManager(tr, workflowPath, settingsGen), // #182
			APIToken:         os.Getenv("ITERVOX_API_TOKEN"),
			StartedAt:        processStartedAt.Format(time.RFC3339), // as the registry record says
			Tokens:           openTokenStore(ctx, workflowPath),     // #214: viewer/operator/admin tokens
			ActionTokenStore: actionTokenStore,
			SkillsClient:     adapter,
			Rules:            &rulesAdapter{cfg: cfg, orch: orch}, // #157
			Memory:           newMemoryAdapter(cfg, orch),         // #202, #203
			SettingsLayers:   adapter,                             // #158
			DepsAnalyzer:     depsSvc,
			Plans:            planSvc,
			// The research agent action: read-only, off the event loop.
			Research: newResearchAdapter(cfg, orch, tr, planSvc.store),
			// #204: the guardrail endpoints of agent shims and hooks.
			Guardrails: wireGuardrails(cfg, orch, sessTmux, actionTokenStore, actualAddr),
			// gaps_11 G-3 — merge_pr policy is read-only after startup, so it
			// is passed by value rather than via cfgMu-guarded accessors.
			MergeStrategy:       cfg.Agent.MergeStrategy,
			MergeBlockLabels:    cfg.Agent.MergeBlockLabels,
			AllowUncheckedMerge: cfg.Agent.AllowUncheckedMerge,
			MergePR:             cfg.Agent.MergePR,
			// CORE-162 — DNS-rebinding Host guard inputs (unauthenticated
			// mode only); read-only after startup.
			BindHost:     cfg.Server.Host,
			AllowedHosts: cfg.Server.AllowedHosts,
			// #231: the CORS allow-list (server.allowed_origins).
			AllowedOrigins: cfg.Server.AllowedOrigins,
			// CORE-043 — /api/v1/ready: event-loop atomics + the tracker
			// rate-limit gate + the reload loop's config status. No cfgMu,
			// no snapshot build.
			Readiness: func() server.ReadinessSignals {
				return readinessSignals(orch.Readiness(), generationStartedAt, cfg.Tracker.Kind, loadConfigInvalid())
			},
			Metrics: metricsHandler,
			// CORE-048 — web client error reports feed the RecentFailures
			// ring through the non-blocking RecordFailure (CORE-046).
			ReportClientError: clientErrorReporter(orch),
			Webhooks:          webhooks,        // #131: signed tracker deliveries
			PREventWebhooks:   prEventWebhooks, // #173: signed GitHub PR-event deliveries
			// #178: the Sessions panel API.
			Sessions:        sessionsClient{orch: orch, liveSteering: cfg.Agent.LiveSteering, tmux: sessTmux},
			RepoReadiness:   repoReadinessProvider(workflowPath),                                          // #200: the doctor checks, off the event loop
			RepoEvals:       repoEvalsProvider(workflowPath),                                              // #201: persisted eval reports, read-only
			RepoHotspots:    repoHotspotsProvider(orch, cfg, workflowPath),                                // #201: background job, off the event loop
			Version:         version,                                                                      // #212: GET /api/v1/summary
			Dispatch:        dispatchAdapter{orch: orch},                                                  // #213: the feed and the dispatch pause
			Changes:         changesAdapter{orch: orch, mon: runMon.mon},                                  // #215: run context and worktree diff, off the event loop
			Activity:        runMon.mon,                                                                   // system visibility: the activity audit
			ChangeReview:    changeReviewAdapter{orch: orch, tr: tr, moveState: adapter.UpdateIssueState}, // #238: line comments, PR reviews, the diff's PR source
			GitHubPRs:       githubPRs,                                                                    // #238: the PR-event watcher's GitHub client
			Playbooks:       playbooksAdapter{orch: orch},                                                 // #218: playbooks, decision logs, verify-skill issue
			Knowledge:       newKnowledgeAdapter(orch, cfg, tr),                                           // the project brief: files + refresh requests
			Related:         relatedAdapter{work: orch.RelatedWork},                                       // related work: the index's items, off the event loop
			Attestations:    attestationsAdapter{orch: orch},                                              // signed checks: records + verified, off the event loop
			Evidence:        evidenceAdapter{orch: orch},                                                  // the per-issue evidence report, off the event loop
			Tasks:           newTasksAdapter(orch, workflowPath, planSvc, cfg.Agent.NewTaskPlanFirst),     // #251: New task and task templates; Create and plan
			Attachments:     attachStore,                                                                  // files attached to tasks and plan rounds
			SteeringPhrases: cfg.Sessions.SteeringPhrases,                                                 // #218
		})
		adapter.notify = srv.Notify
		bindDepsNotify(srv.Notify)
		if err := srv.Validate(); err != nil {
			return fmt.Errorf("server configuration error: %w", err)
		}
		orch.OnStateChange = func() {
			srv.Notify()
			heartbeat.Request()
		}
		runMon.bindNotify(srv.Notify)
		srvDone = serveOnListener(ctx, srvListener, actualAddr, srv, srv.Shutdown)
	}

	// Forward web dashboard refresh signals to the orchestrator for an immediate re-poll.
	go func() {
		defer failFastOnPanic("refresh-forwarder")
		for {
			select {
			case <-ctx.Done():
				return
			case <-refreshChan:
				slog.Debug("manual refresh requested")
				orch.Refresh()
			}
		}
	}()

	startAutomations(ctx, cfg, tr, orch)
	// #133: a local issue file edit polls at once.
	startLocalIssueWatch(ctx, tr, orch.Refresh)
	commentCommandsDone := startCommentCommands(ctx, cfg, workflowPath, commentCommandsTracker(trackerBehindTasks(tr)), orch) // #84
	localSyncDone := startLocalSync(ctx, tr, orch.Refresh)                                                                    // #118: local issue files <-> tracker.sync

	// outbox Task 3 — the flusher is the outbox's ONLY delivery path: it
	// calls the raw tracker (tr), never orch.writeSink(). Gated by the same
	// cfg.Tracker.Outbox check as the SetWriteSink/SetOutbox wiring above —
	// with the kill switch off nothing new is enqueued into ob (the
	// orchestrator kept its direct sink, and PostOperatorComment gates on
	// adapter.outboxEnabled rather than on ob being non-nil), so skipping the
	// goroutine keeps "outbox off" free of any extra background goroutine.
	// Entries left over from an earlier outbox-on run stay visible in the
	// snapshot and can be retried or dropped, but are not delivered until the
	// switch is turned back on.
	// flusherDone closes once the flusher goroutine and every absent-reconcile
	// child it spawned have returned. run() must join it before returning —
	// they write .itervox/outbox.json, and main()'s reload loop opens a second
	// handle on the same path.
	flusherDone := make(chan struct{})
	close(flusherDone)
	if cfg.Tracker.Outbox {
		flusherDone = make(chan struct{})
		go func() {
			defer close(flusherDone)
			defer failFastOnPanic("outbox-flusher-join")
			<-startOutboxFlusher(ctx, ob, tr, orch, cfg.Tracker.Kind)
		}()
	}

	// CORE-046: hand the previous generation's RecentFailures to this one,
	// and hand this one's on once its loop has exited (joinRun waits for it).
	// M6-close V3: the operator's failure acks ride with the ring they refer to.
	carriedFailures, carriedAcks := failureCarry.take()
	orch.SeedRecentFailures(carriedFailures)
	orch.SeedFailureAcks(carriedAcks)
	orchDone := make(chan error, 1)
	go func() { orchDone <- orch.Run(ctx) }()
	// CORE-057: relay main's drain request to the event loop and its
	// Drained() back to main.
	go func() {
		defer failFastOnPanic("drain-forwarder")
		dc.forwardDrain(ctx, orch)
	}()

	runErr := joinRun(orchDone, srvDone, srvListener, flusherDone, logBuf)
	<-commentCommandsDone
	<-localSyncDone
	final := orch.Snapshot()
	carryRunState(final) // RecentFailures + acks (CORE-046), tmux sessions (#178)
	return runErr
}

// buildSnapFunc (the StateSnapshot wiring that used to live here) moved to
// snapshot_build.go — outbox Task 4 size-budget extraction.

// deduplicateStates concatenates backlog, active, terminal states and the
// completion state (if non-empty), removing duplicates while preserving order.
func deduplicateStates(backlog, active, terminal []string, completion string) []string {
	base := append(append(append([]string{}, backlog...), active...), terminal...)
	if completion != "" {
		base = append(base, completion)
	}
	seen := make(map[string]bool, len(base))
	out := make([]string, 0, len(base))
	for _, s := range base {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

type commandResolverRunner struct {
	inner   agent.Runner
	resolve func(string) string
}

func (r commandResolverRunner) RunTurn(
	ctx context.Context,
	log agent.Logger,
	onProgress func(agent.TurnResult),
	sessionID *string,
	prompt, workspacePath, command, workerHost, logDir string,
	readTimeoutMs, turnTimeoutMs int,
	permissionMode agent.PermissionMode,
) (agent.TurnResult, error) {
	resolver := r.resolve
	if resolver == nil {
		resolver = resolveAgentCommand
	}
	if workerHost == "" {
		command = resolveCommandLine(command, resolver)
	}
	return r.inner.RunTurn(ctx, log, onProgress, sessionID, prompt, workspacePath, command, workerHost, logDir, readTimeoutMs, turnTimeoutMs, permissionMode)
}

func resolveCommandLine(command string, resolver func(string) string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return ""
	}
	tokenStart, tokenEnd, ok := resolveCommandTokenSpan(command)
	if !ok {
		return command
	}
	token := command[tokenStart:tokenEnd]
	resolved := resolver(token)
	if resolved == token {
		return command
	}
	return command[:tokenStart] + resolved + command[tokenEnd:]
}

func resolveCommandTokenSpan(command string) (int, int, bool) {
	searchFrom := 0
	firstToken := true
	for {
		start, end, ok := nextShellTokenSpan(command, searchFrom)
		if !ok {
			return 0, 0, false
		}
		token := command[start:end]
		if firstToken && strings.HasPrefix(token, "@@itervox-backend=") {
			firstToken = false
			searchFrom = end
			continue
		}
		firstToken = false
		if isShellEnvAssignmentToken(token) {
			searchFrom = end
			continue
		}
		return start, end, true
	}
}

func nextShellTokenSpan(command string, searchFrom int) (int, int, bool) {
	start := searchFrom
	for start < len(command) {
		if !unicode.IsSpace(rune(command[start])) {
			break
		}
		start++
	}
	if start >= len(command) {
		return 0, 0, false
	}

	end := start
	var quote byte
	for end < len(command) {
		ch := command[end]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
				end++
				continue
			}
			if ch == '\\' && quote == '"' && end+1 < len(command) {
				end += 2
				continue
			}
			end++
		case ch == '\'' || ch == '"':
			quote = ch
			end++
		case ch == '\\' && end+1 < len(command):
			end += 2
		case unicode.IsSpace(rune(ch)):
			return start, end, true
		default:
			end++
		}
	}
	return start, end, true
}

func isShellEnvAssignmentToken(token string) bool {
	key, _, ok := strings.Cut(token, "=")
	if !ok || key == "" {
		return false
	}
	for i, ch := range key {
		if i == 0 {
			if ch != '_' && !unicode.IsLetter(ch) {
				return false
			}
			continue
		}
		if ch != '_' && !unicode.IsLetter(ch) && !unicode.IsDigit(ch) {
			return false
		}
	}
	return true
}

// resolveAgentCommand resolves a bare command name (e.g. "claude") to its full
// absolute path using the user's interactive login shell, which sources .zshrc
// and therefore picks up PATH additions from nvm, volta, homebrew, etc.
// If the command is already absolute, or resolution fails, the original value
// is returned unchanged.
func resolveAgentCommand(command string) string {
	if filepath.IsAbs(command) {
		return command
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "bash"
	}
	// -ilc: interactive (-i, sources .zshrc) + login (-l, sources .zprofile) + command (-c)
	out, err := exec.Command(shell, "-ilc", "command -v "+command).Output()
	if err != nil {
		slog.Warn("agent command resolution failed — using bare name; set agent.command to the full path if it fails",
			"command", command, "shell", shell, "error", err)
		return command
	}
	// Interactive shells may print init messages. Scan every line for either:
	//   /absolute/path             (binary on PATH)
	//   alias name=/abs/path       (bash-style alias — Claude Code installs this way)
	//   alias name='/abs/path'
	//   name: aliased to /abs/path (zsh-style alias — `command -v` output on zsh)
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		l := strings.TrimSpace(line)
		if filepath.IsAbs(l) {
			slog.Info("agent command resolved", "command", l)
			return l
		}
		// bash: alias foo=/path  or  alias foo='/path'  or  alias foo="/path"
		if strings.HasPrefix(l, "alias ") {
			if _, val, ok := strings.Cut(l, "="); ok {
				val = strings.Trim(val, `'"`)
				if filepath.IsAbs(val) {
					slog.Info("agent command resolved from alias", "command", val)
					return val
				}
			}
		}
		// zsh: "claude: aliased to /Users/x/.claude/local/claude"
		if strings.Contains(l, ": aliased to ") {
			if _, val, ok := strings.Cut(l, ": aliased to "); ok {
				val = strings.Trim(strings.TrimSpace(val), `'"`)
				if filepath.IsAbs(val) {
					slog.Info("agent command resolved from zsh alias", "command", val)
					return val
				}
			}
		}
	}
	slog.Warn("could not resolve agent command; using bare name — set agent.command to the full path if this fails",
		"command", command, "shell_output", strings.TrimSpace(string(out)))
	return command
}

// linearProjectManager adapts tracker.ProjectManager to server.ProjectManager,
// converting domain.Project → server.Project and persisting filter changes to WORKFLOW.md.
type linearProjectManager struct {
	pm           tracker.ProjectManager
	workflowPath string
	// settingsGen is the run generation this manager was built for; saves
	// from a superseded generation are refused (M1-close fence, CORE-160).
	settingsGen uint64
}

// FetchProjects implements server.ProjectManager.
func (m *linearProjectManager) FetchProjects(ctx context.Context) ([]server.Project, error) {
	projects, err := m.pm.FetchProjects(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]server.Project, len(projects))
	for i, p := range projects {
		result[i] = server.Project{ID: p.ID, Name: p.Name, Slug: p.Slug}
	}
	return result, nil
}

// GetProjectFilter implements server.ProjectManager.
func (m *linearProjectManager) GetProjectFilter() []string { return m.pm.GetProjectFilter() }

// buildTracker constructs the correct tracker adapter from config.
func buildTracker(cfg *config.Config) (tracker.Tracker, error) {
	switch cfg.Tracker.Kind {
	case "linear":
		return linear.NewClient(linear.ClientConfig{
			APIKey:         cfg.Tracker.APIKey,
			ProjectSlug:    cfg.Tracker.ProjectSlug,
			Assignee:       strings.TrimSpace(cfg.Tracker.Assignee), // #182: project AND assignee AND labels
			Team:           strings.TrimSpace(cfg.Tracker.Team),
			Labels:         cfg.Tracker.Labels,
			Filter:         cfg.Tracker.Filter, // #198
			WorkingState:   cfg.Tracker.WorkingState,
			ActiveStates:   cfg.Tracker.ActiveStates,
			TerminalStates: cfg.Tracker.TerminalStates,
			Endpoint:       cfg.Tracker.Endpoint,
		}), nil
	case "github":
		return github.NewClient(github.ClientConfig{
			APIKey:         cfg.Tracker.APIKey,
			ProjectSlug:    cfg.Tracker.ProjectSlug,
			ActiveStates:   cfg.Tracker.ActiveStates,
			TerminalStates: cfg.Tracker.TerminalStates,
			BacklogStates:  cfg.Tracker.BacklogStates,
			// Read once at startup; the client is rebuilt on a WORKFLOW.md
			// reload.
			CompletionState: cfg.Tracker.CompletionState,
			Endpoint:        cfg.Tracker.Endpoint,
			Filter:          cfg.Tracker.Filter, // #198
			WorkingState:    cfg.Tracker.WorkingState,
		}), nil
	case "local":
		// #85: one Markdown file per issue under .itervox/issues/; the
		// project_slug, when set, is the identifier prefix (default ITX).
		return local.New(local.Config{
			Dir:            config.LocalIssuesDir(cfg),
			Prefix:         cfg.Tracker.ProjectSlug,
			ActiveStates:   cfg.Tracker.ActiveStates,
			TerminalStates: cfg.Tracker.TerminalStates,
		}), nil
	case "memory":
		issues := tracker.GenerateDemoIssues(10)
		return tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), nil
	default:
		return nil, fmt.Errorf("unknown tracker kind %q (supported: linear, github, local, memory)", cfg.Tracker.Kind)
	}
}

// runClear removes workspace directories for one or more issues, or all workspaces
// under workspace.root when no identifiers are given.
//
// Usage:
//
//	itervox clear [--workflow WORKFLOW.md] [identifier ...]
//
// With no identifiers, all subdirectories under workspace.root are removed.
// With identifiers, only those specific workspace directories are removed.
func runClear(args []string) {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	workflowPath := fs.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md (to read workspace.root)")
	_ = fs.Parse(args)
	identifiers := fs.Args()

	cfg, err := config.Load(*workflowPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "itervox clear: load config %s: %v\n", *workflowPath, err)
		fatalExit(1)
	}

	root := cfg.Workspace.Root

	// T-43 (05.G-12): refuse to delete from a workspace.root that resolves to
	// a system or user-home directory. A misconfigured WORKFLOW.md (e.g.
	// `workspace.root: /` or `workspace.root: ~`) would otherwise let
	// `itervox clear` recursively remove everything in the user's home dir.
	// Belt-and-suspenders: the WORKFLOW.md schema doesn't currently validate
	// this either.
	if reason := unsafeWorkspaceRoot(root); reason != "" {
		fmt.Fprintf(os.Stderr, "itervox clear: refusing to clear %q (%s) — set workspace.root to a project-specific path\n", root, reason)
		fatalExit(1)
	}

	if len(identifiers) == 0 {
		// Remove all entries under workspace.root.
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Printf("itervox clear: workspace root %s does not exist — nothing to clear\n", root)
				return
			}
			fmt.Fprintf(os.Stderr, "itervox clear: read dir %s: %v\n", root, err)
			fatalExit(1)
		}
		removed := 0
		for _, e := range entries {
			path := filepath.Join(root, e.Name())
			if err := os.RemoveAll(path); err != nil {
				fmt.Fprintf(os.Stderr, "itervox clear: remove %s: %v\n", path, err)
			} else {
				fmt.Printf("  removed %s\n", path)
				removed++
			}
		}
		fmt.Printf("itervox clear: removed %d workspace(s) from %s\n", removed, root)
		return
	}

	// Remove only the specified identifiers; any that could not be cleared
	// fail the command, so a script sees the workspace was left in place.
	if failed := clearIdentifiers(workspace.NewManager(cfg), identifiers, os.Stdout, os.Stderr); failed > 0 {
		fatalExit(1)
	}
}

// clearIdentifiers removes each identifier's workspace where the manager
// finds it: in worktree mode its worktree (an earlier version's folder
// named after the identifier included, #400), else its directory. It
// returns how many identifiers could not be cleared (a lookup or a removal
// that failed); one not found is not a failure.
func clearIdentifiers(wm *workspace.Manager, identifiers []string, stdout, stderr io.Writer) int {
	failed := 0
	for _, id := range identifiers {
		path, err := wm.WorkspaceDir(id)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "itervox clear: %s: %v\n", id, err)
			failed++
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			_, _ = fmt.Fprintf(stdout, "  skip %s (not found)\n", path)
			continue
		}
		if err := wm.RemoveWorkspace(context.Background(), id, ""); err != nil {
			_, _ = fmt.Fprintf(stderr, "itervox clear: remove %s: %v\n", path, err)
			failed++
		} else {
			_, _ = fmt.Fprintf(stdout, "  removed %s\n", path)
		}
	}
	return failed
}

func runAction(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "itervox action: expected subcommand: comment | create-issue | move-state | provide-input | suggest-input | memory-search | search-work | read-work")
		fatalExit(1)
	}

	daemonURL := strings.TrimRight(os.Getenv("ITERVOX_DAEMON_URL"), "/")
	token := os.Getenv("ITERVOX_ACTION_TOKEN")
	identifier := os.Getenv("ITERVOX_ISSUE_IDENTIFIER")
	if daemonURL == "" || token == "" || identifier == "" {
		fmt.Fprintln(os.Stderr, "itervox action: missing worker action environment; this command only works inside an active itervox worker")
		fatalExit(2)
	}

	var endpoint string
	var body any
	printResponse := false
	// printUntrusted prints a research answer as untrusted data from other
	// issues, between delimiter tags (printResearchAnswer).
	printUntrusted := false

	switch args[0] {
	case "comment":
		fs := flag.NewFlagSet("action comment", flag.ExitOnError)
		commentBody := fs.String("body", "", "tracker comment body")
		_ = fs.Parse(args[1:])
		if strings.TrimSpace(*commentBody) == "" {
			fmt.Fprintln(os.Stderr, "itervox action comment: --body is required")
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/comment"
		body = map[string]string{"body": *commentBody}
	case "create-issue":
		createBody, err := createIssueActionBody(args[1:], os.Stderr)
		if errors.Is(err, flag.ErrHelp) {
			fatalExit(0)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "itervox action create-issue:", err)
			fatalExit(2)
		}
		if strings.TrimSpace(os.Getenv("ITERVOX_CREATE_ISSUE_STATE")) == "" {
			fmt.Fprintln(os.Stderr, "itervox action create-issue: create_issue_state is not configured for this profile")
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/create-issue"
		body = createBody
	case "move-state":
		fs := flag.NewFlagSet("action move-state", flag.ExitOnError)
		state := fs.String("state", "", "target tracker state")
		_ = fs.Parse(args[1:])
		if strings.TrimSpace(*state) == "" {
			fmt.Fprintln(os.Stderr, "itervox action move-state: --state is required")
			fatalExit(2)
		}
		if allowedState := strings.TrimSpace(os.Getenv("ITERVOX_MOVE_ISSUE_STATE")); allowedState != "" && strings.TrimSpace(*state) != allowedState {
			fmt.Fprintf(os.Stderr, "itervox action move-state: --state must be %q for this automation grant\n", allowedState)
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/move-state"
		body = map[string]string{"state": *state}
	case "provide-input":
		fs := flag.NewFlagSet("action provide-input", flag.ExitOnError)
		message := fs.String("message", "", "input message to resume the blocked run")
		_ = fs.Parse(args[1:])
		if strings.TrimSpace(*message) == "" {
			fmt.Fprintln(os.Stderr, "itervox action provide-input: --message is required")
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/provide-input"
		body = map[string]string{"message": *message}
	case "comment-pr":
		// P0-E Option A: structured-findings sibling of `comment`. Accepts
		// --summary plus optional --findings (path JSON file) and POSTs to
		// /agent-actions/{id}/comment_pr. The handler is handleAgentCommentPR
		// (internal/server/comment_pr.go).
		fs := flag.NewFlagSet("action comment-pr", flag.ExitOnError)
		summary := fs.String("summary", "", "review summary")
		findingsPath := fs.String("findings", "", "path to JSON file containing the findings array")
		_ = fs.Parse(args[1:])
		var findings []map[string]any
		if strings.TrimSpace(*findingsPath) != "" {
			raw, err := os.ReadFile(*findingsPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "itervox action comment-pr: cannot read --findings %s: %v\n", *findingsPath, err)
				fatalExit(2)
			}
			if err := json.Unmarshal(raw, &findings); err != nil {
				fmt.Fprintf(os.Stderr, "itervox action comment-pr: invalid JSON in --findings: %v\n", err)
				fatalExit(2)
			}
		}
		if strings.TrimSpace(*summary) == "" && len(findings) == 0 {
			fmt.Fprintln(os.Stderr, "itervox action comment-pr: --summary or --findings is required")
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/comment_pr"
		payload := map[string]any{}
		if strings.TrimSpace(*summary) != "" {
			payload["summary"] = *summary
		}
		if len(findings) > 0 {
			payload["findings"] = findings
		}
		body = payload
	case "memory-search":
		// Read-only memory search: prints the daemon's JSON answer.
		query, limit, err := memorySearchActionArgs(args[1:], os.Stderr)
		if errors.Is(err, flag.ErrHelp) {
			fatalExit(0)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "itervox action memory-search:", err)
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/memory-search"
		body = map[string]any{"query": query, "limit": limit}
		printResponse = true
	case "suggest-input":
		// A drafted answer for a person to send; it answers nothing.
		b, err := suggestInputActionBody(args[1:], os.Stderr)
		if errors.Is(err, flag.ErrHelp) {
			fatalExit(0)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "itervox action suggest-input:", err)
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/suggest-input"
		body = b
	case "search-work":
		// Read-only research across the project's records (research_action.go).
		query, limit, err := searchWorkActionArgs(args[1:], os.Stderr)
		if errors.Is(err, flag.ErrHelp) {
			fatalExit(0)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "itervox action search-work:", err)
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/search-work"
		body = map[string]any{"query": query, "limit": limit}
		printUntrusted = true
	case "read-work":
		// Read-only: one item search-work found, in full (research_action.go).
		id, err := readWorkActionArgs(args[1:], os.Stderr)
		if errors.Is(err, flag.ErrHelp) {
			fatalExit(0)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "itervox action read-work:", err)
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/read-work"
		body = map[string]any{"id": id}
		printUntrusted = true
	case "merge-pr":
		// P0-C: structured wrapper around the daemon's merge_pr endpoint.
		fs := flag.NewFlagSet("action merge-pr", flag.ExitOnError)
		pr := fs.Int("pr", 0, "GitHub pull request number to merge")
		strategy := fs.String("strategy", "", "merge strategy (squash|rebase|merge); empty = use daemon default")
		_ = fs.Parse(args[1:])
		if *pr <= 0 {
			fmt.Fprintln(os.Stderr, "itervox action merge-pr: --pr is required")
			fatalExit(2)
		}
		endpoint = "/api/v1/agent-actions/" + url.PathEscape(identifier) + "/merge_pr"
		body = map[string]any{"pr": *pr, "strategy": *strategy}
	default:
		fmt.Fprintf(os.Stderr, "itervox action: unknown subcommand %q\n", args[0])
		fatalExit(1)
	}

	resp, err := invokeAgentActionResponse(daemonURL+endpoint, token, body, agentActionTimeout(args[0]))
	if err != nil {
		fmt.Fprintf(os.Stderr, "itervox action: %v\n", err)
		fatalExit(1)
	}
	if printUntrusted {
		printResearchAnswer(os.Stdout, args[0], resp)
		return
	}
	if printResponse {
		fmt.Println(strings.TrimSpace(string(resp)))
		return
	}
	fmt.Println("ok")
}

// memorySearchActionArgs parses `itervox action memory-search` flags:
// --query (required, at most memory.MaxSearchQueryBytes) and --limit
// (1..memory.MaxSearchLimit, default memory.DefaultSearchLimit): the
// server's own bounds.
func memorySearchActionArgs(args []string, stderr io.Writer) (string, int, error) {
	return queryActionArgs("memory-search", "what to look for in Itervox memory", args, stderr,
		memory.MaxSearchQueryBytes, memory.DefaultSearchLimit, memory.MaxSearchLimit)
}

// maxAgentActionResponseBytes bounds the response an action prints.
const maxAgentActionResponseBytes = 1 << 20

// defaultAgentActionTimeout bounds one `itervox action` request.
const defaultAgentActionTimeout = 10 * time.Second

// agentActionTimeout is the client budget for an action subcommand.
// memory-search may first wait up to memory.embeddings.timeout_ms
// (at most config.MaxMemoryEmbeddingsTimeoutMs) for the embeddings server
// before it falls back to BM25, so its budget outlasts that wait by the
// default action budget; otherwise the client would give up before the
// fallback answer arrives. search-work and read-work may read the tracker
// for up to researchTimeout, so theirs outlasts that the same way.
func agentActionTimeout(subcommand string) time.Duration {
	switch subcommand {
	case "memory-search":
		return time.Duration(config.MaxMemoryEmbeddingsTimeoutMs)*time.Millisecond + defaultAgentActionTimeout
	case "search-work", "read-work":
		return researchTimeout + defaultAgentActionTimeout
	}
	return defaultAgentActionTimeout
}

// invokeAgentActionResponse posts an action and returns the response body.
func invokeAgentActionResponse(endpoint, token string, body any, timeout time.Duration) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := strings.TrimSpace(string(bodyBytes))
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("%s: %s", resp.Status, msg)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentActionResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return out, nil
}

func agentActionBaseURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}
