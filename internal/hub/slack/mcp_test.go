package slack

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testHTTP() *http.Client { return &http.Client{Timeout: 5 * time.Second} }

// TestMCPDraftToolIsDiscoveredThenCalled: the client opens the
// conversation, finds the draft tool on the second tools/list page, reads
// its argument names from the schema, calls it with the person's token in
// the question's thread, and ends the session. JSON and event-stream
// answers both work.
func TestMCPDraftToolIsDiscoveredThenCalled(t *testing.T) {
	for _, sse := range []bool{false, true} {
		f := newFakeMCP(t)
		f.set(func() { f.sse = sse })
		outcome := placeDraft(t.Context(), testHTTP(), f.url(), testUserToken, "C0ALPHA", "1700000000.000001", "Postgres, as on ENG-9.")
		require.Equal(t, draftPlaced, outcome, "sse=%v", sse)
		drafts, methods, auths, deletes := f.snapshot()
		assert.Equal(t, []fakeDraft{{User: "U0ALLOWED", Channel: "C0ALPHA", ThreadTS: "1700000000.000001", Text: "Postgres, as on ENG-9."}}, drafts)
		assert.Equal(t, []string{"initialize", "notifications/initialized", "tools/list", "tools/list", "tools/call"}, methods)
		for _, a := range auths {
			assert.Equal(t, "Bearer "+testUserToken, a, "only the person's own token")
		}
		assert.Equal(t, 1, deletes, "the session is ended")
		require.NoError(t, CheckDraftTool(t.Context(), testHTTP(), f.url(), testUserToken))
	}
}

// TestMCPDraftOutcomes: what goes wrong is a fixed outcome word, and the
// error never repeats Slack's text or the token (the fake echoes it).
func TestMCPDraftOutcomes(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fakeMCP)
		token Secret
		want  string
	}{
		{"revoked token", nil, "xoxp" + "-1-revoked-token-0000000000", draftTokenRejected},
		{"MCP blocked", func(f *fakeMCP) { f.forbidden = true }, testUserToken, draftForbidden},
		{"server error", func(f *fakeMCP) { f.fail = true }, testUserToken, draftUnavailable},
		{"no draft tool", func(f *fakeMCP) { f.noTool = true }, testUserToken, draftToolMissing},
		{"a draft is already there", func(f *fakeMCP) { f.exists["U0ALLOWED"] = true }, testUserToken, draftExists},
		{"no thread argument", func(f *fakeMCP) {
			f.schema = map[string]any{"properties": map[string]any{"channel_id": map[string]any{}, "message": map[string]any{}}}
		}, testUserToken, draftToolMissing},
		{"a required argument the hub cannot fill", func(f *fakeMCP) {
			f.schema = map[string]any{"properties": map[string]any{"channel_id": map[string]any{}, "message": map[string]any{},
				"thread_ts": map[string]any{}, "send_at": map[string]any{}}, "required": []any{"channel_id", "message", "send_at"}}
		}, testUserToken, draftToolMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeMCP(t)
			if c.setup != nil {
				f.set(func() { c.setup(f) })
			}
			assert.Equal(t, c.want, placeDraft(t.Context(), testHTTP(), f.url(), c.token, "C0ALPHA", "1.2", "text"))
			drafts, _, _, _ := f.snapshot()
			assert.Empty(t, drafts)
			err := CheckDraftTool(t.Context(), testHTTP(), f.url(), c.token)
			if c.want == draftExists {
				assert.NoError(t, err, "the tool is there; the thread already has a draft")
				return
			}
			require.Error(t, err)
			assert.Equal(t, c.want, MCPOutcome(err))
			assert.NotContains(t, err.Error(), string(c.token))
			assert.NotContains(t, err.Error(), "Bearer")
		})
	}
	assert.Equal(t, draftUnavailable, placeDraft(t.Context(), testHTTP(), "http://127.0.0.1:1/mcp", testUserToken, "C0", "1.2", "x"),
		"nothing listening")
}

// TestMCPEventStreamSkipsOtherMessages: the answer is the event whose id
// matches, after notices and other requests' answers.
func TestMCPEventStreamSkipsOtherMessages(t *testing.T) {
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n" +
		": a comment\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":7,\n" + "data: \"result\":{}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":8,\"result\":{\"ok\":1}}\n\n"
	raw, err := streamResponse(strings.NewReader(stream), 8)
	require.NoError(t, err)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":8,"result":{"ok":1}}`, string(raw))
	raw, err = streamResponse(strings.NewReader(stream), 7)
	require.NoError(t, err)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":{}}`, string(raw), "multi-line data is joined")
	_, err = streamResponse(strings.NewReader(stream), 9)
	assert.Equal(t, draftUnavailable, MCPOutcome(err))
}
