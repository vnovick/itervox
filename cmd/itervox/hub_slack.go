package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/hub"
	"github.com/vnovick/itervox/internal/hub/slack"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/workspace"
)

// The hub's Slack channel (#230) in the daemon, and `itervox hub slack`.
//
// The tokens are secrets, not settings: they live in ~/.itervox/hub/.env
// (0600, written by `itervox hub slack setup` or `itervox secret set KEY
// --hub`), are registered for log redaction the moment they are read and
// are never printed. hub.slack.* are load-time settings of the daemon that
// serves the hub (usually the user layer, ~/.itervox/settings.jsonc).
// With hub.slack.drafts: personal, each person's own user token
// (`itervox hub slack connect`, hub_slack_connect.go) lives there too, as
// ITERVOX_SLACK_USER_TOKEN_<Slack user ID>, and the daemon reads them
// again for every drafted answer.

// Environment keys of the Slack tokens in ~/.itervox/hub/.env (or the
// daemon's environment).
const (
	slackAppTokenKey = "ITERVOX_SLACK_APP_TOKEN"
	slackBotTokenKey = "ITERVOX_SLACK_BOT_TOKEN"
)

// hubSlackKeyFile is the hub-local signing key of Slack actions.
const hubSlackKeyFile = "slack_actions.key"

// hubEnvPath is ~/.itervox/hub/.env, the hub's own secrets file.
func hubEnvPath() (string, error) {
	dir, err := hubStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ".env"), nil
}

// readHubEnv reads ~/.itervox/hub/.env (nil when it is missing or does
// not parse; the parse error is never logged: it quotes the file).
func readHubEnv() map[string]string {
	path, err := hubEnvPath()
	if err != nil {
		return nil
	}
	m, err := godotenv.Read(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("hub: slack: the hub secrets file does not parse", "path", path)
		}
		return nil
	}
	return m
}

// hubSlackUserTokens are the signed-in people's user tokens in
// ~/.itervox/hub/.env, by Slack user ID, each registered for redaction.
// The daemon's Slack channel calls it for every drafted answer, so a
// connect or disconnect applies without a restart.
func hubSlackUserTokens() map[string]slack.Secret {
	out := map[string]slack.Secret{}
	for k, v := range readHubEnv() {
		user, ok := strings.CutPrefix(k, slackUserTokenPrefix)
		if v = strings.TrimSpace(v); !ok || v == "" || !slack.ValidID(user) {
			continue
		}
		logging.RegisterSecret(v)
		out[user] = slack.Secret(v)
	}
	return out
}

// hubSlackTokens reads the Slack tokens: ~/.itervox/hub/.env first, then
// the process environment. Both are registered for redaction.
func hubSlackTokens() (app, bot string) {
	file := readHubEnv()
	get := func(k string) string {
		v := strings.TrimSpace(file[k])
		if v == "" {
			v = strings.TrimSpace(os.Getenv(k))
		}
		if v != "" {
			logging.RegisterSecret(v)
		}
		return v
	}
	return get(slackAppTokenKey), get(slackBotTokenKey)
}

// hubChannels builds the notification channels set up besides desktop:
// Slack when hub.slack.enabled and both tokens are present. A problem is
// logged (never a token) and leaves Slack out; the hub runs anyway.
func hubChannels(cfg *config.Config, stateDir string) []hub.Channel {
	sc := cfg.Hub.Slack
	if !sc.Enabled {
		return nil
	}
	app, bot := hubSlackTokens()
	if app == "" || bot == "" {
		slog.Warn("hub: slack: hub.slack.enabled is set but a token is missing; run `itervox hub slack setup`")
		return nil
	}
	ch, err := slack.New(hubSlackChannelConfig(sc, app, bot, stateDir))
	if err != nil {
		slog.Warn("hub: slack: not started", "error", err)
		return nil
	}
	if len(sc.AllowedUsers) == 0 {
		slog.Info("hub: slack: hub.slack.allowed_users is empty, so Slack messages are alerts only")
	}
	if sc.Drafts == config.HubSlackDraftsPersonal {
		slog.Info("hub: slack: drafted answers go to signed-in people's own message boxes (itervox hub slack connect)",
			"signed_in", len(hubSlackUserTokens()))
	}
	return []hub.Channel{ch}
}

// hubSlackThreadHookEnv is how this daemon's hooks find their issue's
// Slack thread (#376): with hub.slack.thread_per_issue, the thread the hub
// stored for this workflow's issue (~/.itervox/hub/slack_threads.json),
// read as each hook starts. Nil when threads are off.
func hubSlackThreadHookEnv(cfg *config.Config, workflowPath string) func(identifier string) []string {
	if !cfg.Hub.Slack.ThreadPerIssue {
		return nil
	}
	dir, err := hubStateDir()
	if err != nil {
		return nil
	}
	path := filepath.Join(dir, slack.ThreadsFile)
	wf, err := filepath.Abs(workflowPath) // as the daemon registry records it
	if err != nil {
		wf = workflowPath
	}
	var mu sync.Mutex
	var warned time.Time
	return func(identifier string) []string {
		channel, ts, _, err := slack.ThreadOf(path, wf, identifier)
		if err != nil {
			mu.Lock()
			if time.Since(warned) >= hookThreadWarnEvery { // once per interval, not per hook
				warned = time.Now()
				slog.Warn("hub: slack: hooks get no ITERVOX_SLACK_THREAD_TS: the hub's thread store could not be read",
					"path", path, "error", err)
			}
			mu.Unlock()
		}
		return workspace.SlackThreadHookEnv(channel, ts)
	}
}

// hookThreadWarnEvery is how often an unreadable thread store is logged.
const hookThreadWarnEvery = 10 * time.Minute

// hubSlackChannelConfig is the Slack channel's configuration from
// hub.slack and the tokens; its files live in stateDir.
func hubSlackChannelConfig(sc config.HubSlackConfig, app, bot, stateDir string) slack.Config {
	return slack.Config{
		AppToken: slack.Secret(app), BotToken: slack.Secret(bot),
		AllowedUsers: sc.AllowedUsers, Channels: sc.Channels, DefaultChannel: sc.DefaultChannel,
		KeyPath: filepath.Join(stateDir, hubSlackKeyFile),
		Drafts:  sc.Drafts, UserTokens: hubSlackUserTokens,
		// #376: one thread per issue, and mentions by kind and topic.
		ThreadPerIssue: sc.ThreadPerIssue, ThreadsPath: filepath.Join(stateDir, slack.ThreadsFile),
		ReplyBroadcast: sc.ReplyBroadcast, Mentions: sc.Mentions, TopicMentions: sc.TopicMentions,
	}
}

// hubSlackUsage is `itervox hub slack`'s usage.
const hubSlackUsage = "usage: itervox hub slack setup [--json] [--manifest-only] [--drafts thread|personal]\n" +
	"       itervox hub slack status [--json]\n" +
	"       itervox hub slack connect [--redirect-url URL] [--scopes LIST] [--no-browser]\n" +
	"       itervox hub slack disconnect [--user U...]"

// hubSlackCmd runs `itervox hub slack setup|status|connect|disconnect`
// and returns the exit code.
func hubSlackCmd(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "connect":
			return hubSlackConnect(args[1:], in, out, errOut)
		case "disconnect":
			return hubSlackDisconnect(args[1:], out, errOut)
		}
	}
	if len(args) == 0 || (args[0] != "setup" && args[0] != "status") {
		_, _ = fmt.Fprintln(errOut, hubSlackUsage)
		return 2
	}
	fs := flag.NewFlagSet("hub slack "+args[0], flag.ContinueOnError)
	fs.SetOutput(errOut)
	asJSON := fs.Bool("json", false, "setup: print the manifest as JSON; status: print JSON")
	manifestOnly := fs.Bool("manifest-only", false, "setup: print the app manifest and stop")
	drafts := fs.String("drafts", config.HubSlackDraftsThread, "setup: where drafted answers go, thread or personal (the manifest and hub.slack.drafts)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 ||
		(*drafts != config.HubSlackDraftsThread && *drafts != config.HubSlackDraftsPersonal) {
		_, _ = fmt.Fprintln(errOut, hubSlackUsage)
		return 2
	}
	if args[0] == "status" {
		return hubSlackStatus(*asJSON, out, errOut)
	}
	return hubSlackSetup(*asJSON, *manifestOnly, *drafts, in, out, errOut)
}

// hubSlackSetup prints the app manifest and the steps to create the app,
// then reads the two tokens (echo off) into ~/.itervox/hub/.env and the
// allowed users and per-project channels into the user settings layer.
// With drafts personal the manifest and steps add what personal drafts
// need, and hub.slack.drafts is set to personal.
func hubSlackSetup(asJSON, manifestOnly bool, drafts string, in io.Reader, out, errOut io.Writer) int {
	if err := slack.ValidateManifest(slack.ManifestFor(drafts)); err != nil { // never print a manifest Slack would refuse
		_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %v\n", err)
		return 1
	}
	manifest := slack.ManifestYAML(drafts)
	format := "YAML"
	if asJSON {
		manifest, format = slack.ManifestJSON(drafts), "JSON"
	}
	if manifestOnly {
		_, _ = fmt.Fprint(out, manifest)
		return 0
	}
	_, _ = fmt.Fprintf(out, `Itervox hub: Slack through your own Slack app (Socket Mode, no inbound port).

1. Open https://api.slack.com/apps, choose Create New App > From a manifest,
   pick your workspace and paste this %s manifest:

%s
2. Basic Information > App-Level Tokens > Generate Token and Scopes: add the
   connections:write scope and copy the token (xapp-...).
3. Install App > Install to Workspace, then copy the Bot User OAuth Token
   (xoxb-...).
4. Invite the app to each channel it should post in (/invite @Itervox).

`, format, manifest)
	if drafts == config.HubSlackDraftsPersonal {
		_, _ = fmt.Fprintf(out, `Personal drafts also need:

5. Agents & AI Apps: check that Model Context Protocol is on (the manifest
   sets is_mcp_enabled).
6. OAuth & Permissions > Redirect URLs: add %s
   (or the URL you will pass to connect --redirect-url).
7. Each allowed person runs itervox hub slack connect once, with the
   app's client ID and secret (Basic Information > App Credentials).

`, defaultSlackRedirectURL)
	}
	envPath, err := hubEnvPath()
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(envPath), 0o700); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %v\n", err)
		return 1
	}
	rd := bufio.NewReader(in)
	for _, tk := range []struct{ key, prefix, what string }{
		{slackAppTokenKey, slack.AppTokenPrefix, "App-level token"},
		{slackBotTokenKey, slack.BotTokenPrefix, "Bot token"},
	} {
		v, err := readHidden(tk.what+" ("+tk.prefix+"…)", rd, errOut)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %v\n", err)
			return 1
		}
		if !strings.HasPrefix(v, tk.prefix) {
			_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: the %s must start with %s; nothing saved\n", strings.ToLower(tk.what), tk.prefix)
			return 1
		}
		logging.RegisterSecret(v)
		if err := setEnvSecret(envPath, tk.key, v, true); err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %v\n", err)
			return 1
		}
	}
	_, _ = fmt.Fprintf(out, "Saved %s and %s to %s (values not shown).\n\n", slackAppTokenKey, slackBotTokenKey, envPath)

	settings := []config.SettingAssignment{{Key: "hub.slack.enabled", Value: true}, {Key: "hub.slack.drafts", Value: drafts}}
	users := splitIDs(readLine("Slack user IDs that may reply, approve and steer (U…, comma-separated; Enter for none: alerts only)", rd, out))
	for _, u := range users {
		if !slack.ValidID(u) || (u[0] != 'U' && u[0] != 'W') {
			_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %q is not a Slack user ID (Profile > ... > Copy member ID)\n", u)
			return 1
		}
	}
	settings = append(settings, config.SettingAssignment{Key: "hub.slack.allowed_users", Value: toAnySlice(users)})
	if def := readLine("Default channel ID for every project (C… or U… for a DM; Enter to skip)", rd, out); def != "" {
		if !slack.ValidID(def) {
			_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %q is not a Slack channel or user ID\n", def)
			return 1
		}
		settings = append(settings, config.SettingAssignment{Key: "hub.slack.default_channel", Value: def})
	}
	channels := map[string]any{}
	if regDir, err := daemonRegistryDir(); err == nil {
		members := hubMembersIn(regDir)
		names := hub.ProjectNames(members)
		var projects []string
		for _, n := range names {
			projects = append(projects, n)
		}
		slices.Sort(projects)
		projects = slices.Compact(projects)
		for _, p := range projects {
			ch := readLine("Channel ID for project "+p+" (Enter: the default channel)", rd, out)
			if ch == "" {
				continue
			}
			if !slack.ValidID(ch) {
				_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %q is not a Slack channel or user ID\n", ch)
				return 1
			}
			channels[p] = ch
		}
	}
	if len(channels) > 0 {
		settings = append(settings, config.SettingAssignment{Key: "hub.slack.channels", Value: channels})
	}
	path := config.UserSettingsPath()
	if path == "" {
		_, _ = fmt.Fprintln(errOut, "itervox hub slack setup: the user settings layer is off (ITERVOX_USER_SETTINGS=off); set hub.slack.* in a settings file yourself")
		return 1
	}
	if err := config.SetSettings(path, settings...); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox hub slack setup: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(out, "Saved hub.slack settings to %s.\nRestart the daemon that serves the hub (see `itervox hub`) to connect; check with `itervox hub slack status`.\n", path)
	if len(users) == 0 {
		_, _ = fmt.Fprintln(out, "No allowed users: Slack messages are alerts only until you set hub.slack.allowed_users.")
	}
	return 0
}

// readHidden reads one secret line: echo off on a terminal, else the next
// line of rd.
func readHidden(prompt string, rd *bufio.Reader, errOut io.Writer) (string, error) {
	var v string
	if secretStdinIsTerminal() {
		_, _ = fmt.Fprintf(errOut, "%s (input hidden): ", prompt)
		raw, err := secretReadPassword()
		_, _ = fmt.Fprintln(errOut)
		if err != nil {
			return "", err
		}
		v = string(raw)
	} else {
		line, err := rd.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		v = line
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", errors.New("empty value; nothing saved")
	}
	return v, nil
}

// readLine prompts and reads one trimmed line ("" at end of input).
func readLine(prompt string, rd *bufio.Reader, out io.Writer) string {
	_, _ = fmt.Fprintf(out, "%s: ", prompt)
	line, _ := rd.ReadString('\n')
	_, _ = fmt.Fprintln(out)
	return strings.TrimSpace(line)
}

func splitIDs(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

func toAnySlice(ss []string) []any {
	out := make([]any, 0, len(ss))
	for _, s := range ss {
		out = append(out, s)
	}
	return out
}

// hubSlackStatusJSON is `itervox hub slack status --json`. It never holds a
// token: only whether each is set, and who signed in.
type hubSlackStatusJSON struct {
	AppToken       string            `json:"appToken"` // set | missing
	BotToken       string            `json:"botToken"`
	SettingsFile   string            `json:"settingsFile"`
	Enabled        bool              `json:"enabled"`
	AllowedUsers   []string          `json:"allowedUsers"`
	DefaultChannel string            `json:"defaultChannel,omitempty"`
	Channels       map[string]string `json:"channels"`
	HubURL         string            `json:"hubUrl,omitempty"`
	// Projects are the hub members and the channel each posts to ("" when none).
	Projects map[string]string `json:"projects"`
	// Drafts is hub.slack.drafts; ClientID and ClientSecret say whether
	// the app's credentials for connect are set; SignedIn are the Slack
	// user IDs with a stored sign-in (`itervox hub slack connect`).
	Drafts       string   `json:"drafts"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"`
	SignedIn     []string `json:"signedIn"`
}

// hubSlackUserLayer is hub.slack from the user settings layer
// (~/.itervox/settings.jsonc); nil when the layer is off or sets none.
func hubSlackUserLayer() (map[string]any, error) {
	path := config.UserSettingsPath()
	if path == "" {
		return nil, nil
	}
	raw, err := config.ReadSettingsFile(path)
	if err != nil {
		return nil, err
	}
	hubSec, _ := raw["hub"].(map[string]any)
	sc, _ := hubSec["slack"].(map[string]any)
	return sc, nil
}

// hubSlackStatus prints what the hub's Slack channel would use: tokens set
// or missing (never their values), the user layer's hub.slack settings,
// each member project's channel and who signed in for personal drafts.
func hubSlackStatus(asJSON bool, out, errOut io.Writer) int {
	app, bot := hubSlackTokens()
	env := readHubEnv()
	st := hubSlackStatusJSON{AppToken: setOrMissing(app), BotToken: setOrMissing(bot),
		SettingsFile: config.UserSettingsPath(), AllowedUsers: []string{}, Channels: map[string]string{}, Projects: map[string]string{},
		Drafts: config.HubSlackDraftsThread, ClientID: setOrMissing(strings.TrimSpace(env[slackClientIDKey])),
		ClientSecret: setOrMissing(strings.TrimSpace(env[slackClientSecretKey])), SignedIn: []string{}}
	for user := range hubSlackUserTokens() {
		st.SignedIn = append(st.SignedIn, user)
	}
	slices.Sort(st.SignedIn)
	sc, err := hubSlackUserLayer()
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox hub slack status: %v\n", err)
		return 1
	}
	if sc != nil {
		st.Enabled, _ = sc["enabled"].(bool)
		st.AllowedUsers = append(st.AllowedUsers, anyStrings(sc["allowed_users"])...)
		st.DefaultChannel, _ = sc["default_channel"].(string)
		if d, _ := sc["drafts"].(string); d != "" {
			st.Drafts = d
		}
		if chs, ok := sc["channels"].(map[string]any); ok {
			for k, v := range chs {
				if s, ok := v.(string); ok {
					st.Channels[k] = s
				}
			}
		}
	}
	if regDir, err := daemonRegistryDir(); err == nil {
		s := hubStatusIn(regDir)
		if s.Hub != nil {
			st.HubURL = s.Hub.URL
		}
		for _, m := range s.Members {
			ch := st.Channels[m.Name]
			if ch == "" {
				ch = st.DefaultChannel
			}
			st.Projects[m.Name] = ch
		}
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
		return 0
	}
	_, _ = fmt.Fprintf(out, "app token (%s): %s\nbot token (%s): %s\n", slackAppTokenKey, st.AppToken, slackBotTokenKey, st.BotToken)
	_, _ = fmt.Fprintf(out, "hub.slack.enabled: %t (user settings: %s)\n", st.Enabled, st.SettingsFile)
	if len(st.AllowedUsers) == 0 {
		_, _ = fmt.Fprintln(out, "allowed users: none (alerts only; nobody may act from Slack)")
	} else {
		_, _ = fmt.Fprintf(out, "allowed users: %s\n", strings.Join(st.AllowedUsers, ", "))
	}
	_, _ = fmt.Fprintf(out, "drafts: %s\n", st.Drafts)
	if st.Drafts == config.HubSlackDraftsPersonal {
		signedIn := "nobody (itervox hub slack connect)"
		if len(st.SignedIn) > 0 {
			signedIn = strings.Join(st.SignedIn, ", ")
		}
		_, _ = fmt.Fprintf(out, "  app client ID (%s): %s, client secret (%s): %s\n  signed in: %s\n",
			slackClientIDKey, st.ClientID, slackClientSecretKey, st.ClientSecret, signedIn)
	}
	if st.HubURL == "" {
		_, _ = fmt.Fprintln(out, "hub: not running")
	} else {
		_, _ = fmt.Fprintf(out, "hub: %s (its log says \"hub: slack: Socket Mode connected\" once connected)\n", st.HubURL)
	}
	names := make([]string, 0, len(st.Projects))
	for n := range st.Projects {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		ch := st.Projects[n]
		if ch == "" {
			ch = "(no channel: not posted)"
		}
		_, _ = fmt.Fprintf(out, "  %s -> %s\n", n, ch)
	}
	if !st.Enabled || st.AppToken != "set" || st.BotToken != "set" {
		_, _ = fmt.Fprintln(out, "Slack is not set up: run `itervox hub slack setup`.")
	}
	return 0
}

func setOrMissing(v string) string {
	if v == "" {
		return "missing"
	}
	return "set"
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
