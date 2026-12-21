package slack

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Sign-in for a person's own drafts (`itervox hub slack connect`): OAuth
// 2.0 authorization code with PKCE (S256) and the Slack app's own client
// ID and secret (a confidential client: Slack's MCP server has no dynamic
// client registration). The endpoints come from the MCP server's metadata
// (RFC 9728, then RFC 8414), and each must be https on slack.com (or a
// loopback server, in tests), so the client secret, the code and the token
// never go anywhere else. Errors carry Slack's error code at most, never a
// response body or a token.

// oauthResponseLimit bounds a metadata or token response.
const oauthResponseLimit = 256 * 1024

// oauthTimeout bounds one sign-in request.
const oauthTimeout = 15 * time.Second

// OAuthEndpoints is what a sign-in uses, read from Slack's metadata.
type OAuthEndpoints struct {
	// Resource is the MCP server, sent as the resource parameter.
	Resource string
	// Authorization, Token and Revocation are the endpoints; Revocation is
	// "" when the metadata names none.
	Authorization string
	Token         string
	Revocation    string
	// Scopes are the scopes the metadata lists (scopes_supported), if any.
	Scopes []string
	// AuthMethods are the token endpoint's client authentication methods.
	AuthMethods []string
}

// loopbackHost reports whether host is 127.0.0.1, ::1 or localhost.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// slackEndpoint reports whether raw may receive the client secret, a code
// or a token: https on slack.com or a subdomain, or a loopback test server.
func slackEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if loopbackHost(host) {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	return u.Scheme == "https" && (host == "slack.com" || strings.HasSuffix(host, ".slack.com"))
}

// getJSON reads a metadata document.
func getJSON(ctx context.Context, hc *http.Client, raw string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return scrubURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, oauthResponseLimit)).Decode(out)
}

// wellKnown is RFC 8414's (and RFC 9728's) metadata URL of base: the
// well-known path inserted between the host and base's own path.
func wellKnown(base *url.URL, name string) string {
	return base.Scheme + "://" + base.Host + "/.well-known/" + name + strings.TrimSuffix(base.Path, "/")
}

// DiscoverOAuth reads the protected-resource metadata of the MCP server
// at mcpURL, then its authorization server's metadata, and returns the
// endpoints. It fails when an endpoint is missing or not on slack.com, or
// the server does not do PKCE with S256.
func DiscoverOAuth(ctx context.Context, hc *http.Client, mcpURL string) (OAuthEndpoints, error) {
	mcp, err := url.Parse(mcpURL)
	if err != nil || mcp.Host == "" || (mcp.Scheme != "https" && mcp.Scheme != "http") {
		return OAuthEndpoints{}, errors.New("slack: the MCP server URL is not an http(s) URL")
	}
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	origin := &url.URL{Scheme: mcp.Scheme, Host: mcp.Host}
	found := false
	for _, u := range slices.Compact([]string{wellKnown(mcp, "oauth-protected-resource"), wellKnown(origin, "oauth-protected-resource")}) {
		if getJSON(ctx, hc, u, &prm) == nil {
			found = true
			break
		}
	}
	servers := []string{}
	if found {
		servers = append(servers, prm.AuthorizationServers...)
	}
	servers = append(servers, origin.String()) // MCP's fallback: the server's own origin
	var asm struct {
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		RevocationEndpoint    string   `json:"revocation_endpoint"`
		ScopesSupported       []string `json:"scopes_supported"`
		AuthMethods           []string `json:"token_endpoint_auth_methods_supported"`
		PKCEMethods           []string `json:"code_challenge_methods_supported"`
	}
	read := false
	for _, s := range slices.Compact(servers) {
		as, err := url.Parse(s)
		if err != nil || as.Host == "" {
			continue
		}
		if getJSON(ctx, hc, wellKnown(as, "oauth-authorization-server"), &asm) == nil {
			read = true
			break
		}
	}
	if !read {
		return OAuthEndpoints{}, errors.New("slack: could not read the MCP server's OAuth metadata")
	}
	if !slackEndpoint(asm.AuthorizationEndpoint) || !slackEndpoint(asm.TokenEndpoint) {
		return OAuthEndpoints{}, errors.New("slack: the OAuth metadata names no authorization or token endpoint on slack.com")
	}
	if len(asm.PKCEMethods) > 0 && !slices.Contains(asm.PKCEMethods, "S256") {
		return OAuthEndpoints{}, errors.New("slack: the authorization server does not support PKCE with S256")
	}
	e := OAuthEndpoints{
		Resource: mcpURL, Authorization: asm.AuthorizationEndpoint, Token: asm.TokenEndpoint,
		Scopes: prm.ScopesSupported, AuthMethods: asm.AuthMethods,
	}
	if found && prm.Resource != "" {
		e.Resource = prm.Resource
	}
	if len(e.Scopes) == 0 {
		e.Scopes = asm.ScopesSupported
	}
	if slackEndpoint(asm.RevocationEndpoint) {
		e.Revocation = asm.RevocationEndpoint
	}
	return e, nil
}

// randomString is n random bytes, base64url without padding.
func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("slack: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewPKCE returns a PKCE code verifier and its S256 challenge (RFC 7636).
func NewPKCE() (verifier, challenge string, err error) {
	if verifier, err = randomString(32); err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// NewState returns a random OAuth state value.
func NewState() (string, error) { return randomString(24) }

// AuthorizeURL is the address that starts the sign-in in the browser.
func (e OAuthEndpoints) AuthorizeURL(clientID, redirectURI, state, challenge string, scopes []string) string {
	u, err := url.Parse(e.Authorization)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	if e.Resource != "" {
		q.Set("resource", e.Resource)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// UserToken is a person's sign-in: their user token and who they are.
type UserToken struct {
	Token Secret
	// UserID is the Slack user the token belongs to ("" when the answer
	// did not say: ask AuthTest).
	UserID string
	// ExpiresIn is the token's lifetime in seconds (0: it does not
	// expire). A refresh token is not kept: sign in again when it ends.
	ExpiresIn int
}

// postForm POSTs form to an OAuth endpoint with the client's credentials
// (HTTP Basic unless the metadata lists only client_secret_post) and
// decodes the JSON answer into out. An error carries Slack's error code at
// most.
func (e OAuthEndpoints) postForm(ctx context.Context, hc *http.Client, endpoint string, form url.Values, clientID string, clientSecret Secret, out any) (int, error) {
	basic := len(e.AuthMethods) == 0 || slices.Contains(e.AuthMethods, "client_secret_basic")
	if !basic {
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret.reveal())
	}
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, errors.New("slack: bad OAuth request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret.reveal()))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("slack: OAuth request: %w", scrubURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, oauthResponseLimit))
	if err != nil {
		return resp.StatusCode, errors.New("slack: could not read the OAuth answer")
	}
	if out != nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	return resp.StatusCode, nil
}

// ExchangeCode trades the authorization code for the person's token. A
// bot token is refused: a sign-in is a person's.
func (e OAuthEndpoints) ExchangeCode(ctx context.Context, hc *http.Client, clientID string, clientSecret Secret, code, redirectURI, verifier string) (UserToken, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"code_verifier": {verifier}, "client_id": {clientID},
	}
	if e.Resource != "" {
		form.Set("resource", e.Resource)
	}
	var out struct {
		OK          *bool  `json:"ok"`
		Error       string `json:"error"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		UserID      string `json:"user_id"`
		AuthedUser  struct {
			ID          string `json:"id"`
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		} `json:"authed_user"`
	}
	status, err := e.postForm(ctx, hc, e.Token, form, clientID, clientSecret, &out)
	if err != nil {
		return UserToken{}, err
	}
	if out.Error != "" || (out.OK != nil && !*out.OK) {
		return UserToken{}, fmt.Errorf("slack: the token request was refused: %s", safeCode(out.Error))
	}
	if status != http.StatusOK {
		return UserToken{}, fmt.Errorf("slack: the token request failed (HTTP %d)", status)
	}
	t := UserToken{Token: Secret(out.AuthedUser.AccessToken), UserID: out.AuthedUser.ID, ExpiresIn: out.AuthedUser.ExpiresIn}
	if t.Token == "" {
		t.Token, t.ExpiresIn = Secret(out.AccessToken), out.ExpiresIn
	}
	if t.UserID == "" {
		t.UserID = out.UserID
	}
	switch {
	case t.Token == "":
		return UserToken{}, errors.New("slack: the token answer holds no user token")
	case strings.HasPrefix(string(t.Token), BotTokenPrefix):
		return UserToken{}, errors.New("slack: the sign-in returned a bot token, not a user token")
	case t.UserID != "" && !ValidID(t.UserID):
		return UserToken{}, errors.New("slack: the token answer names no valid Slack user")
	}
	return t, nil
}

// AuthTest asks Slack's Web API (auth.test) who token belongs to.
func AuthTest(ctx context.Context, hc *http.Client, apiBase string, token Secret) (userID string, err error) {
	base, err := apiBaseURL(apiBase)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	var out struct {
		UserID string `json:"user_id"`
	}
	if err := apiCall(ctx, hc, base, "auth.test", token, map[string]any{}, &out); err != nil {
		return "", err
	}
	if !ValidID(out.UserID) {
		return "", errors.New("slack: auth.test named no Slack user")
	}
	return out.UserID, nil
}

// RevokeToken revokes a person's token: at the metadata's revocation
// endpoint (RFC 7009) when it names one, else with Slack's auth.revoke. A
// token Slack already refuses counts as revoked.
func RevokeToken(ctx context.Context, hc *http.Client, e OAuthEndpoints, apiBase, clientID string, clientSecret, token Secret) error {
	if e.Revocation != "" {
		form := url.Values{"token": {token.reveal()}, "token_type_hint": {"access_token"}}
		status, err := e.postForm(ctx, hc, e.Revocation, form, clientID, clientSecret, nil)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("slack: the revocation endpoint answered HTTP %d", status)
		}
		return nil
	}
	base, err := apiBaseURL(apiBase)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	err = apiCall(ctx, hc, base, "auth.revoke", token, map[string]any{}, nil)
	var ae *apiError
	if errors.As(err, &ae) && slices.Contains([]string{"invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive"}, ae.code) {
		return nil
	}
	return err
}
