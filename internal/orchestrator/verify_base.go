package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/guardrails"
	"github.com/vnovick/itervox/internal/logging"
)

// #390 — the verify gate does not blame a run for a check that fails the
// same way on the merge base.
//
// When the run's signed checks fail on one check (and only on it: a record
// that could not be signed or stored, or a tree that changed, is the run's
// gate failing, not the check), the worker reruns that check ONCE on the
// merge base of the run's head with its base branch (only when the head has
// commits beyond it: a head that is its merge base cannot tell the base's
// commits from the run's), in a temporary
// worktree (inTempWorktree: the after_create hook first, like the stack
// split's checks), bounded by the check's own timeout. When it fails there
// with the same exit code (or times out there too), the base was already
// red: the run is held as blocked on its base, with that reason, instead of
// being handed back as the agent's failure; its record is classed
// exogenous/base_red and input_required automations do not start a fix run
// for it. Any other outcome (it passes on the base, fails differently, the
// base cannot be found or checked out) is today's hold. Worker goroutine.

// baseRedCheck is a verify check that fails the same way on the merge base.
type baseRedCheck struct {
	Name     string
	Base     string // the merge base commit
	ExitCode int
	TimedOut bool
}

// failedCheckRecord is the one check record of v that failed, when the
// verdict failed on it alone.
func failedCheckRecord(v verifyVerdict) (attest.Record, bool) {
	if len(v.Failed) != 1 {
		return attest.Record{}, false
	}
	for _, r := range v.Records {
		if r.Kind == attest.KindCheck && !r.Passed() {
			return r, true
		}
	}
	return attest.Record{}, false
}

// sameFailure reports whether base failed the way run did: the same exit
// code, or both timed out. A check that could not start (a negative exit
// code without a timeout) proves nothing about the code.
func sameFailure(run, base attest.Record) bool {
	if base.Passed() || run.Passed() {
		return false
	}
	if run.TimedOut || base.TimedOut {
		return run.TimedOut && base.TimedOut
	}
	return run.ExitCode > 0 && run.ExitCode == base.ExitCode
}

// verifyFailsOnBase reruns v's failed check on the merge base of wsPath's
// head with baseRefs and reports whether it fails the same way there.
func (o *Orchestrator) verifyFailsOnBase(ctx context.Context, wsPath string, run verifyRun, checks []config.VerifyCheck, v verifyVerdict, baseRefs []string) (baseRedCheck, bool) {
	rec, ok := failedCheckRecord(v)
	if !ok || len(baseRefs) == 0 || ctx.Err() != nil {
		return baseRedCheck{}, false
	}
	var check config.VerifyCheck
	for _, c := range checks {
		if c.Name == rec.Name {
			check = c
		}
	}
	if check.Name == "" {
		return baseRedCheck{}, false
	}
	logf := func(level, msg string) { o.logVerify(run, level, msg) }
	head := attest.Head(ctx, wsPath)
	if head == "" {
		return baseRedCheck{}, false
	}
	base, _, err := guardrails.ChangedSinceBase(wsPath, head, baseRefs)
	if err != nil || base == "" {
		logf("INFO", "worker: verify `"+check.Name+"`: not rerun on the base: "+logging.RedactString(errString(err, "no merge base")))
		return baseRedCheck{}, false
	}
	if base == head {
		// The head is the base: the run made no commit of its own beyond
		// it, or committed on the base branch itself. Which of the base's
		// commits are the run's cannot be told, so the base proves nothing.
		logf("INFO", "worker: verify `"+check.Name+"`: not rerun on the base: the run's head is its merge base")
		return baseRedCheck{}, false
	}
	var baseRec attest.Record
	ran := false
	logf("INFO", fmt.Sprintf("worker: verify `%s`: failed; running it once on the merge base %s", check.Name, shortHash(base)))
	werr := o.inTempWorktree(ctx, wsPath, base, "itervox-verify-base-", "worker: verify: ", "the merge base", run.issue.Identifier, run.runLogID, logf,
		func(wt string) {
			spec := attest.Spec{Name: check.Name, Shell: check.Run, Timeout: time.Duration(check.TimeoutMs) * time.Millisecond, TreeExcludes: verifyTreeExcludes}
			if iso := agent.IsolationFrom(ctx); iso != nil {
				spec.Wrap = iso.WrapArgv // confined like the run's own checks
			}
			baseRec, ran = attest.Run(ctx, wt, spec), true
		})
	if werr != nil || !ran || ctx.Err() != nil {
		logf("INFO", "worker: verify `"+check.Name+"`: could not run on the merge base: "+logging.RedactString(errString(werr, "interrupted")))
		return baseRedCheck{}, false
	}
	if !sameFailure(rec, baseRec) {
		logf("INFO", fmt.Sprintf("worker: verify `%s`: does not fail the same way on the merge base %s; the failure is the run's", check.Name, shortHash(base)))
		return baseRedCheck{}, false
	}
	logf("WARN", fmt.Sprintf("worker: verify `%s`: fails the same way on the merge base %s; holding the run as blocked on its base", check.Name, shortHash(base)))
	return baseRedCheck{Name: check.Name, Base: base, ExitCode: baseRec.ExitCode, TimedOut: baseRec.TimedOut}, true
}

// baseRedHoldContext is the hold's question: blocked on its base.
func baseRedHoldContext(v verifyVerdict, b baseRedCheck) string {
	return fmt.Sprintf("Blocked on its base: the signed check `%s` failed, and it fails the same way on the merge base %s, "+
		"before this run's changes. The run is not blamed for it.\n- %s\n\n"+
		"Fix the base branch (or the check), then reply to resume; the checks run again when the run ends.",
		b.Name, shortHash(b.Base), strings.Join(v.Failed, "\n- "))
}

func errString(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	return err.Error()
}
