package referee

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vnovick/itervox/internal/procgroup"
)

// Limits for one probe run.
const (
	defaultProbeTimeout = 30 * time.Second
	maxProbeOutput      = 64 << 10 // bytes of output kept per run
	// probeWaitDelay bounds how long a run waits for its output pipe after
	// the tool exited (a child it left running holds the pipe) or after the
	// timeout killed its process group.
	probeWaitDelay = 2 * time.Second
)

// defaultProbeIdle is how long a running probe that has printed something
// may then print nothing before it is taken to be waiting for input (the
// --idle flag): its stdin is an open pipe nobody ever writes to, so a tool
// that asks a question blocks reading it. The probe's process group is then
// killed and the run recorded as waiting_for_input, well before the
// per-probe timeout. The window starts only at the first byte of output: a
// tool that is slow to start (loading, compiling, a cold cache) is not
// waiting for anything yet. One that never prints runs to the timeout.
const defaultProbeIdle = 3 * time.Second

// Exit codes a shell or exec wrapper (env, a #! line through env) uses for
// a program it could not run: 126 found but not executable, 127 not found
// (a missing interpreter such as node, or a missing native binary).
const (
	exitCannotExecute = 126
	exitNotFound      = 127
)

// noOutputPrompt stands for the prompt of a probe that waited for input
// without printing anything.
const noOutputPrompt = "(waiting for input; nothing was printed)"

// probeRun is what one probe did on one install.
type probeRun struct {
	Executable string `json:"executable"` // checkout-relative
	ExitCode   int    `json:"exit_code"`  // -1 when killed (a timeout, or waiting for input)
	TimedOut   bool   `json:"timed_out"`
	// WaitingForInput: the probe was still running and, after printing
	// something, had printed nothing for the idle window, blocked on its
	// stdin (a pipe never written to), so its process group was killed; or
	// it printed nothing at all until the timeout killed it (then TimedOut
	// is set too). Prompt is its last non-empty output line (normalised and
	// redacted), the question it was waiting on, or noOutputPrompt.
	WaitingForInput bool   `json:"waiting_for_input"`
	Prompt          string `json:"prompt"`
	LeftRunning     bool   `json:"left_running"` // it exited but left a process holding its output
	DurationMs      int64  `json:"duration_ms"`
	OutputBytes     int64  `json:"output_bytes"`
	Truncated       bool   `json:"output_truncated"` // only the first 64 KiB were compared

	lines []string // the normalised output
}

// installCandidates are the checkout-relative paths a tool's command is
// looked up at, in order. A tool installed under node_modules runs through
// its package manager's link (node_modules/.bin/<command>); any other
// install root holds the command at bin/<command> or at its top. The
// command is never looked up on PATH: both installs would resolve to the
// same program, and the diff would compare a tool with itself.
func installCandidates(install, command string) []string {
	if strings.HasPrefix(install+"/", "node_modules/") {
		return []string{"node_modules/.bin/" + command}
	}
	return []string{path.Join(install, "bin", command), path.Join(install, command)}
}

// resolveExecutable finds a tool's command in one checkout: an executable
// regular file (a symlink to one is fine) whose target stays inside the
// checkout. It returns the absolute path and the checkout-relative one.
func resolveExecutable(checkout, install, command string) (string, string, error) {
	realCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return "", "", err
	}
	fi, err := os.Stat(filepath.Join(checkout, filepath.FromSlash(install)))
	switch {
	case err != nil && !isMissing(err):
		// A permission or I/O failure is not a missing install.
		return "", "", fmt.Errorf("the install root %s in %s: %w", install, checkout, err)
	case err != nil || !fi.IsDir():
		return "", "", fmt.Errorf("the install root %s is not a directory in %s (install the dependencies there first)", install, checkout)
	}
	candidates := installCandidates(install, command)
	for _, rel := range candidates {
		full := filepath.Join(checkout, filepath.FromSlash(rel))
		fi, err := os.Stat(full)
		if err != nil && !isMissing(err) {
			return "", "", fmt.Errorf("%s in %s: %w", rel, checkout, err)
		}
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			continue
		}
		real, err := filepath.EvalSymlinks(full)
		if err != nil {
			continue
		}
		if r, err := filepath.Rel(realCheckout, real); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return "", "", fmt.Errorf("%s in %s resolves outside the checkout (%s)", rel, checkout, real)
		}
		return full, rel, nil
	}
	return "", "", fmt.Errorf("no executable %s in %s", strings.Join(candidates, " or "), checkout)
}

// isMissing reports whether a stat error means the path is not there: it
// does not exist, or a component of it is a file, not a directory.
func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// probeEnv is the whole environment a probe runs with. Nothing is
// inherited but PATH: HOME and the XDG and temp directories point into a
// fresh empty directory (no saved login, config or cache of the runner's
// user is visible), the locale and terminal are fixed, colour is off, and
// every variable the adapter treats as deploy-target is dropped even from
// this list. Credentials the runner holds (tokens, cloud keys, deploy
// keys) are therefore never passed.
func probeEnv(home, exeDir string, deployVar func(string) bool) []string {
	pathVar := os.Getenv("PATH")
	if pathVar == "" {
		pathVar = "/usr/bin:/bin"
	}
	vars := [][2]string{
		{"PATH", exeDir + string(os.PathListSeparator) + pathVar},
		{"HOME", home},
		{"XDG_CONFIG_HOME", filepath.Join(home, ".config")},
		{"XDG_CACHE_HOME", filepath.Join(home, ".cache")},
		{"XDG_DATA_HOME", filepath.Join(home, ".local", "share")},
		{"XDG_STATE_HOME", filepath.Join(home, ".local", "state")},
		{"TMPDIR", filepath.Join(home, "tmp")},
		{"LANG", "C"},
		{"LC_ALL", "C"},
		{"TERM", "dumb"},
		{"NO_COLOR", "1"},
	}
	out := make([]string, 0, len(vars))
	for _, kv := range vars {
		if !deployVar(kv[0]) {
			out = append(out, kv[0]+"="+kv[1])
		}
	}
	return out
}

// envNames is the variable names of an environment list.
func envNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	return names
}

// runProbe runs argv (argv[0] is the tool's command, exe its resolved
// path) in checkout. Its stdin is an open pipe that itervox never writes
// to and closes only after the probe exited or was killed: a prompt is
// neither answered nor given end of input, so a tool that asks a question
// is seen waiting for the answer. A probe that is still running and has
// printed something and then nothing for idle is taken to be waiting for
// input: its process group is killed and the run marked WaitingForInput.
// The timeout bounds a probe that keeps printing, and one that never
// prints (then marked both TimedOut and WaitingForInput). An error is a run
// that could not happen at all: it never started, ctx ended, or the
// program could not be executed (exit 126 or 127, so a missing interpreter
// or native binary is never compared as if it were the tool's behaviour).
//
// The output is normalised with paths (the checkout's) plus the run's own
// HOME as placeholders.
func runProbe(ctx context.Context, checkout, exe string, argv []string, timeout, idle time.Duration, deployVar func(string) bool, paths []pathPlaceholder) (probeRun, error) {
	home, err := os.MkdirTemp("", "referee-diff-home-")
	if err != nil {
		return probeRun{}, err
	}
	defer func() { _ = os.RemoveAll(home) }()
	paths = append(withRealPath(home, "<home>"), paths...)
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0o700); err != nil {
		return probeRun{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Dir = checkout
	// The write end is held, never written to, and closed only once the
	// probe is gone (os/exec also closes it after Wait).
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return probeRun{}, fmt.Errorf("stdin pipe for %s: %w", strings.Join(argv, " "), err)
	}
	defer func() { _ = stdin.Close() }()
	watch := &idleKill{kill: procgroup.Kill}
	out := &cappedOutput{max: maxProbeOutput, onWrite: watch.reset}
	// One pipe for both streams, so their interleaving is the order the
	// tool wrote them in. itervox reads it itself rather than through
	// os/exec's copy goroutines: Wait then returns when the tool exits,
	// whatever still holds the pipe, so the exit, the timeout and a
	// process left running are each seen for what they are.
	pr, pw, err := os.Pipe()
	if err != nil {
		return probeRun{}, fmt.Errorf("output pipe for %s: %w", strings.Join(argv, " "), err)
	}
	defer func() { _ = pr.Close() }()
	cmd.Stdout = pw
	cmd.Stderr = pw
	cmd.Env = probeEnv(home, filepath.Dir(exe), deployVar)
	procgroup.Configure(cmd, probeWaitDelay)

	start := time.Now()
	err = procgroup.Start(cmd)
	// The child holds its own copy of the write end; ours must go, or the
	// pipe never reaches end of file.
	_ = pw.Close()
	if err != nil {
		return probeRun{}, fmt.Errorf("start %s: %w", strings.Join(argv, " "), err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(out, pr)
	}()
	watch.arm(cmd.Process.Pid, idle)
	_ = cmd.Wait()
	// The tool has exited (or was killed): the idle window watches only a
	// running tool, so it can no longer kill what it left behind.
	waited := watch.stop()
	exitCode := cmd.ProcessState.ExitCode()
	// Timed out: killed (no exit status) with the deadline passed and not
	// by the idle window. A tool that exited on its own just before the
	// deadline keeps its exit code and is not a timeout.
	timedOut := exitCode == -1 && !waited && errors.Is(runCtx.Err(), context.DeadlineExceeded)
	// A process the tool started and left behind holds the output pipe
	// open; give it probeWaitDelay to finish, whatever the exit code.
	leftRunning := false
	select {
	case <-drained:
	case <-time.After(probeWaitDelay):
		leftRunning = true
	}
	_ = stdin.Close()
	// Kill whatever is left in the group (a no-op when it is empty), then
	// stop reading: a process that left the group could hold the pipe.
	_ = procgroup.Kill(cmd.Process.Pid)
	select {
	case <-drained:
	case <-time.After(probeWaitDelay):
		// Closing the read end ends the copy (cappedOutput is locked, so
		// reading its result while a copy is still running is safe).
		_ = pr.Close()
		select {
		case <-drained:
		case <-time.After(probeWaitDelay):
		}
	}
	run := probeRun{
		DurationMs:  time.Since(start).Milliseconds(),
		ExitCode:    exitCode,
		LeftRunning: leftRunning,
	}
	if ctx.Err() != nil {
		return probeRun{}, fmt.Errorf("%s: %w", strings.Join(argv, " "), ctx.Err())
	}
	var raw []byte
	raw, run.OutputBytes, run.Truncated = out.result()
	switch {
	case timedOut:
		run.TimedOut, run.LeftRunning = true, false
		// Silent until the timeout: it never printed the first byte that
		// starts the idle window, so the timeout is where it is seen
		// waiting.
		run.WaitingForInput = run.OutputBytes == 0
	case waited && run.ExitCode == -1:
		// Killed by the idle window (not a tool that happened to exit
		// on its own just as the window ran out).
		run.WaitingForInput, run.LeftRunning = true, false
	}
	run.lines = normalizeOutput(raw, paths)
	if !run.TimedOut && !run.WaitingForInput && (run.ExitCode == exitCannotExecute || run.ExitCode == exitNotFound) {
		what := "not found"
		if run.ExitCode == exitCannotExecute {
			what = "not executable"
		}
		msg := fmt.Sprintf("%s could not run (exit %d: a program it needs is %s, such as its interpreter or a native binary its install should have downloaded)",
			strings.Join(argv, " "), run.ExitCode, what)
		if l := lastPromptLine(run.lines); l != noOutputPrompt {
			msg += ": " + l
		}
		return probeRun{}, errors.New(msg)
	}
	if run.WaitingForInput {
		run.Prompt = lastPromptLine(run.lines)
	}
	return run, nil
}

// lastPromptLine is the last non-empty line a probe printed before it was
// seen waiting for input, bounded and redacted, or noOutputPrompt.
func lastPromptLine(lines []string) string {
	if l, ok := lastNonEmpty(lines); ok {
		return redactAll(bounded([]string{l}, 1))[0]
	}
	return noOutputPrompt
}

// lastNonEmpty is the last non-empty line, as normalised (not bounded or
// redacted).
func lastNonEmpty(lines []string) (string, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i], true
		}
	}
	return "", false
}

// idleKill kills a probe's process group once, after printing something, it
// has printed nothing for the idle window. The window starts at the first
// write and restarts at every later one; the timer fires on the runtime's
// timer goroutine and does nothing but the kill.
//
// Every (re)start bumps gen and the callback it schedules carries that gen.
// A callback that has already started cannot be stopped by the next write
// (timer.Stop / Reset report false and the callback goes on to take the
// lock), so it checks its gen under the lock: a write that landed between
// the timer firing and the callback taking the lock has bumped gen, and the
// stale callback does nothing.
type idleKill struct {
	mu      sync.Mutex
	kill    func(pgid int) error
	timer   *time.Timer
	pgid    int
	window  time.Duration
	gen     uint64
	armed   bool // the probe started: pgid and window are set
	wrote   bool // the probe has printed at least one byte
	fired   bool // the window ran out while the probe was running
	stopped bool
}

// arm records the started probe. The window starts now if the probe has
// already printed (a write can come before arm), else at its first write.
func (k *idleKill) arm(pgid int, window time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pgid, k.window, k.armed = pgid, window, true
	if k.wrote {
		k.restartLocked()
	}
}

// reset (re)starts the window: the probe printed something.
func (k *idleKill) reset() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.wrote = true
	if k.armed {
		k.restartLocked()
	}
}

func (k *idleKill) restartLocked() {
	if k.stopped || k.fired {
		return
	}
	k.gen++
	gen := k.gen
	if k.timer != nil {
		k.timer.Stop()
	}
	k.timer = time.AfterFunc(k.window, func() { k.fire(gen) })
}

// fire is the timer's callback for the window started at gen.
func (k *idleKill) fire(gen uint64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped || k.fired || gen != k.gen {
		return
	}
	k.fired = true
	_ = k.kill(k.pgid)
}

// stop ends the watch once the probe is gone and reports whether the idle
// window killed it. A callback already running finishes first (it holds
// the lock), so no kill can follow stop.
func (k *idleKill) stop() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stopped = true
	if k.timer != nil {
		k.timer.Stop()
	}
	return k.fired
}

// withRealPath is p and, when it differs, p with its symlinks resolved
// (macOS temp directories live under /private), both standing for
// placeholder, the longer first so it is replaced first.
func withRealPath(p, placeholder string) []pathPlaceholder {
	out := []pathPlaceholder{{p, placeholder}}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
		out = append(out, pathPlaceholder{real, placeholder})
		if len(real) > len(p) {
			out[0], out[1] = out[1], out[0]
		}
	}
	return out
}

// cappedOutput keeps the first max bytes written to it and counts the rest.
// It never fails a write, so a tool that prints a lot is not blocked.
// Every write, kept or not, calls onWrite (output past the cap still
// shows the probe is not waiting).
type cappedOutput struct {
	mu      sync.Mutex
	max     int
	buf     []byte
	total   int64
	onWrite func()
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.total += int64(len(p))
	if room := c.max - len(c.buf); room > 0 {
		c.buf = append(c.buf, p[:min(room, len(p))]...)
	}
	c.mu.Unlock()
	if c.onWrite != nil && len(p) > 0 {
		c.onWrite()
	}
	return len(p), nil
}

func (c *cappedOutput) result() ([]byte, int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf, c.total, c.total > int64(len(c.buf))
}
