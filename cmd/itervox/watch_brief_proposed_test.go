package main

import (
	"strings"
	"testing"

	"github.com/vnovick/itervox/internal/server"
)

// A brief_proposed feed event (an answer the manager keeps using,
// docs/design/manager.md §5) prints the project and where to read the
// proposal, never the answer, and asks for no command.
func TestWatchPrintsBriefProposedEvent(t *testing.T) {
	w := &watcher{}
	for outcome, want := range map[string]string{
		"proposed": "DEMO-20    proposed an answer for the checkout brief: itervox knowledge show checkout --proposal",
		"merged":   "DEMO-20    added an answer to the checkout brief proposal: itervox knowledge show checkout --proposal",
	} {
		line, command := w.eventText(server.FeedEvent{Seq: 9, Kind: "brief_proposed", Identifier: "DEMO-20",
			Payload: server.FeedPayload{Outcome: outcome, Kind: "answer", Project: "checkout"}})
		if !strings.Contains(line, want) {
			t.Fatalf("%s: line = %q", outcome, line)
		}
		if command != "" {
			t.Fatalf("%s: command = %q; a proposal asks for nothing here", outcome, command)
		}
	}
}
