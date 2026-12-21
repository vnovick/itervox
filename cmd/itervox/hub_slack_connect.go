package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/hub/slack"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/orchestrator"
)

// `itervox hub slack connect` and `disconnect` (hub.slack.drafts:
// personal, docs/design/manager.md §4.5): one person signs in with their
// own Slack account in the browser, so the hub can put drafted answers in
// their own message box. OAuth 2.0 authorization code with PKCE and the
// Slack app's own client ID and secret; the endpoints come from the
// metadata of Slack's MCP server; the browser comes back to a loopback
// callback, or (for a redirect URL this command cannot listen on) the
// person pastes the address it went to. Only a Slack user in
// hub.slack.allowed_users is kept. The user token is stored in
// ~/.itervox/hub/.env as ITERVOX_SLACK_USER_TOKEN_<user ID> (0600, the
// `itervox secret` code path), never in settings or logs, and is never
// printed; disconnect removes it and revokes it with Slack.

// Keys in ~/.itervox/hub/.env for personal drafts.
const (
	slackClientIDKey     = "ITERVOX_SLACK_CLIENT_ID"
	slackClientSecretKey = "ITERVOX_SLACK_CLIENT_SECRET"
	slackUserTokenPrefix = "ITERVOX_SLACK_USER_TOKEN_"
)

// defaultSlackRedirectURL is connect's redirect URL unless --redirect-url
// names another; the Slack app must list it (OAuth & Permissions >
// Redirect URLs).
const defaultSlackRedirectURL = "http://localhost:53147/slack/callback"

// Seams tests replace: where Slack is, how the browser opens, how long a
// sign-in may take.
var (
	slackMCPURL      = slack.DefaultMCPURL
	slackAPIBase     = slack.DefaultAPIBase
	slackOpenBrowser = openInBrowser
	slackSignInWait  = 5 * time.Minute
)

// slackUserTokenKey is the hub secrets file key of a person's sign-in.
func slackUserTokenKey(user string) string { return slackUserTokenPrefix + user }

// slackClientIDRe is a Slack app's client ID (digits, a dot, digits).
var slackClientIDRe = regexp.MustCompile(`^[0-9]{1,30}\.[0-9]{1,30}$`)

// oauthCodeRe is an OAuth error code safe to print.
var oauthCodeRe = regexp.MustCompile(`^[a-z_]{1,64}$`)

// hubSlackConnect runs `itervox hub slack connect`.
func hubSlackConnect(args []string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("hub slack connect", flag.ContinueOnError)
	fs.SetOutput(errOut)
	redirect := fs.String("redirect-url", defaultSlackRedirectURL,
		"the redirect URL listed in the Slack app (OAuth & Permissions > Redirect URLs); http on localhost is served here, anything else is pasted back")
	scopes := fs.String("scopes", strings.Join(slack.PersonalUserScopes, ","), "the user scopes to ask for, comma-separated")
	noBrowser := fs.Bool("no-browser", false, "print the sign-in address without opening the browser")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(errOut, hubSlackUsage)
		return 2
	}
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(errOut, "itervox hub slack connect: "+format+"\n", a...)
		return 1
	}
	redirectURL, listen, err := parseSlackRedirect(*redirect)
	if err != nil {
		return fail("%v", err)
	}
	sc, err := hubSlackUserLayer()
	if err != nil {
		return fail("%v", err)
	}
	allowed := anyStrings(sc["allowed_users"])
	if len(allowed) == 0 {
		return fail("hub.slack.allowed_users (in %s) is empty, so nobody may sign in", config.UserSettingsPath())
	}
	envPath, err := hubEnvPath()
	if err != nil {
		return fail("%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(envPath), 0o700); err != nil {
		return fail("%v", err)
	}
	rd := bufio.NewReader(in)
	clientID, clientSecret, fresh, err := slackClientCredentials(rd, out, errOut)
	if err != nil {
		return fail("%v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), slackSignInWait+2*time.Minute)
	defer cancel()
	hc := &http.Client{Timeout: 20 * time.Second}
	endpoints, err := slack.DiscoverOAuth(ctx, hc, slackMCPURL)
	if err != nil {
		return fail("%v", err)
	}
	verifier, challenge, err := slack.NewPKCE()
	if err != nil {
		return fail("%v", err)
	}
	state, err := slack.NewState()
	if err != nil {
		return fail("%v", err)
	}
	authURL := endpoints.AuthorizeURL(clientID, *redirect, state, challenge, splitIDs(*scopes))
	var code string
	if listen {
		code, err = slackSignInLoopback(ctx, redirectURL, state, authURL, *noBrowser, out)
	} else {
		code, err = slackSignInPaste(redirectURL, state, authURL, *noBrowser, rd, out)
	}
	if err != nil {
		return fail("%v", err)
	}
	tok, err := endpoints.ExchangeCode(ctx, hc, clientID, clientSecret, code, *redirect, verifier)
	if err != nil {
		return fail("%v; nothing saved", err)
	}
	logging.RegisterSecret(string(tok.Token))
	revoke := func() string {
		if slack.RevokeToken(ctx, hc, endpoints, slackAPIBase, clientID, clientSecret, tok.Token) != nil {
			return "; revoke Itervox's access in Slack yourself"
		}
		return ", and the sign-in was revoked"
	}
	user := tok.UserID
	if user == "" {
		if user, err = slack.AuthTest(ctx, hc, slackAPIBase, tok.Token); err != nil {
			return fail("could not tell which Slack user signed in (%v); nothing saved%s", err, revoke())
		}
	}
	if !slices.Contains(allowed, user) {
		return fail("Slack user %s is not in hub.slack.allowed_users: nothing saved%s", user, revoke())
	}
	if err := setEnvSecret(envPath, slackUserTokenKey(user), string(tok.Token), true); err != nil {
		return fail("could not save the sign-in: %v%s", err, revoke())
	}
	if fresh {
		for k, v := range map[string]string{slackClientIDKey: clientID, slackClientSecretKey: string(clientSecret)} {
			if err := setEnvSecret(envPath, k, v, true); err != nil {
				return fail("%v", err)
			}
		}
	}
	_, _ = fmt.Fprintf(out, "Signed in as %s. Saved %s to %s (value not shown).\n", user, slackUserTokenKey(user), envPath)
	if tok.ExpiresIn > 0 {
		_, _ = fmt.Fprintf(out, "Slack's sign-in ends in %s (token rotation is on for the app): connect again then, or turn token rotation off.\n",
			(time.Duration(tok.ExpiresIn) * time.Second).String())
	}
	if err := slack.CheckDraftTool(ctx, hc, slackMCPURL, tok.Token); err != nil {
		_, _ = fmt.Fprintf(out, "Warning: %s. Until that is fixed, drafted answers are posted as a ready-to-send reply in the thread.\n",
			slackDraftToolProblem(slack.MCPOutcome(err)))
	} else {
		_, _ = fmt.Fprintf(out, "Slack's MCP server lists %s: drafted answers will open in your own message box.\n", slack.DraftToolName)
	}
	if d, _ := sc["drafts"].(string); d != config.HubSlackDraftsPersonal {
		_, _ = fmt.Fprintln(out, `hub.slack.drafts is not "personal": set it, then restart the daemon that serves the hub.`)
	}
	return 0
}

// slackDraftToolProblem explains a CheckDraftTool outcome.
func slackDraftToolProblem(outcome string) string {
	switch outcome {
	case "token_rejected":
		return "Slack's MCP server refused the sign-in"
	case "forbidden":
		return "Slack's MCP server is off for this app or blocked by the workspace (Agents & AI Apps)"
	case "tool_missing", "missing_scope":
		return "Slack's MCP server does not offer " + slack.DraftToolName + " to this sign-in (check the user scopes; connect --scopes)"
	}
	return "Slack's MCP server could not be reached"
}

// parseSlackRedirect checks the redirect URL: http on a loopback host with
// a port is served by this command (listen true); anything else is pasted
// back by the person.
func parseSlackRedirect(raw string) (*url.URL, bool, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, false, errors.New("--redirect-url must be an http(s) URL without a query")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	return u, u.Scheme == "http" && loopback && u.Port() != "", nil
}

// slackClientCredentials reads the Slack app's client ID and secret from
// ~/.itervox/hub/.env, or asks for them (fresh: save them once the
// sign-in has worked).
func slackClientCredentials(rd *bufio.Reader, out, errOut io.Writer) (string, slack.Secret, bool, error) {
	env := readHubEnv()
	id, secret := strings.TrimSpace(env[slackClientIDKey]), strings.TrimSpace(env[slackClientSecretKey])
	if id != "" && secret != "" {
		logging.RegisterSecret(secret)
		return id, slack.Secret(secret), false, nil
	}
	_, _ = fmt.Fprintln(out, "The Slack app's client ID and secret are at api.slack.com/apps > your app > Basic Information > App Credentials.")
	if id == "" {
		id = readLine("Client ID", rd, out)
	}
	if !slackClientIDRe.MatchString(id) {
		return "", "", false, errors.New("that is not a Slack client ID (digits.digits); nothing saved")
	}
	if secret == "" {
		v, err := readHidden("Client secret", rd, errOut)
		if err != nil {
			return "", "", false, err
		}
		secret = v
	}
	logging.RegisterSecret(secret)
	return id, slack.Secret(secret), true, nil
}

// slackShowSignIn prints the sign-in address and opens it.
func slackShowSignIn(authURL string, noBrowser bool, out io.Writer) {
	_, _ = fmt.Fprintf(out, "Sign in with your own Slack account to get drafted answers in your message box:\n\n  %s\n\n", authURL)
	if noBrowser {
		return
	}
	if err := slackOpenBrowser(authURL); err != nil {
		_, _ = fmt.Fprintf(out, "Could not open a browser (%v): open the address above yourself.\n", err)
		return
	}
	_, _ = fmt.Fprintln(out, "Opened it in your browser; waiting for Slack...")
}

var errSlackState = errors.New("the sign-in answer is not for this sign-in (its state differs)")

// slackCallbackCode reads the redirect's query: the code, or Slack's
// refusal.
func slackCallbackCode(q url.Values, state string) (string, error) {
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", errSlackState
	}
	if e := q.Get("error"); e != "" {
		if !oauthCodeRe.MatchString(e) {
			e = "an error"
		}
		return "", fmt.Errorf("the sign-in was not allowed (Slack answered %s); nothing saved", e)
	}
	code := q.Get("code")
	if code == "" {
		return "", errors.New("the sign-in answer has no code; nothing saved")
	}
	return code, nil
}

// slackSignInLoopback serves the redirect URL's path on its loopback host
// and port until the browser comes back with the code.
func slackSignInLoopback(ctx context.Context, redirect *url.URL, state, authURL string, noBrowser bool, out io.Writer) (string, error) {
	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)
	path := redirect.Path
	if path == "" {
		path = "/"
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		code, err := slackCallbackCode(r.URL.Query(), state)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if errors.Is(err, errSlackState) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintln(w, "This is not the sign-in Itervox started.")
			return
		}
		select {
		case results <- result{code, err}:
		default: // only the first answer counts
		}
		if err != nil {
			_, _ = fmt.Fprintln(w, "The Slack sign-in did not finish. You can close this tab.")
			return
		}
		_, _ = fmt.Fprintln(w, "Signed in to Slack for Itervox. You can close this tab and go back to the terminal.")
	})
	host := redirect.Hostname()
	hosts := []string{host}
	if host == "localhost" {
		hosts = []string{"127.0.0.1", "::1"} // a browser may try either
	}
	var servers []*http.Server
	defer func() {
		for _, srv := range servers {
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = srv.Shutdown(sctx)
			cancel()
		}
	}()
	for i, h := range hosts {
		ln, err := net.Listen("tcp", net.JoinHostPort(h, redirect.Port()))
		if err != nil {
			if i == 0 {
				return "", fmt.Errorf("cannot listen on %s for the sign-in (%v): is another connect running? Or pass --redirect-url", redirect.Host, err)
			}
			continue // no IPv6 loopback here
		}
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, srv)
		go func() {
			defer orchestrator.RecoverGoroutine("slack-connect-callback", "", nil)
			_ = srv.Serve(ln)
		}()
	}
	slackShowSignIn(authURL, noBrowser, out)
	wait := time.NewTimer(slackSignInWait)
	defer wait.Stop()
	select {
	case r := <-results:
		return r.code, r.err
	case <-wait.C:
		return "", errors.New("no sign-in came back in time; nothing saved")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// slackSignInPaste waits for the person to paste the address the browser
// went to after the sign-in.
func slackSignInPaste(redirect *url.URL, state, authURL string, noBrowser bool, rd *bufio.Reader, out io.Writer) (string, error) {
	slackShowSignIn(authURL, noBrowser, out)
	_, _ = fmt.Fprintf(out, "After you allow access, your browser goes to %s (the page may not load).\nCopy the whole address from the address bar and paste it here.\n", redirect.String())
	line := readLine("Address", rd, out)
	u, err := url.Parse(line)
	if err != nil || line == "" {
		return "", errors.New("that is not the address the browser went to; nothing saved")
	}
	return slackCallbackCode(u.Query(), state)
}

// hubSlackDisconnect runs `itervox hub slack disconnect`: it removes a
// person's sign-in from ~/.itervox/hub/.env and revokes it with Slack.
func hubSlackDisconnect(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("hub slack disconnect", flag.ContinueOnError)
	fs.SetOutput(errOut)
	userFlag := fs.String("user", "", "the Slack user ID to sign out (needed when several people signed in)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(errOut, hubSlackUsage)
		return 2
	}
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(errOut, "itervox hub slack disconnect: "+format+"\n", a...)
		return 1
	}
	envPath, err := hubEnvPath()
	if err != nil {
		return fail("%v", err)
	}
	signedIn := hubSlackUserTokens()
	user := *userFlag
	if user == "" {
		users := make([]string, 0, len(signedIn))
		for u := range signedIn {
			users = append(users, u)
		}
		slices.Sort(users)
		switch len(users) {
		case 0:
			_, _ = fmt.Fprintln(out, "Nobody is signed in to Slack for personal drafts.")
			return 0
		case 1:
			user = users[0]
		default:
			return fail("several people are signed in (%s): name one with --user", strings.Join(users, ", "))
		}
	}
	tok, ok := signedIn[user]
	if !ok {
		return fail("%s is not signed in", user)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	hc := &http.Client{Timeout: 20 * time.Second}
	env := readHubEnv()
	clientID, clientSecret := strings.TrimSpace(env[slackClientIDKey]), slack.Secret(strings.TrimSpace(env[slackClientSecretKey]))
	endpoints, derr := slack.DiscoverOAuth(ctx, hc, slackMCPURL)
	if derr != nil || clientID == "" || clientSecret == "" {
		endpoints = slack.OAuthEndpoints{} // auth.revoke needs only the token
	}
	revokeErr := slack.RevokeToken(ctx, hc, endpoints, slackAPIBase, clientID, clientSecret, tok)
	if err := unsetEnvSecret(envPath, slackUserTokenKey(user)); err != nil {
		return fail("%v", err)
	}
	_, _ = fmt.Fprintf(out, "Signed out %s: removed %s from %s.\n", user, slackUserTokenKey(user), envPath)
	if revokeErr != nil {
		_, _ = fmt.Fprintf(out, "Could not revoke the sign-in with Slack (%v): remove Itervox's access in Slack yourself.\n", revokeErr)
	} else {
		_, _ = fmt.Fprintln(out, "Revoked it with Slack.")
	}
	return 0
}
