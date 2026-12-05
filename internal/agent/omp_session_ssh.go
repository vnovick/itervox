package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/procgroup"
)

// omp session files on an SSH worker: the same totals as omp_session.go,
// read on the worker through the transport every SSH call uses (ssh -T,
// BatchMode, the remote bash wrapper with its held-open stdin;
// remoteBashInvocation in ssh.go). The remote script only reads: it
// resolves omp's sessions directory as ompSessionsDir does, from the login
// shell's environment (the agent's own: turns run under `bash -lc` too)
// plus the command's leading NAME=value words and --session-dir, picks the
// newest <dir>/*/*_<id>.jsonl (or <session-dir>/*_<id>.jsonl), and prints
// the lines of that file and of the .jsonl files in its artifacts tree
// that can be billed entries (assistant messages, model_usage), after a
// marker line. Nothing is written on the worker.
//
// Bounds: 15 s for the whole read, 32 MiB of output (more is an error),
// 255 artifact files at depth ≤ 9. Any failure — ssh, a timeout, a cut or
// oversized output — leaves the stream's figure standing.

const (
	ompSSHReadTimeout = 15 * time.Second
	ompSSHMaxBytes    = 32 << 20
	ompSSHMarker      = "itervox-omp-session-totals:"
)

// remoteOMPTotals reads the session tree on host.
func remoteOMPTotals(ctx context.Context, host, command, workspace string) ompTotalsReader {
	cmd := parseOMPCommand(command)
	return func(id string) (ompSessionTotals, bool, error) {
		if cmd.noSession || !ompSessionIDPattern.MatchString(id) {
			return ompSessionTotals{}, false, nil
		}
		return readRemoteOMPTotals(ctx, host, ompRemoteTotalsScript(cmd, workspace, id))
	}
}

// ompRemoteTotalsScript is the read-only remote script for session id.
// id matched ompSessionIDPattern, so it is a literal inside the glob.
func ompRemoteTotalsScript(cmd ompCommand, workspace, id string) string {
	var b strings.Builder
	if workspace != "" {
		b.WriteString("cd " + ShellQuote(workspace) + " 2>/dev/null; ")
	}
	for _, kv := range cmd.assign {
		b.WriteString("export " + kv[0] + "=" + ShellQuote(kv[1]) + "; ")
	}
	if cmd.sessionDir != "" {
		b.WriteString("f=$(ls -t -- " + ShellQuote(cmd.sessionDir) + "/*_" + id + ".jsonl 2>/dev/null | head -n 1); ")
	} else {
		// ompSessionsDir: profile (OMP_PROFILE, else PI_PROFILE; trimmed,
		// validated), PI_CONFIG_DIR, PI_CODING_AGENT_DIR (no profile),
		// $XDG_DATA_HOME/omp when that directory exists.
		b.WriteString(`if [ -n "${OMP_PROFILE+x}" ]; then pr=$OMP_PROFILE; else pr=${PI_PROFILE-}; fi; ` +
			`pr="${pr#"${pr%%[![:space:]]*}"}"; pr="${pr%"${pr##*[![:space:]]}"}"; ` +
			`case $pr in default|.|..|*.) pr= ;; esac; ` +
			`re='^[a-z0-9][a-z0-9._-]{0,63}$'; [[ $pr =~ $re ]] || pr=; ` +
			`root=$HOME/${PI_CONFIG_DIR:-.omp}; [ -z "$pr" ] || root=$root/profiles/$pr; agent=$root/agent; ` +
			`if [ -n "${PI_CODING_AGENT_DIR-}" ] && [ -z "$pr" ]; then case $PI_CODING_AGENT_DIR in /*) agent=$PI_CODING_AGENT_DIR ;; *) agent=$PWD/$PI_CODING_AGENT_DIR ;; esac; fi; ` +
			`sd=$agent/sessions; ` +
			`if [ -n "${XDG_DATA_HOME-}" ] && [ "$agent" = "$root/agent" ]; then app=$XDG_DATA_HOME/omp; [ -z "$pr" ] || app=$app/profiles/$pr; [ -d "$app" ] && sd=$app/sessions; fi; ` +
			`f=$(ls -t -- "$sd"/*/*_` + id + `.jsonl 2>/dev/null | head -n 1); `)
	}
	b.WriteString(`if [ -z "$f" ] || [ ! -f "$f" ]; then echo '` + ompSSHMarker + `missing'; exit 0; fi; `)
	b.WriteString(`echo '` + ompSSHMarker + `found'; d=${f%.jsonl}; `)
	b.WriteString(`{ cat -- "$f"; echo; if [ -d "$d" ]; then ` +
		`find "$d" -mindepth 1 -maxdepth 9 -type d -name '.omp-gc-compress-*' -prune -o -type f -name '*.jsonl' ! -name '.*' -print 2>/dev/null | head -n 255 | ` +
		`while IFS= read -r p; do cat -- "$p"; echo; done; fi; } 2>/dev/null | ` +
		`grep -E '"type":"model_usage"|"role":"assistant"' | head -c ` + strconv.Itoa(ompSSHMaxBytes+1))
	return b.String()
}

// readRemoteOMPTotals runs script on host and sums what it prints.
func readRemoteOMPTotals(ctx context.Context, host, script string) (ompSessionTotals, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, ompSSHReadTimeout)
	defer cancel()
	remoteArg, payload := remoteBashInvocation("-lc", script)
	sshArgs := append([]string{"-T"}, sshStrictHostOption(host)...)
	sshArgs = append(sshArgs, "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", host, remoteArg)
	cmd := exec.CommandContext(ctx, "ssh", sshArgs...)
	stdinFeed, err := attachRemoteStdin(cmd, payload)
	if err != nil {
		return ompSessionTotals{}, false, err
	}
	// Own process group killed on ctx expiry, and a bounded Wait (see
	// sshFetchRemoteJSONL).
	procgroup.Configure(cmd, 2*time.Second)
	stderr := newTailBuffer(maxSSHStderrBytes)
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ompSessionTotals{}, false, fmt.Errorf("omp: ssh %s: stdout pipe: %w", host, err)
	}
	if err := procgroup.Start(cmd); err != nil {
		return ompSessionTotals{}, false, fmt.Errorf("omp: ssh %s: start: %w", host, err)
	}
	stdinFeed.start()
	t, found, parseErr := parseRemoteOMPTotals(stdout)
	_, _ = io.Copy(io.Discard, stdout) // Wait only after the pipe is drained (CORE-135)
	waitErr := cmd.Wait()
	stdinFeed.join()
	if waitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			waitErr = fmt.Errorf("%w (%w)", ctxErr, waitErr)
		}
		err := fmt.Errorf("omp: ssh %s: read session files: %w", host, waitErr)
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			err = fmt.Errorf("%w: %s", err, detail)
		}
		return ompSessionTotals{}, false, err
	}
	if parseErr != nil {
		return ompSessionTotals{}, false, parseErr
	}
	return t, found, nil
}

// parseRemoteOMPTotals reads the remote script's output: whatever a login
// profile printed, the marker line, then the candidate entry lines.
func parseRemoteOMPTotals(r io.Reader) (ompSessionTotals, bool, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadString('\n')
		switch strings.TrimRight(line, "\r\n") {
		case ompSSHMarker + "missing":
			return ompSessionTotals{}, false, nil
		case ompSSHMarker + "found":
			counter := &countingReader{r: io.LimitReader(br, ompSSHMaxBytes+1)}
			var t ompSessionTotals
			t.files = 1
			t.addLines(counter, map[string]bool{})
			if counter.n > ompSSHMaxBytes {
				return ompSessionTotals{}, false, fmt.Errorf("omp: remote session files over %d bytes", ompSSHMaxBytes)
			}
			return t, true, nil
		}
		if err != nil {
			return ompSessionTotals{}, false, errors.New("omp: remote session read ended without its marker")
		}
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
