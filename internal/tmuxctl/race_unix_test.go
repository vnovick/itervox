//go:build unix

package tmuxctl

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeTmuxOnPath puts a `tmux` stand-in first on PATH: it logs each call's
// arguments, one line per call, and fails the first `failFirst` calls of
// new-session the way a client reaching a server that is shutting down
// does. Returns the log path.
func fakeTmuxOnPath(t *testing.T, failFirst int) string {
	t.Helper()
	dir := t.TempDir()
	log, count := filepath.Join(dir, "calls.log"), filepath.Join(dir, "new-session.count")
	body := "#!/bin/sh\n" +
		"echo \"$*\" >> '" + log + "'\n" +
		"for a in \"$@\"; do if [ \"$a\" = new-session ]; then\n" +
		"  n=$(cat '" + count + "' 2>/dev/null || echo 0); n=$((n+1)); echo $n > '" + count + "'\n" +
		"  if [ $n -le " + strconv.Itoa(failFirst) + " ]; then echo 'server exited unexpectedly' >&2; exit 1; fi\n" +
		"fi; done\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// New session right after Stop killed the server's last session: the
// first new-session reaches the exiting server ("server exited
// unexpectedly"); NewSession tries again and starts the session instead
// of failing the start.
func TestNewSessionRetriesAServerShuttingDown(t *testing.T) {
	log := fakeTmuxOnPath(t, 2)
	c := Client{Socket: filepath.Join(t.TempDir(), "s")}
	if err := c.NewSession(context.Background(), "itervox-abc123", t.TempDir(), "true"); err != nil {
		t.Fatalf("NewSession = %v, want success on the third attempt", err)
	}
	if got := calls(t, log); len(got) != 3 {
		t.Fatalf("tmux calls = %d (%q), want 3", len(got), got)
	}
}

// A server that keeps exiting is still an error, after a bounded number of
// attempts.
func TestNewSessionGivesUpAfterBoundedAttempts(t *testing.T) {
	log := fakeTmuxOnPath(t, 9)
	c := Client{Socket: filepath.Join(t.TempDir(), "s")}
	if err := c.NewSession(context.Background(), "itervox-abc123", t.TempDir(), "true"); err == nil {
		t.Fatal("NewSession succeeded against a server that never stays up")
	}
	if got := calls(t, log); len(got) != newSessionAttempts {
		t.Fatalf("tmux calls = %d, want %d", len(got), newSessionAttempts)
	}
}

// The project tag is what makes a session adoptable, so it is set last: a
// discovery pass between two set-option calls never sees a session that is
// adoptable but not yet marked guarded.
func TestSetSessionOptionsSetsProjectLast(t *testing.T) {
	log := fakeTmuxOnPath(t, 0)
	c := Client{Socket: filepath.Join(t.TempDir(), "s")}
	err := c.SetSessionOptions(context.Background(), "itervox-abc123", map[string]string{
		OptProject: "/p", OptBackend: "claude", OptProfile: "x", OptCwd: "/c", OptGuarded: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := calls(t, log)
	if len(got) != 5 {
		t.Fatalf("tmux calls = %q, want 5", got)
	}
	if !strings.Contains(got[len(got)-1], OptProject) {
		t.Fatalf("last call = %q, want the %s tag", got[len(got)-1], OptProject)
	}
	for _, c := range got[:len(got)-1] {
		if strings.Contains(c, OptProject) {
			t.Fatalf("%s set before the other tags: %q", OptProject, got)
		}
	}
}
