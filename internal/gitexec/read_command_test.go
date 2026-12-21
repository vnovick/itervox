package gitexec

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestReadCommandNeverWritesTheIndex: a work-tree diff and a status through
// ReadCommand leave the index as it was (the same file, the same bytes, no
// lock) when a tracked file's stat changed but not its content, where the
// same diff through Command rewrites it; and a lock someone else holds does
// not stop the read, which leaves the lock in place.
func TestReadCommandNeverWritesTheIndex(t *testing.T) {
	dir := t.TempDir()
	git := func(cmd func(context.Context, string, ...string) *exec.Cmd, args ...string) []byte {
		t.Helper()
		c := cmd(context.Background(), dir, args...)
		c.Env = append(c.Env, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git(Command, "init", "-q", "-b", "main")
	for _, n := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(Command, "add", ".")
	git(Command, "commit", "-q", "-m", "base")
	// A stat-only change, as a build step or a reverted edit leaves it.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "b.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, ".git", "index")
	read := func() (os.FileInfo, []byte) {
		t.Helper()
		fi, err := os.Stat(index)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		return fi, b
	}
	before, beforeBytes := read()

	if out := git(ReadCommand, "diff", "HEAD", "--"); len(out) != 0 {
		t.Fatalf("a stat-only change has no patch: %q", out)
	}
	if out := git(ReadCommand, "status", "--porcelain"); len(out) != 0 {
		t.Fatalf("a stat-only change has no status: %q", out)
	}
	after, afterBytes := read()
	if !os.SameFile(before, after) || !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("ReadCommand rewrote the index")
	}
	if _, err := os.Stat(index + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("ReadCommand left index.lock: %v", err)
	}

	if err := os.WriteFile(index+".lock", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	git(ReadCommand, "diff", "HEAD", "--")
	if _, err := os.Stat(index + ".lock"); err != nil {
		t.Fatalf("a lock someone else holds is left in place: %v", err)
	}
	if err := os.Remove(index + ".lock"); err != nil {
		t.Fatal(err)
	}

	// The control: the same diff through Command refreshes the index, which
	// is what ReadCommand exists to stop.
	git(Command, "diff", "HEAD", "--")
	if _, refreshed := read(); bytes.Equal(beforeBytes, refreshed) {
		t.Fatal("a plain git diff no longer refreshes the index: this test no longer proves anything")
	}
}
