package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/referee"
)

// TestRefereeRecordUsesLdflagsValues: the signed referee record names the
// version and commit the release build stamps (main.version, main.commit).
func TestRefereeRecordUsesLdflagsValues(t *testing.T) {
	oldV, oldC := version, commit
	t.Cleanup(func() { version, commit = oldV, oldC })
	version, commit = "0.3.4", "fedcba9876543210fedcba9876543210fedcba98"
	if got := auditRecord(t); got.Version != version || got.Commit != commit || got.Command != "audit" {
		t.Fatalf("referee record %+v, want version %s commit %s command audit", got, version, commit)
	}
}

// auditRecord runs keygen and `audit --key --record` through run in a new
// repository and returns the referee record it signed.
func auditRecord(t *testing.T) attest.Referee {
	t.Helper()
	gitexec.UnsetInProcess()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"config", "user.email", "referee@example.invalid"},
		{"config", "user.name", "referee test"}, {"config", "commit.gpgsign", "false"},
		{"commit", "-q", "--allow-empty", "-m", "base"},
	} {
		if out, err := gitexec.Command(context.Background(), dir, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	keys, records := t.TempDir(), filepath.Join(t.TempDir(), "referee.jsonl")
	env := func(string) string { return "" }
	for _, args := range [][]string{
		{"keygen", "--out", keys},
		{"audit", "--dir", dir, "--base", "main", "--key", filepath.Join(keys, attest.KeyFileName), "--record", records},
	} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, env, &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out.String(), errOut.String())
		}
	}
	recs, err := attest.ReadFile(records)
	if err != nil || len(recs) != 1 || recs[0].Referee == nil {
		t.Fatalf("records %+v, err %v", recs, err)
	}
	return *recs[0].Referee
}

// TestVersionMatchesRecordedBuild: an unstamped build's --version prints the
// version and commit its referee records name (after the build info
// fallbacks), so the commit can be passed to verify --expect-referee-commit.
func TestVersionMatchesRecordedBuild(t *testing.T) {
	oldV, oldC := version, commit
	t.Cleanup(func() { version, commit = oldV, oldC })
	version, commit = "dev", "none"
	var out bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, func(string) string { return "" }, &out, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	ref := auditRecord(t)
	if want := "referee " + ref.Version + " (commit: " + ref.Commit + ","; !strings.HasPrefix(out.String(), want) {
		t.Fatalf("--version %q, want it to start with %q (what the record names)", out.String(), want)
	}
}

func TestRefereeVersionFlags(t *testing.T) {
	for _, arg := range []string{"--version", "-version", "version"} {
		var out, errOut bytes.Buffer
		code := run(context.Background(), []string{arg}, func(string) string { return "" }, &out, &errOut)
		if code != 0 {
			t.Fatalf("%s: exit %d, want 0 (stderr %q)", arg, code, errOut.String())
		}
		v, c := referee.Build() // the unstamped build's fallbacks
		want := "referee " + v + " (commit: " + c + ", built: unknown, ruleset: " + referee.RulesetVersion() + ")\n"
		if out.String() != want {
			t.Fatalf("%s: stdout %q, want %q", arg, out.String(), want)
		}
		if errOut.Len() != 0 {
			t.Fatalf("%s: unexpected stderr %q", arg, errOut.String())
		}
	}
}

func TestRefereeVersionUsesLdflagsValues(t *testing.T) {
	oldV, oldC, oldD := version, commit, date
	t.Cleanup(func() { version, commit, date = oldV, oldC, oldD })
	version, commit, date = "0.3.3", "abc1234", "2026-11-15T00:00:00Z"
	var out bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, func(string) string { return "" }, &out, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if got, want := out.String(), "referee 0.3.3 (commit: abc1234, built: 2026-11-15T00:00:00Z, ruleset: "+referee.RulesetVersion()+")\n"; got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
}

// The binary's own flags must not shadow referee.Run's behaviour: help,
// no-args and unknown commands keep their exit codes.
func TestRefereeDelegatesToRun(t *testing.T) {
	env := func(string) string { return "" }
	cases := []struct {
		args []string
		code int
		out  string // substring expected on stdout
		err  string // substring expected on stderr
	}{
		{args: nil, code: 2, err: "usage: referee <command>"},
		{args: []string{"help"}, code: 0, out: "usage: referee <command>"},
		{args: []string{"--help"}, code: 0, out: "usage: referee <command>"},
		{args: []string{"nope"}, code: 2, err: `unknown command "nope"`},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		code := run(context.Background(), tc.args, env, &out, &errOut)
		if code != tc.code {
			t.Fatalf("%v: exit %d, want %d", tc.args, code, tc.code)
		}
		if tc.out != "" && !strings.Contains(out.String(), tc.out) {
			t.Fatalf("%v: stdout %q lacks %q", tc.args, out.String(), tc.out)
		}
		if tc.err != "" && !strings.Contains(errOut.String(), tc.err) {
			t.Fatalf("%v: stderr %q lacks %q", tc.args, errOut.String(), tc.err)
		}
	}
}

// TestRefereeHelpListsEnvcheck: the standalone binary's usage names the
// envcheck command, and `envcheck -h` reaches its own usage.
func TestRefereeHelpListsEnvcheck(t *testing.T) {
	env := func(string) string { return "" }
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"help"}, env, &out, &errOut); code != 0 {
		t.Fatalf("help: exit %d", code)
	}
	if !strings.Contains(out.String(), "envcheck") {
		t.Fatalf("usage lacks envcheck: %q", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"envcheck", "-h"}, env, &out, &errOut); code != 2 {
		t.Fatalf("envcheck -h: exit %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "usage: referee envcheck --base <ref>") {
		t.Fatalf("envcheck -h: stderr %q", errOut.String())
	}
}
