package slack

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Slack's MCP server, for a person's own drafts (hub.slack.drafts:
// personal, docs/design/manager.md §4.5). Slack documents no Web API
// method for drafts; its hosted MCP server is reported to list a draft
// tool. The hub calls that one tool with the person's own user token over
// MCP's streamable HTTP transport: JSON-RPC in a POST, the answer as JSON
// or as a short event stream. Nothing about the tool is taken on trust: it
// is found with tools/list and its argument names are read from its input
// schema. Every failure is a fixed outcome word that the caller falls back
// on; no text from Slack, and never a token, reaches a log or an error.

// DefaultMCPURL is Slack's hosted MCP server.
const DefaultMCPURL = "https://mcp.slack.com/mcp"

// DraftToolName is the draft tool Slack's MCP server is reported to list.
const DraftToolName = "slack_send_message_draft"

// MCP client bounds.
const (
	mcpProtocolVersion = "2025-06-18"
	mcpResponseLimit   = 1 << 20
	mcpRequestTimeout  = 10 * time.Second
	maxToolPages       = 5
)

// Draft outcomes: what placing one person's draft came to. Logged; never
// Slack's text.
const (
	draftPlaced        = "placed"
	draftTokenRejected = "token_rejected"
	draftForbidden     = "forbidden"
	draftMissingScope  = "missing_scope"
	draftUnavailable   = "mcp_unavailable"
	draftToolMissing   = "tool_missing"
	draftExists        = "draft_exists"
	draftRefused       = "refused"
)

// mcpError is a failed MCP exchange as an outcome word.
type mcpError struct{ outcome string }

func (e *mcpError) Error() string { return "slack: MCP: " + e.outcome }

// MCPOutcome is the outcome word of an error from CheckDraftTool (or
// "mcp_unavailable" for any other error).
func MCPOutcome(err error) string {
	var me *mcpError
	if errors.As(err, &me) {
		return me.outcome
	}
	return draftUnavailable
}

// errorCodes maps the Slack error codes an MCP answer may name to
// outcomes, most specific first.
var errorCodes = []struct{ code, outcome string }{
	{"attached_draft_exists", draftExists},
	{"draft_already_exists", draftExists},
	{"missing_scope", draftMissingScope},
	{"not_allowed_token_type", draftMissingScope},
	{"invalid_auth", draftTokenRejected},
	{"not_authed", draftTokenRejected},
	{"token_revoked", draftTokenRejected},
	{"token_expired", draftTokenRejected},
	{"account_inactive", draftTokenRejected},
}

// classifyText maps an error text from Slack to an outcome by the codes
// it names; the text itself is dropped.
func classifyText(text string) string {
	t := strings.ToLower(text)
	for _, c := range errorCodes {
		if strings.Contains(t, c.code) {
			return c.outcome
		}
	}
	return draftRefused
}

// mcpSession is one MCP conversation with one person's token.
type mcpSession struct {
	hc      *http.Client
	url     string
	token   Secret
	id      string // Mcp-Session-Id, when the server assigns one
	version string // the protocol version the server answered with
	seq     int
}

// sessionIDRe is a session ID the client may send back: visible ASCII.
var sessionIDRe = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)

// versionRe is an MCP protocol version (a date).
var versionRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// call sends a JSON-RPC request and returns its result.
func (s *mcpSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.seq++
	id := s.seq
	raw, err := s.post(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, id)
	if err != nil {
		return nil, err
	}
	var resp struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &resp) != nil || string(resp.ID) != strconv.Itoa(id) {
		return nil, &mcpError{draftUnavailable}
	}
	if resp.Error != nil {
		return nil, &mcpError{classifyText(resp.Error.Message + " " + string(resp.Error.Data))}
	}
	if len(resp.Result) == 0 {
		return nil, &mcpError{draftUnavailable}
	}
	return resp.Result, nil
}

// notify sends a JSON-RPC notification (no answer expected).
func (s *mcpSession) notify(ctx context.Context, method string) error {
	_, err := s.post(ctx, map[string]any{"jsonrpc": "2.0", "method": method}, 0)
	return err
}

// post POSTs one message. For a request (wantID > 0) it returns the
// JSON-RPC response with that id, from a JSON body or an event stream.
func (s *mcpSession) post(ctx context.Context, msg any, wantID int) ([]byte, error) {
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, &mcpError{draftUnavailable}
	}
	ctx, cancel := context.WithTimeout(ctx, mcpRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(data))
	if err != nil {
		return nil, &mcpError{draftUnavailable}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	s.headers(req)
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, &mcpError{draftUnavailable}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpResponseLimit))
		_ = resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, &mcpError{draftTokenRejected}
	case resp.StatusCode == http.StatusForbidden:
		return nil, &mcpError{draftForbidden}
	case wantID == 0 && resp.StatusCode/100 == 2:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		return nil, &mcpError{draftUnavailable}
	}
	if id := resp.Header.Get("Mcp-Session-Id"); s.id == "" && sessionIDRe.MatchString(id) {
		s.id = id
	}
	body := io.LimitReader(resp.Body, mcpResponseLimit)
	if ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); ct == "text/event-stream" {
		return streamResponse(body, wantID)
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, &mcpError{draftUnavailable}
	}
	return raw, nil
}

// headers sets the token, the session and the protocol version.
func (s *mcpSession) headers(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+s.token.reveal())
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
	}
	if s.version != "" {
		req.Header.Set("MCP-Protocol-Version", s.version)
	}
}

// streamResponse reads an event stream until the JSON-RPC response with
// id wantID; anything before it (a server notice) is skipped.
func streamResponse(r io.Reader, wantID int) ([]byte, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), mcpResponseLimit)
	var data []string
	answers := func() []byte {
		payload := strings.Join(data, "\n")
		data = nil
		var head struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal([]byte(payload), &head) == nil && string(head.ID) == strconv.Itoa(wantID) {
			return []byte(payload)
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if len(data) > 0 {
				if raw := answers(); raw != nil {
					return raw, nil
				}
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(v, " "))
		}
	}
	if len(data) > 0 {
		if raw := answers(); raw != nil {
			return raw, nil
		}
	}
	return nil, &mcpError{draftUnavailable}
}

// initialize opens the conversation.
func (s *mcpSession) initialize(ctx context.Context) error {
	res, err := s.call(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "itervox-hub", "version": "1"},
	})
	if err != nil {
		return err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(res, &init) != nil || !versionRe.MatchString(init.ProtocolVersion) {
		return &mcpError{draftUnavailable}
	}
	s.version = init.ProtocolVersion
	return s.notify(ctx, "notifications/initialized")
}

// close ends the server's session, when it assigned one (best effort).
func (s *mcpSession) close(ctx context.Context) {
	if s.id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.url, nil)
	if err != nil {
		return
	}
	s.headers(req)
	if resp, err := s.hc.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpResponseLimit))
		_ = resp.Body.Close()
	}
}

// toolInfo is the part of a listed tool the client reads.
type toolInfo struct {
	Name        string `json:"name"`
	InputSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	} `json:"inputSchema"`
}

// draftArgs are the draft tool's argument names, read from its schema.
type draftArgs struct{ channel, text, thread string }

// draftArgNames reads the channel, text and thread arguments from the
// tool's input schema. ok is false when one is missing, or the tool
// requires an argument the hub cannot fill: the hub does not guess.
func draftArgNames(t toolInfo) (draftArgs, bool) {
	pick := func(names ...string) string {
		for _, n := range names {
			if _, ok := t.InputSchema.Properties[n]; ok {
				return n
			}
		}
		return ""
	}
	a := draftArgs{
		channel: pick("channel_id", "channel"),
		text:    pick("message", "text", "markdown_text", "content"),
		thread:  pick("thread_ts", "thread_id"),
	}
	if a.channel == "" || a.text == "" || a.thread == "" {
		return a, false
	}
	for _, r := range t.InputSchema.Required {
		if r != a.channel && r != a.text && r != a.thread {
			return a, false
		}
	}
	return a, true
}

// draftTool finds the draft tool in tools/list.
func (s *mcpSession) draftTool(ctx context.Context) (draftArgs, error) {
	cursor := ""
	for range maxToolPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := s.call(ctx, "tools/list", params)
		if err != nil {
			return draftArgs{}, err
		}
		var list struct {
			Tools      []toolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if json.Unmarshal(res, &list) != nil {
			return draftArgs{}, &mcpError{draftUnavailable}
		}
		for _, t := range list.Tools {
			if t.Name != DraftToolName {
				continue
			}
			if a, ok := draftArgNames(t); ok {
				return a, nil
			}
			return draftArgs{}, &mcpError{draftToolMissing}
		}
		if list.NextCursor == "" {
			break
		}
		cursor = list.NextCursor
	}
	return draftArgs{}, &mcpError{draftToolMissing}
}

// callDraft calls the draft tool. A tool error, or a result that is a
// Slack answer with ok false, is an outcome.
func (s *mcpSession) callDraft(ctx context.Context, a draftArgs, channel, threadTS, text string) error {
	res, err := s.call(ctx, "tools/call", map[string]any{
		"name":      DraftToolName,
		"arguments": map[string]any{a.channel: channel, a.thread: threadTS, a.text: text},
	})
	if err != nil {
		return err
	}
	var out struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(res, &out) != nil {
		return &mcpError{draftUnavailable}
	}
	var texts []string
	failed := out.IsError
	for _, c := range out.Content {
		if c.Type != "text" {
			continue
		}
		texts = append(texts, c.Text)
		var answer struct {
			OK *bool `json:"ok"`
		}
		if json.Unmarshal([]byte(c.Text), &answer) == nil && answer.OK != nil && !*answer.OK {
			failed = true
		}
	}
	if failed {
		return &mcpError{classifyText(strings.Join(texts, " "))}
	}
	return nil
}

// placeDraft puts text as an unsent draft in the thread threadTS of
// channel, in the own message box of the person token belongs to, and
// returns the outcome.
func placeDraft(ctx context.Context, hc *http.Client, mcpURL string, token Secret, channel, threadTS, text string) string {
	s := &mcpSession{hc: hc, url: mcpURL, token: token}
	defer s.close(ctx)
	if err := s.initialize(ctx); err != nil {
		return MCPOutcome(err)
	}
	args, err := s.draftTool(ctx)
	if err != nil {
		return MCPOutcome(err)
	}
	if err := s.callDraft(ctx, args, channel, threadTS, text); err != nil {
		return MCPOutcome(err)
	}
	return draftPlaced
}

// CheckDraftTool reports whether Slack's MCP server at mcpURL offers
// token's owner a draft tool the hub can use: nil, or an error whose
// MCPOutcome says what is missing (never Slack's text).
func CheckDraftTool(ctx context.Context, hc *http.Client, mcpURL string, token Secret) error {
	s := &mcpSession{hc: hc, url: mcpURL, token: token}
	defer s.close(ctx)
	if err := s.initialize(ctx); err != nil {
		return err
	}
	_, err := s.draftTool(ctx)
	return err
}
