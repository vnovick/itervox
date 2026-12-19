//go:build unix

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/hub/slack"
)

// Recognizable fake values: a test that finds one where it must not be
// has found a leak.
const (
	cliUserToken     = "xoxp" + "-1-U0ME-connect-canary-token-0123456789"
	cliOutsiderToken = "xoxp" + "-1-U0OUT-connect-canary-token-9876543210"
	cliClientID      = "1234.5678"
	cliClientSecret  = "cli-client-secret-canary-0123456789"
)

// fakeSlackSignIn is a fake of Slack for a sign-in: the MCP server's OAuth
// metadata, the authorize page (it approves at once and redirects), the
// token endpoint (PKCE and the client's Basic credentials checked),
// auth.test, auth.revoke and a small MCP server that lists the draft tool.
type fakeSlackSignIn struct {
	ts *httptest.Server

	mu sync.Mutex
	// user and token are who signs in next.
	user, token string
	challenge   string
	revoked     []string
	exchanges   int
	noDraftTool bool
}

func newFakeSlackSignIn(t *testing.T) *fakeSlackSignIn {
	t.Helper()
	f := &fakeSlackSignIn{user: "U0ME", token: cliUserToken}
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"resource": f.ts.URL + "/mcp", "authorization_servers": []string{f.ts.URL}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"authorization_endpoint": f.ts.URL + "/oauth/v2_user/authorize",
			"token_endpoint": f.ts.URL + "/api/oauth.v2.user.access", "code_challenge_methods_supported": []string{"S256"}})
	})
	mux.HandleFunc("GET /oauth/v2_user/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != cliClientID || q.Get("code_challenge_method") != "S256" || q.Get("scope") != "chat:write" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.challenge = q.Get("code_challenge")
		f.mu.Unlock()
		back, _ := url.Parse(q.Get("redirect_uri"))
		back.RawQuery = url.Values{"code": {"good-code"}, "state": {q.Get("state")}}.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /api/oauth.v2.user.access", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.exchanges++
		_ = r.ParseForm()
		id, secret, _ := r.BasicAuth()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if id != cliClientID || secret != cliClientSecret || r.PostForm.Get("code") != "good-code" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			writeJSON(w, map[string]any{"ok": false, "error": "invalid_code"})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "access_token": f.token, "token_type": "user",
			"authed_user": map[string]any{"id": f.user}})
	})
	mux.HandleFunc("POST /api/auth.revoke", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.revoked = append(f.revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		f.mu.Unlock()
		writeJSON(w, map[string]any{"ok": true, "revoked": true})
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		if msg.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		f.mu.Lock()
		noTool := f.noDraftTool
		f.mu.Unlock()
		result := map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}}
		if msg.Method == "tools/list" {
			tools := []any{}
			if !noTool {
				tools = append(tools, map[string]any{"name": slack.DraftToolName, "inputSchema": map[string]any{"properties": map[string]any{
					"channel_id": map[string]any{}, "message": map[string]any{}, "thread_ts": map[string]any{}}}})
			}
			result = map[string]any{"tools": tools}
		}
		writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "result": result})
	})
	f.ts = httptest.NewServer(mux)
	t.Cleanup(f.ts.Close)
	return f
}

// slackConnectHome is a HOME with user settings allowing users, pointed
// at fake Slack. It returns the hub secrets file and the settings file.
func slackConnectHome(t *testing.T, f *fakeSlackSignIn, allowed ...string) (envPath, settingsPath string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	settingsPath = filepath.Join(home, ".itervox", "settings.jsonc")
	t.Setenv(config.UserSettingsEnv, settingsPath)
	users := make([]any, 0, len(allowed))
	for _, u := range allowed {
		users = append(users, u)
	}
	require.NoError(t, config.SetSettings(settingsPath,
		config.SettingAssignment{Key: "hub.slack.allowed_users", Value: users},
		config.SettingAssignment{Key: "hub.slack.drafts", Value: "personal"}))
	oldTerm, oldMCP, oldAPI, oldOpen, oldWait := secretStdinIsTerminal, slackMCPURL, slackAPIBase, slackOpenBrowser, slackSignInWait
	t.Cleanup(func() {
		secretStdinIsTerminal, slackMCPURL, slackAPIBase, slackOpenBrowser, slackSignInWait = oldTerm, oldMCP, oldAPI, oldOpen, oldWait
	})
	secretStdinIsTerminal = func() bool { return false }
	slackMCPURL, slackAPIBase = f.ts.URL+"/mcp", f.ts.URL+"/api/"
	slackSignInWait = 10 * time.Second
	return filepath.Join(home, ".itervox", "hub", ".env"), settingsPath
}

// freeLoopbackURL is a callback URL on a port nothing listens on.
func freeLoopbackURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/slack/callback"
}

// browse is the browser: it opens the sign-in address and follows Slack's
// redirect back to the callback.
func browse(u string) error {
	resp, err := http.Get(u) //nolint:gosec // a test server
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

// assertNoCanaries fails when text holds a token or the client secret.
func assertNoCanaries(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{cliUserToken, cliOutsiderToken, cliClientSecret, "xoxp-"} {
		assert.NotContains(t, text, s)
	}
}

// TestHubSlackConnectSignsInAnAllowedPerson (manager.md §4.5): connect
// runs the OAuth sign-in in the browser (PKCE, the app's client ID and
// secret, endpoints from the metadata, a loopback callback), checks that
// the Slack user is allowed and the draft tool is there, and stores the
// user token 0600 in ~/.itervox/hub/.env under the user's ID, never
// printing it or writing it to settings; status names who signed in and
// the daemon's Slack channel reads the sign-in.
func TestHubSlackConnectSignsInAnAllowedPerson(t *testing.T) {
	f := newFakeSlackSignIn(t)
	envPath, settingsPath := slackConnectHome(t, f, "U0ME", "U0YOU")
	settingsBefore, err := os.ReadFile(settingsPath)
	require.NoError(t, err)
	slackOpenBrowser = browse
	redirect := freeLoopbackURL(t)

	var out, errOut bytes.Buffer
	in := strings.NewReader(cliClientID + "\n" + cliClientSecret + "\n")
	require.Equal(t, 0, hubSlackCmd([]string{"connect", "--redirect-url", redirect}, in, &out, &errOut), errOut.String())
	printed := out.String() + errOut.String()
	assert.Contains(t, printed, "Signed in as U0ME.")
	assert.Contains(t, printed, "drafted answers will open in your own message box")
	assertNoCanaries(t, printed)

	info, err := os.Stat(envPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Equal(t, map[string]slack.Secret{"U0ME": cliUserToken}, hubSlackUserTokens())
	env := readHubEnv()
	assert.Equal(t, cliClientID, env[slackClientIDKey])
	assert.Equal(t, cliClientSecret, env[slackClientSecretKey])
	settingsAfter, err := os.ReadFile(settingsPath)
	require.NoError(t, err)
	assert.Equal(t, string(settingsBefore), string(settingsAfter), "a sign-in writes no setting")

	out.Reset()
	require.Equal(t, 0, hubSlackCmd([]string{"status", "--json"}, nil, &out, &errOut))
	assertNoCanaries(t, out.String())
	var st hubSlackStatusJSON
	require.NoError(t, json.Unmarshal(out.Bytes(), &st))
	assert.Equal(t, []string{"U0ME"}, st.SignedIn)
	assert.Equal(t, "personal", st.Drafts)
	assert.Equal(t, "set", st.ClientID)
	assert.Equal(t, "set", st.ClientSecret)
	out.Reset()
	require.Equal(t, 0, hubSlackCmd([]string{"status"}, nil, &out, &errOut))
	assert.Contains(t, out.String(), "signed in: U0ME")
	assertNoCanaries(t, out.String())

	cfg := &config.Config{Hub: config.HubConfig{Slack: config.HubSlackConfig{Enabled: true, Drafts: config.HubSlackDraftsPersonal,
		AllowedUsers: []string{"U0ME"}, DefaultChannel: "C0OPS"}}}
	t.Setenv(slackAppTokenKey, cliAppToken)
	t.Setenv(slackBotTokenKey, cliBotToken)
	require.Len(t, hubChannels(cfg, filepath.Dir(envPath)), 1, "the daemon builds the personal-drafts channel")

	// A second sign-in (the client credentials are kept now) replaces the token.
	f.mu.Lock()
	f.token = "xoxp" + "-1-U0ME-second-token-000000000000"
	f.mu.Unlock()
	out.Reset()
	require.Equal(t, 0, hubSlackCmd([]string{"connect", "--redirect-url", redirect}, strings.NewReader(""), &out, &errOut), errOut.String())
	assert.Equal(t, map[string]slack.Secret{"U0ME": slack.Secret("xoxp" + "-1-U0ME-second-token-000000000000")}, hubSlackUserTokens())
}

// TestHubSlackConnectRefusesPeopleOutsideTheAllowList: a Slack user not in
// hub.slack.allowed_users keeps no sign-in (it is revoked at once), and
// with nobody allowed connect does not start at all.
func TestHubSlackConnectRefusesPeopleOutsideTheAllowList(t *testing.T) {
	f := newFakeSlackSignIn(t)
	envPath, _ := slackConnectHome(t, f, "U0ME")
	f.mu.Lock()
	f.user, f.token = "U0OUT", cliOutsiderToken
	f.mu.Unlock()
	slackOpenBrowser = browse

	var out, errOut bytes.Buffer
	in := strings.NewReader(cliClientID + "\n" + cliClientSecret + "\n")
	require.Equal(t, 1, hubSlackCmd([]string{"connect", "--redirect-url", freeLoopbackURL(t)}, in, &out, &errOut))
	assert.Contains(t, errOut.String(), "Slack user U0OUT is not in hub.slack.allowed_users: nothing saved, and the sign-in was revoked")
	assertNoCanaries(t, out.String()+errOut.String())
	assert.Empty(t, hubSlackUserTokens())
	_, err := os.Stat(envPath)
	assert.True(t, os.IsNotExist(err), "nothing saved, the client secret included")
	f.mu.Lock()
	assert.Equal(t, []string{cliOutsiderToken}, f.revoked)
	f.mu.Unlock()

	_, _ = slackConnectHome(t, f) // nobody allowed
	errOut.Reset()
	require.Equal(t, 1, hubSlackCmd([]string{"connect"}, strings.NewReader(""), &out, &errOut))
	assert.Contains(t, errOut.String(), "hub.slack.allowed_users")
	assert.Contains(t, errOut.String(), "is empty, so nobody may sign in")
	f.mu.Lock()
	assert.Equal(t, 1, f.exchanges, "the second connect never started a sign-in")
	f.mu.Unlock()
}

// TestHubSlackConnectPastedAddress: with a redirect URL connect cannot
// listen on (https), the person pastes the address the browser went to;
// an address from another sign-in is refused.
func TestHubSlackConnectPastedAddress(t *testing.T) {
	f := newFakeSlackSignIn(t)
	envPath, _ := slackConnectHome(t, f, "U0ME")
	require.NoError(t, os.MkdirAll(filepath.Dir(envPath), 0o700))
	require.NoError(t, setEnvSecret(envPath, slackClientIDKey, cliClientID, false))
	require.NoError(t, setEnvSecret(envPath, slackClientSecretKey, cliClientSecret, false))

	run := func(tamper bool) (int, string) {
		pr, pw := io.Pipe()
		slackOpenBrowser = func(u string) error {
			client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := client.Get(u) //nolint:gosec // a test server
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			back := resp.Header.Get("Location")
			if tamper {
				back = strings.Replace(back, "state=", "state=x", 1)
			}
			go func() { _, _ = io.WriteString(pw, back+"\n") }()
			return nil
		}
		var out, errOut bytes.Buffer
		code := hubSlackCmd([]string{"connect", "--redirect-url", "https://localhost/slack/callback"}, pr, &out, &errOut)
		_ = pw.Close()
		return code, out.String() + errOut.String()
	}
	code, printed := run(true)
	require.Equal(t, 1, code)
	assert.Contains(t, printed, "not for this sign-in")
	assert.Empty(t, hubSlackUserTokens())

	code, printed = run(false)
	require.Equal(t, 0, code, printed)
	assert.Contains(t, printed, "Copy the whole address")
	assert.Equal(t, map[string]slack.Secret{"U0ME": cliUserToken}, hubSlackUserTokens())
	assertNoCanaries(t, printed)
}

// TestHubSlackConnectWarnsWithoutTheDraftTool: a sign-in whose token gets
// no draft tool is kept, with a warning that drafts fall back.
func TestHubSlackConnectWarnsWithoutTheDraftTool(t *testing.T) {
	f := newFakeSlackSignIn(t)
	slackConnectHome(t, f, "U0ME")
	f.mu.Lock()
	f.noDraftTool = true
	f.mu.Unlock()
	slackOpenBrowser = browse
	var out, errOut bytes.Buffer
	in := strings.NewReader(cliClientID + "\n" + cliClientSecret + "\n")
	require.Equal(t, 0, hubSlackCmd([]string{"connect", "--redirect-url", freeLoopbackURL(t)}, in, &out, &errOut), errOut.String())
	assert.Contains(t, out.String(), "does not offer "+slack.DraftToolName)
	assert.Contains(t, out.String(), "ready-to-send reply")
}

// TestHubSlackDisconnectRemovesAndRevokes: disconnect revokes a person's
// sign-in with Slack and removes only that line from the hub secrets file;
// with several people signed in it needs --user.
func TestHubSlackDisconnectRemovesAndRevokes(t *testing.T) {
	f := newFakeSlackSignIn(t)
	envPath, _ := slackConnectHome(t, f, "U0ME", "U0YOU")
	require.NoError(t, os.MkdirAll(filepath.Dir(envPath), 0o700))
	other := "xoxp" + "-1-U0YOU-other-canary-token-000000000"
	for k, v := range map[string]string{slackBotTokenKey: cliBotToken, slackUserTokenKey("U0ME"): cliUserToken,
		slackUserTokenKey("U0YOU"): other} {
		require.NoError(t, setEnvSecret(envPath, k, v, false))
	}

	var out, errOut bytes.Buffer
	require.Equal(t, 1, hubSlackCmd([]string{"disconnect"}, nil, &out, &errOut))
	assert.Contains(t, errOut.String(), "several people are signed in (U0ME, U0YOU)")
	require.Equal(t, 0, hubSlackCmd([]string{"disconnect", "--user", "U0ME"}, nil, &out, &errOut), errOut.String())
	assert.Contains(t, out.String(), "Signed out U0ME")
	assert.Contains(t, out.String(), "Revoked it with Slack.")
	assertNoCanaries(t, out.String()+errOut.String())
	f.mu.Lock()
	assert.Equal(t, []string{cliUserToken}, f.revoked)
	f.mu.Unlock()
	env := readHubEnv()
	assert.Equal(t, map[string]string{slackBotTokenKey: cliBotToken, slackUserTokenKey("U0YOU"): other}, env, "only that sign-in is gone")
	info, err := os.Stat(envPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	errOut.Reset()
	require.Equal(t, 1, hubSlackCmd([]string{"disconnect", "--user", "U0ME"}, nil, &out, &errOut))
	assert.Contains(t, errOut.String(), "U0ME is not signed in")
	require.Equal(t, 0, hubSlackCmd([]string{"disconnect"}, nil, &out, &errOut), errOut.String())
	assert.Empty(t, hubSlackUserTokens())
	out.Reset()
	require.Equal(t, 0, hubSlackCmd([]string{"disconnect"}, nil, &out, &errOut))
	assert.Contains(t, out.String(), "Nobody is signed in")
}

// TestHubSlackSetupPersonalDrafts: setup --drafts personal prints the
// personal-drafts manifest and its extra steps, and sets
// hub.slack.drafts; --manifest-only prints that manifest alone.
func TestHubSlackSetupPersonalDrafts(t *testing.T) {
	f := newFakeSlackSignIn(t)
	_, settingsPath := slackConnectHome(t, f)
	t.Setenv(slackAppTokenKey, "")
	t.Setenv(slackBotTokenKey, "")
	var out, errOut bytes.Buffer
	require.Equal(t, 0, hubSlackCmd([]string{"setup", "--manifest-only", "--drafts", "personal"}, nil, &out, &errOut))
	assert.Equal(t, slack.ManifestYAML(slack.DraftsPersonal), out.String())

	out.Reset()
	in := strings.NewReader(cliAppToken + "\n" + cliBotToken + "\nU0ME\n\n")
	require.Equal(t, 0, hubSlackCmd([]string{"setup", "--drafts", "personal"}, in, &out, &errOut), errOut.String())
	assert.Contains(t, out.String(), "is_mcp_enabled: true")
	assert.Contains(t, out.String(), defaultSlackRedirectURL)
	assert.Contains(t, out.String(), "itervox hub slack connect")
	raw, err := config.ReadSettingsFile(settingsPath)
	require.NoError(t, err)
	assert.Equal(t, "personal", raw["hub"].(map[string]any)["slack"].(map[string]any)["drafts"])

	require.Equal(t, 2, hubSlackCmd([]string{"setup", "--drafts", "mine"}, nil, &out, &errOut))
}

// TestHubSlackConnectRevokesASignInItCannotSave: when the hub secrets file
// cannot take the token (it does not parse), the fresh sign-in is revoked
// and nothing is kept.
func TestHubSlackConnectRevokesASignInItCannotSave(t *testing.T) {
	f := newFakeSlackSignIn(t)
	envPath, _ := slackConnectHome(t, f, "U0ME")
	require.NoError(t, os.MkdirAll(filepath.Dir(envPath), 0o700))
	require.NoError(t, os.WriteFile(envPath, []byte("BROKEN='unterminated\n"), 0o600))
	slackOpenBrowser = browse
	var out, errOut bytes.Buffer
	in := strings.NewReader(cliClientID + "\n" + cliClientSecret + "\n")
	require.Equal(t, 1, hubSlackCmd([]string{"connect", "--redirect-url", freeLoopbackURL(t)}, in, &out, &errOut))
	assert.Contains(t, errOut.String(), "could not save the sign-in: ")
	assert.Contains(t, errOut.String(), "and the sign-in was revoked")
	assertNoCanaries(t, out.String()+errOut.String())
	f.mu.Lock()
	assert.Equal(t, []string{cliUserToken}, f.revoked)
	f.mu.Unlock()
	raw, err := os.ReadFile(envPath)
	require.NoError(t, err)
	assert.Equal(t, "BROKEN='unterminated\n", string(raw), "the file is left as it was")
}
