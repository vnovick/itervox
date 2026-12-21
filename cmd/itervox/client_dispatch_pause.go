package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// dispatchPauseState is the response of POST /api/v1/dispatch/pause|resume
// (#213): the pause the daemon applied, null when dispatch runs.
type dispatchPauseState struct {
	DispatchPaused *struct {
		Reason  string     `json:"reason"`
		Until   *time.Time `json:"until"`
		Halt    bool       `json:"halt"`
		Stopped []string   `json:"stopped"`
	} `json:"dispatchPaused"`
	// HaltedIssues (resume only, #375): the issues a halt stopped that are
	// still paused, each until resumed on its own.
	HaltedIssues []string `json:"haltedIssues"`
}

// haltCommand runs `itervox halt [--reason r]` (#375): pause all dispatch
// and stop every running agent now, until itervox resume.
func haltCommand(ctx context.Context, c *daemonClient, reason string, out io.Writer, fail func(error) int) int {
	body := map[string]string{}
	if reason != "" {
		body["reason"] = reason
	}
	var res dispatchPauseState
	if err := c.request(ctx, http.MethodPost, "/halt", body, &res); err != nil {
		return fail(err)
	}
	stopped := "no agent was running"
	if p := res.DispatchPaused; p != nil && len(p.Stopped) > 0 {
		stopped = "stopped " + strings.Join(p.Stopped, ", ")
	}
	_, _ = fmt.Fprintf(out, "Halted: %s; nothing starts until itervox resume. Workspaces and branches are kept.\n", stopped)
	return 0
}

// dispatchPauseCommand runs `itervox pause [--reason r] [--for d]` and
// `itervox resume` without an issue: pause or resume ALL dispatch (#213).
// Running agents continue either way.
func dispatchPauseCommand(ctx context.Context, c *daemonClient, name, reason string, pauseFor time.Duration,
	out io.Writer, fail func(error) int, usage func(string) int) int {
	var res dispatchPauseState
	if name == "resume" {
		if reason != "" || pauseFor != 0 {
			return usage("usage: itervox resume (--reason and --for are pause flags)")
		}
		if err := c.request(ctx, http.MethodPost, "/dispatch/resume", nil, &res); err != nil {
			return fail(err)
		}
		_, _ = fmt.Fprintln(out, "Resumed dispatch; waiting issues start as slots allow.")
		if len(res.HaltedIssues) > 0 { // #375
			_, _ = fmt.Fprintf(out, "The issues the halt stopped stay paused: %s. Resume each with itervox resume <issue>.\n",
				strings.Join(res.HaltedIssues, ", "))
		}
		return 0
	}
	if pauseFor < 0 {
		return usage("--for must be positive, e.g. --for 2h")
	}
	body := map[string]string{}
	if reason != "" {
		body["reason"] = reason
	}
	if pauseFor > 0 {
		body["until"] = time.Now().Add(pauseFor).UTC().Format(time.RFC3339)
	}
	if err := c.request(ctx, http.MethodPost, "/dispatch/pause", body, &res); err != nil {
		return fail(err)
	}
	msg := "Paused all dispatch; running agents continue, nothing new starts"
	if p := res.DispatchPaused; p != nil && p.Until != nil {
		msg += " until " + p.Until.Local().Format("15:04 Mon Jan 2")
	} else {
		msg += " until itervox resume"
	}
	_, _ = fmt.Fprintln(out, msg+".")
	return 0
}
