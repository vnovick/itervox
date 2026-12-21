package slack

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Recognizable fake user tokens (never a real Slack token): a test that
// finds one of them in a log, an error or a file has found a leak.
const (
	testUserToken     = "xoxp" + "-1-U0ALLOWED-canary-user-token-0123456789"
	testSecondToken   = "xoxp" + "-1-U0SECOND-canary-user-token-9876543210"
	testOutsiderToken = "xoxp" + "-1-U0OUTSIDER-canary-user-token-55555555"
)

// fakeDraft is one draft the fake MCP server placed.
type fakeDraft struct {
	User, Channel, ThreadTS, Text string
}

// fakeMCP is a fake of Slack's MCP server (streamable HTTP, JSON-RPC):
// initialize, notifications/initialized, tools/list (two pages) and
// tools/call of the draft tool, plus DELETE of the session. It checks the
// session and protocol-version headers and echoes the caller's token into
// every error it returns, so a test can prove the client never repeats one.
type fakeMCP struct {
	t  *testing.T
	ts *httptest.Server

	mu sync.Mutex
	// tokens maps each token the server accepts to its Slack user.
	tokens map[string]string
	// Behaviour switches.
	noTool    bool           // the draft tool is not listed
	schema    map[string]any // the draft tool's input schema (default: channel_id, message, thread_ts)
	exists    map[string]bool
	forbidden bool // every request is refused with 403
	fail      bool // every request fails with HTTP 500
	sse       bool // answers come as an event stream
	// What it saw.
	drafts   []fakeDraft
	methods  []string
	auths    []string
	deletes  int
	problems []string
}

func newFakeMCP(t *testing.T) *fakeMCP {
	t.Helper()
	f := &fakeMCP{t: t, tokens: map[string]string{
		testUserToken: "U0ALLOWED", testSecondToken: "U0SECOND", testOutsiderToken: "U0OUTSIDER",
	}, exists: map[string]bool{}}
	f.ts = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.ts.Close)
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.problems {
			t.Errorf("fake MCP: %s", p)
		}
	})
	return f
}

func (f *fakeMCP) url() string { return f.ts.URL + "/mcp" }

func (f *fakeMCP) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeMCP) snapshot() (drafts []fakeDraft, methods, auths []string, deletes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeDraft(nil), f.drafts...), append([]string(nil), f.methods...), append([]string(nil), f.auths...), f.deletes
}

func (f *fakeMCP) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := r.Header.Get("Authorization")
	f.auths = append(f.auths, auth)
	switch {
	case r.URL.Path != "/mcp":
		http.NotFound(w, r)
		return
	case f.forbidden:
		http.Error(w, "mcp is not allowed for this workspace "+auth, http.StatusForbidden)
		return
	case f.fail:
		http.Error(w, "boom "+auth, http.StatusInternalServerError)
		return
	}
	user, ok := f.tokens[strings.TrimPrefix(auth, "Bearer ")]
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+f.ts.URL+`/.well-known/oauth-protected-resource/mcp"`)
		http.Error(w, "invalid_auth "+auth, http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodDelete {
		f.deletes++
		return
	}
	body, _ := io.ReadAll(r.Body)
	var msg struct {
		ID     *int            `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(body, &msg) != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	f.methods = append(f.methods, msg.Method)
	if msg.Method != "initialize" {
		if r.Header.Get("Mcp-Session-Id") != "sess-"+user {
			f.problems = append(f.problems, msg.Method+" without the session header")
		}
		if r.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
			f.problems = append(f.problems, msg.Method+" without the protocol version header")
		}
	}
	if msg.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch msg.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "sess-"+user)
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "fake-slack"}}
	case "tools/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		other := map[string]any{"name": "slack_search_public", "inputSchema": map[string]any{"type": "object"}}
		if p.Cursor == "" {
			result = map[string]any{"tools": []any{other}, "nextCursor": "page-2"}
			break
		}
		tools := []any{}
		if !f.noTool {
			schema := f.schema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{
					"channel_id": map[string]any{"type": "string"}, "message": map[string]any{"type": "string"},
					"thread_ts": map[string]any{"type": "string"},
				}, "required": []any{"channel_id", "message"}}
			}
			tools = append(tools, map[string]any{"name": DraftToolName, "inputSchema": schema})
		}
		result = map[string]any{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		if p.Name != DraftToolName {
			f.writeRPC(w, *msg.ID, nil, map[string]any{"code": -32602, "message": "unknown tool " + auth})
			return
		}
		if f.exists[user] {
			result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text",
				"text": `{"ok":false,"error":"attached_draft_exists","echo":"` + auth + `"}`}}}
			break
		}
		f.drafts = append(f.drafts, fakeDraft{User: user, Channel: p.Arguments["channel_id"],
			ThreadTS: p.Arguments["thread_ts"], Text: p.Arguments["message"]})
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "Draft saved."}}}
	default:
		f.writeRPC(w, *msg.ID, nil, map[string]any{"code": -32601, "message": "method not found"})
		return
	}
	f.writeRPC(w, *msg.ID, result, nil)
}

// writeRPC answers a request as JSON, or as an event stream with a
// server notice before the answer.
func (f *fakeMCP) writeRPC(w http.ResponseWriter, id int, result, rpcErr any) {
	resp := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	data, _ := json.Marshal(resp)
	if !f.sse {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", `{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info"}}`)
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
}
