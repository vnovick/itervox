package slack

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testClientID     = "1111.2222"
	testClientSecret = "client-secret-canary-0123456789abcdef"
)

// fakeOAuth is a fake of the MCP server's OAuth metadata and Slack's
// token, auth.test and auth.revoke endpoints on one loopback server.
type fakeOAuth struct {
	ts *httptest.Server

	mu sync.Mutex
	// challenge is the PKCE challenge the next code was issued for.
	challenge string
	// metadata overrides the authorization server metadata.
	metadata map[string]any
	// revocation adds a revocation endpoint to the metadata.
	revocation bool
	// tokenAnswer overrides the token endpoint's answer.
	tokenAnswer map[string]any
	revoked     []string
	forms       []url.Values
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	t.Helper()
	f := &fakeOAuth{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		writeAPI(w, map[string]any{"resource": f.ts.URL + "/mcp", "authorization_servers": []string{f.ts.URL},
			"scopes_supported": []string{"chat:write", "search:read.public"}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.metadata != nil {
			writeAPI(w, f.metadata)
			return
		}
		m := map[string]any{
			"issuer": f.ts.URL, "authorization_endpoint": f.ts.URL + "/oauth/v2_user/authorize",
			"token_endpoint": f.ts.URL + "/api/oauth.v2.user.access", "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		}
		if f.revocation {
			m["revocation_endpoint"] = f.ts.URL + "/oauth/revoke"
		}
		writeAPI(w, m)
	})
	mux.HandleFunc("POST /api/oauth.v2.user.access", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = r.ParseForm()
		f.forms = append(f.forms, r.PostForm)
		id, secret, _ := r.BasicAuth()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		switch {
		case id != testClientID || secret != testClientSecret:
			writeAPI(w, map[string]any{"ok": false, "error": "invalid_client_id"})
		case r.PostForm.Get("code") != "good-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge:
			writeAPI(w, map[string]any{"ok": false, "error": "invalid_code"})
		case f.tokenAnswer != nil:
			writeAPI(w, f.tokenAnswer)
		default:
			writeAPI(w, map[string]any{"ok": true, "access_token": testUserToken, "token_type": "user",
				"authed_user": map[string]any{"id": "U0ALLOWED", "scope": "chat:write"}, "team": map[string]any{"id": "T0TEAM"}})
		}
	})
	mux.HandleFunc("POST /api/auth.test", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + testUserToken:
			writeAPI(w, map[string]any{"ok": true, "user_id": "U0ALLOWED", "team_id": "T0TEAM"})
		case "Bearer " + testOutsiderToken:
			writeAPI(w, map[string]any{"ok": true, "user_id": "U0OUTSIDER", "team_id": "T0TEAM"})
		default:
			writeAPI(w, map[string]any{"ok": false, "error": "invalid_auth"})
		}
	})
	revoke := func(w http.ResponseWriter, token string) {
		f.mu.Lock()
		f.revoked = append(f.revoked, token)
		f.mu.Unlock()
		writeAPI(w, map[string]any{"ok": true, "revoked": true})
	}
	mux.HandleFunc("POST /api/auth.revoke", func(w http.ResponseWriter, r *http.Request) {
		revoke(w, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		_ = r.ParseForm()
		if id != testClientID || secret != testClientSecret {
			http.Error(w, "bad client", http.StatusUnauthorized)
			return
		}
		revoke(w, r.PostForm.Get("token"))
	})
	f.ts = httptest.NewServer(mux)
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeOAuth) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// TestOAuthDiscoveryReadsTheMetadata: the endpoints come from the
// protected-resource metadata and its authorization server's metadata.
func TestOAuthDiscoveryReadsTheMetadata(t *testing.T) {
	f := newFakeOAuth(t)
	e, err := DiscoverOAuth(t.Context(), testHTTP(), f.ts.URL+"/mcp")
	require.NoError(t, err)
	assert.Equal(t, OAuthEndpoints{
		Resource: f.ts.URL + "/mcp", Authorization: f.ts.URL + "/oauth/v2_user/authorize",
		Token: f.ts.URL + "/api/oauth.v2.user.access", Scopes: []string{"chat:write", "search:read.public"},
		AuthMethods: []string{"client_secret_basic", "client_secret_post"},
	}, e)

	u, err := url.Parse(e.AuthorizeURL(testClientID, "http://localhost:53147/slack/callback", "st4te", "ch4llenge", []string{"chat:write"}))
	require.NoError(t, err)
	q := u.Query()
	assert.Equal(t, "/oauth/v2_user/authorize", u.Path)
	for k, v := range map[string]string{
		"response_type": "code", "client_id": testClientID, "redirect_uri": "http://localhost:53147/slack/callback",
		"state": "st4te", "code_challenge": "ch4llenge", "code_challenge_method": "S256", "scope": "chat:write",
		"resource": f.ts.URL + "/mcp",
	} {
		assert.Equal(t, v, q.Get(k), k)
	}
	assert.NotContains(t, u.String(), testClientSecret, "the secret never goes to the browser")
}

// TestOAuthDiscoveryFailsClosed: endpoints off slack.com, a server
// without PKCE S256, or no metadata at all end the sign-in before the
// client secret is sent anywhere.
func TestOAuthDiscoveryFailsClosed(t *testing.T) {
	f := newFakeOAuth(t)
	f.set(func() {
		f.metadata = map[string]any{"authorization_endpoint": "https://slack.example.net/authorize",
			"token_endpoint": "https://slack.example.net/token"}
	})
	_, err := DiscoverOAuth(t.Context(), testHTTP(), f.ts.URL+"/mcp")
	assert.ErrorContains(t, err, "slack.com")
	f.set(func() {
		f.metadata = map[string]any{"authorization_endpoint": f.ts.URL + "/a", "token_endpoint": f.ts.URL + "/t",
			"code_challenge_methods_supported": []string{"plain"}}
	})
	_, err = DiscoverOAuth(t.Context(), testHTTP(), f.ts.URL+"/mcp")
	assert.ErrorContains(t, err, "PKCE")
	_, err = DiscoverOAuth(t.Context(), testHTTP(), "http://127.0.0.1:1/mcp")
	assert.ErrorContains(t, err, "metadata")

	assert.True(t, slackEndpoint("https://slack.com/api/oauth.v2.user.access"))
	assert.True(t, slackEndpoint("https://mcp.slack.com/token"))
	for _, bad := range []string{"http://slack.com/api/x", "https://slack.com.example.net/x", "https://evilslack.com/x",
		"https://user@slack.com/x", "ftp://127.0.0.1/x"} {
		assert.False(t, slackEndpoint(bad), bad)
	}
}

// TestOAuthCodeExchange: the code, the PKCE verifier and the client's
// credentials (HTTP Basic) buy the person's user token; Slack's refusal
// is its error code only; a bot token is never taken as a sign-in.
func TestOAuthCodeExchange(t *testing.T) {
	f := newFakeOAuth(t)
	e, err := DiscoverOAuth(t.Context(), testHTTP(), f.ts.URL+"/mcp")
	require.NoError(t, err)
	verifier, challenge, err := NewPKCE()
	require.NoError(t, err)
	assert.Len(t, verifier, 43)
	f.set(func() { f.challenge = challenge })

	tok, err := e.ExchangeCode(t.Context(), testHTTP(), testClientID, testClientSecret, "good-code", "http://localhost:1/cb", verifier)
	require.NoError(t, err)
	assert.Equal(t, UserToken{Token: testUserToken, UserID: "U0ALLOWED"}, tok)
	f.mu.Lock()
	form := f.forms[0]
	f.mu.Unlock()
	assert.Equal(t, "authorization_code", form.Get("grant_type"))
	assert.Equal(t, "http://localhost:1/cb", form.Get("redirect_uri"))
	assert.Equal(t, f.ts.URL+"/mcp", form.Get("resource"))
	assert.Empty(t, form.Get("client_secret"), "the secret goes in the Authorization header")

	_, err = e.ExchangeCode(t.Context(), testHTTP(), testClientID, testClientSecret, "good-code", "http://localhost:1/cb", "another-verifier-0000000000000000000000000")
	require.EqualError(t, err, "slack: the token request was refused: invalid_code")
	_, err = e.ExchangeCode(t.Context(), testHTTP(), testClientID, "wrong-secret", "good-code", "http://localhost:1/cb", verifier)
	require.EqualError(t, err, "slack: the token request was refused: invalid_client_id")

	f.set(func() {
		f.tokenAnswer = map[string]any{"ok": true, "access_token": testBotToken, "token_type": "bot"}
	})
	_, err = e.ExchangeCode(t.Context(), testHTTP(), testClientID, testClientSecret, "good-code", "http://localhost:1/cb", verifier)
	require.ErrorContains(t, err, "bot token")
	assert.NotContains(t, err.Error(), testBotToken)

	f.set(func() {
		f.tokenAnswer = map[string]any{"ok": false, "error": "invalid_grant " + testUserToken}
	})
	_, err = e.ExchangeCode(t.Context(), testHTTP(), testClientID, testClientSecret, "good-code", "http://localhost:1/cb", verifier)
	require.EqualError(t, err, "slack: the token request was refused: unknown_error", "only a code-shaped error is repeated")
}

// TestOAuthRevokeAndAuthTest: auth.test names the token's user; a token
// is revoked at the metadata's revocation endpoint, else with auth.revoke.
func TestOAuthRevokeAndAuthTest(t *testing.T) {
	f := newFakeOAuth(t)
	user, err := AuthTest(t.Context(), testHTTP(), f.ts.URL+"/api/", testOutsiderToken)
	require.NoError(t, err)
	assert.Equal(t, "U0OUTSIDER", user)
	_, err = AuthTest(t.Context(), testHTTP(), f.ts.URL+"/api/", "xoxp"+"-1-unknown-000000000000")
	require.Error(t, err)

	e, err := DiscoverOAuth(t.Context(), testHTTP(), f.ts.URL+"/mcp")
	require.NoError(t, err)
	require.NoError(t, RevokeToken(t.Context(), testHTTP(), e, f.ts.URL+"/api/", testClientID, testClientSecret, testUserToken))
	f.set(func() { f.revocation = true })
	e, err = DiscoverOAuth(t.Context(), testHTTP(), f.ts.URL+"/mcp")
	require.NoError(t, err)
	assert.Equal(t, f.ts.URL+"/oauth/revoke", e.Revocation)
	require.NoError(t, RevokeToken(t.Context(), testHTTP(), e, f.ts.URL+"/api/", testClientID, testClientSecret, testSecondToken))
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, []string{testUserToken, testSecondToken}, f.revoked)
}
