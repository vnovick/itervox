//! The Sessions window (#178): the agent sessions of every daemon — local
//! and remote through its tunnel — in one list, grouped by daemon, sessions
//! waiting for input first.
//!
//! The window is an app page (`dist/sessions.html`). The refresh loop reads
//! each daemon's `GET /api/v1/sessions` with the token it already holds for
//! `/api/v1/state`, builds a [`SessionsView`] here and hands it to the page
//! as JSON ([`push_script`]). Choosing a session navigates the page to an
//! app-internal path ([`OPEN_PATH`]) that the window's navigation handler
//! intercepts ([`page_action`]) and turns into that daemon's dashboard at
//! `/sessions?id=…` ([`session_link`]), opened with the usual token handoff.
//! The dashboard cannot be framed (it sends `frame-ancestors 'none'`), so a
//! session opens in its daemon's dashboard window rather than inside this
//! one.
//!
//! Nothing here writes to an agent: replies and messages go through the
//! dashboard, which talks only to sessions its daemon started.
//!
//! "Stop" (#375) stops the agent of a running issue run: the page navigates
//! to [`STOP_SESSION_PATH`] with the session's key, the app resolves the
//! issue only against the view it last pushed ([`stop_target`]), asks for
//! confirmation and asks the daemon (`POST /api/v1/issues/{id}/cancel`,
//! [`crate::control::stop`]), which stops the run and pauses the issue.
//! Through the daemon's API only, never the agent's process.
//!
//! Sessions started by hand on a daemon's host (#178 step 3) are listed
//! too, after the daemon's own, marked "started outside itervox": they are
//! read-only, shown as running (with why) or exited.
//!
//! "Open in Terminal" (#278) opens the system terminal attached to a tmux
//! session the app may attach to ([`crate::terminal::attach_name`]): the
//! page navigates to [`OPEN_TERMINAL_PATH`] with the session's key, and the
//! app attaches only to a session of the view it last pushed
//! ([`terminal_target`]), never to a name the page hands it.
//!
//! "Live terminal" (#278 phase 2) opens the session's own app window with
//! the daemon's live terminal (#298) in it ([`crate::terminal_window`]):
//! offered for a controllable session of a daemon that reports a live
//! terminal (`tmux.terminal`), and resolved only against the view last
//! pushed ([`live_terminal_target`]). For a project read through its
//! host's hub it is "Live terminal (read-only)", the hub's read-only
//! pass-through (#334), offered only when the hub's answer to the sessions
//! read said it brokers one for the app's token
//! ([`crate::terminal_window::HUB_TERMINAL_HEADER`]).

use serde::{Deserialize, Serialize};

use crate::client::FetchError;
use crate::terminal::{attach_name, AttachFacts, AttachHost};

/// `status` of a session waiting for a human answer.
pub const STATUS_INPUT_REQUIRED: &str = "input_required";
/// `status` of a session whose agent is running.
pub const STATUS_RUNNING: &str = "running";
/// `owner` of a session started by hand, outside itervox.
pub const OWNER_EXTERNAL: &str = "external";
/// `owner` of a daemon's own runs.
pub const OWNER_ITERVOX: &str = "itervox";
/// `kind` of a tmux session itervox started ("New session").
pub const KIND_TMUX: &str = "tmux";

/// One agent session as the window shows it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Session {
    /// The CLI's own session ID; empty until the CLI reported one.
    pub id: String,
    pub run_id: String,
    /// What the dashboard's `/sessions?id=` takes: `id`, else `run_id`.
    pub key: String,
    /// `itervox` for a daemon's own runs, `external` for sessions started
    /// by hand (read-only).
    pub owner: String,
    /// The issue; empty for a session started by hand.
    pub identifier: String,
    /// How the window names the session: the issue, else the CLI's title,
    /// else its directory's name, else the start of its id.
    pub label: String,
    /// The kind of run (e.g. `reviewer`); empty for an ordinary run.
    pub kind: String,
    /// The directory of a session started by hand.
    pub cwd: String,
    /// Why a session started by hand counts as still running.
    pub in_use_reason: String,
    /// Runs in a tmux pane (a hand-started session matched to one, or a
    /// session itervox started in tmux).
    pub tmux: bool,
    /// The pane, "session:window.pane"; empty when unknown.
    pub tmux_label: String,
    /// The dashboard can show its screen and type into it.
    pub controllable: bool,
    pub title: String,
    pub profile: String,
    pub backend: String,
    pub worker_host: String,
    /// `running`, `input_required` or `pending_input_resume`.
    pub status: String,
    pub input_context: String,
    pub started_at: String,
    pub queued_at: String,
    /// The tmux session the app may attach to; empty when none
    /// ([`attach_name`]). Not sent to the page.
    #[serde(skip)]
    pub attach: String,
    /// The window offers "Open in Terminal": `attach` is set and the
    /// daemon's host can be reached from a terminal here.
    pub open_terminal: bool,
    /// The window offers "Live terminal" (#278 phase 2): the daemon offers
    /// this session a live terminal ([`aggregate`]).
    pub live_terminal: bool,
    /// That live terminal goes through the host's hub, so it is read-only
    /// ("Live terminal (read-only)").
    pub live_terminal_read_only: bool,
    /// The window offers "Stop" (#375): an agent itervox runs for an issue
    /// ([`Session::stoppable`]).
    pub stop: bool,
}

impl Session {
    pub fn waiting(&self) -> bool {
        self.status == STATUS_INPUT_REQUIRED
    }

    /// An agent the daemon runs for an issue right now (#375): its own
    /// run (not a session started by hand, nor a tmux session itervox
    /// started without an issue), with status `running`. Waiting or
    /// resuming sessions have no agent to stop.
    pub fn stoppable(&self) -> bool {
        self.owner == OWNER_ITERVOX
            && !self.identifier.is_empty()
            && self.status == STATUS_RUNNING
            && self.kind != KIND_TMUX
    }

    /// Started by hand, outside itervox: read-only.
    pub fn external(&self) -> bool {
        self.owner == OWNER_EXTERNAL
    }
}

/// The window's name for a session (see [`Session::label`]).
fn label_of(identifier: &str, title: &str, cwd: &str, id: &str) -> String {
    if !identifier.is_empty() {
        return identifier.to_string();
    }
    if !title.is_empty() {
        return title.to_string();
    }
    if let Some(dir) = cwd.split('/').rfind(|p| !p.is_empty()) {
        return dir.to_string();
    }
    id.chars().take(8).collect()
}

#[derive(Deserialize, Default)]
#[serde(default, rename_all = "camelCase")]
struct RawSession {
    id: String,
    run_id: String,
    owner: String,
    identifier: String,
    title: String,
    profile: String,
    backend: String,
    worker_host: String,
    status: String,
    input_context: String,
    started_at: String,
    queued_at: String,
    kind: String,
    cwd: String,
    in_use_reason: String,
    tmux_pane: Option<RawPane>,
    controllable: bool,
    attach_command: String,
}

#[derive(Deserialize, Default)]
#[serde(default)]
struct RawPane {
    label: String,
}

/// The daemon's tmux status (`GET /api/v1/sessions` top-level `tmux`).
#[derive(Debug, Clone, Default, PartialEq, Eq, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct TmuxInfo {
    pub available: bool,
    pub install_hint: String,
    /// The daemon's platform runs the live terminal (#298); absent from
    /// older daemons, which have none.
    pub terminal: bool,
}

/// One daemon's `GET /api/v1/sessions`: its sessions and, from a daemon
/// with tmux control, its tmux status.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SessionsRead {
    pub sessions: Vec<Session>,
    pub tmux: Option<TmuxInfo>,
    /// The answer came through a hub that brokers the read-only live
    /// terminal for this token ([`crate::terminal_window::HUB_TERMINAL_HEADER`]).
    pub hub_terminal: bool,
}

/// The warning a group shows while its daemon has no tmux.
pub fn tmux_warning(t: &TmuxInfo) -> String {
    format!(
        "tmux not found — install it to control sessions from here: {}",
        t.install_hint
    )
}

#[derive(Deserialize, Default)]
#[serde(default)]
struct RawSessions {
    sessions: Option<Vec<RawSession>>,
    tmux: Option<TmuxInfo>,
}

/// Parses a `/api/v1/sessions` body into the sessions (see
/// [`parse_sessions`]) and the tmux status.
pub fn parse_read(body: &[u8]) -> Result<SessionsRead, String> {
    let raw: RawSessions = serde_json::from_slice(body).map_err(|e| e.to_string())?;
    Ok(SessionsRead {
        tmux: raw.tmux.clone(),
        sessions: sessions_of(raw),
        hub_terminal: false,
    })
}

/// Parses a `/api/v1/sessions` body; rows without a key are skipped, and so
/// are rows with no issue unless they are sessions started by hand or have
/// a directory instead.
#[cfg(test)]
pub fn parse_sessions(body: &[u8]) -> Result<Vec<Session>, String> {
    let raw: RawSessions = serde_json::from_slice(body).map_err(|e| e.to_string())?;
    Ok(sessions_of(raw))
}

fn sessions_of(raw: RawSessions) -> Vec<Session> {
    raw.sessions
        .unwrap_or_default()
        .into_iter()
        .filter_map(|r| {
            let key = if r.id.is_empty() {
                r.run_id.clone()
            } else {
                r.id.clone()
            };
            let named = !r.identifier.is_empty() || r.owner == OWNER_EXTERNAL || !r.cwd.is_empty();
            let tmux = r.tmux_pane.is_some() || r.kind == KIND_TMUX;
            let attach = attach_name(&AttachFacts {
                id: &r.id,
                owner: &r.owner,
                kind: &r.kind,
                controllable: r.controllable,
                pane_label: r.tmux_pane.as_ref().map_or("", |p| p.label.as_str()),
                attach_command: &r.attach_command,
            })
            .unwrap_or_default();
            (!key.is_empty() && named).then_some(Session {
                label: label_of(&r.identifier, &r.title, &r.cwd, &key),
                id: r.id,
                run_id: r.run_id,
                key,
                owner: r.owner,
                identifier: r.identifier,
                kind: r.kind,
                cwd: r.cwd,
                in_use_reason: r.in_use_reason,
                tmux,
                tmux_label: r.tmux_pane.map(|p| p.label).unwrap_or_default(),
                controllable: r.controllable,
                title: r.title,
                profile: r.profile,
                backend: r.backend,
                worker_host: r.worker_host,
                status: r.status,
                input_context: r.input_context,
                started_at: r.started_at,
                queued_at: r.queued_at,
                attach,
                open_terminal: false,
                live_terminal: false,
                live_terminal_read_only: false,
                stop: false,
            })
        })
        .map(|mut s| {
            s.stop = s.stoppable();
            s
        })
        .collect()
}

/// One daemon's read for this refresh.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DaemonSessions {
    /// The daemon's key: a workflow path, or a remote key.
    pub key: String,
    pub name: String,
    /// The remote connection's name; `None` for a local daemon.
    pub remote: Option<String>,
    pub result: Result<Vec<Session>, String>,
    /// The daemon's tmux status; `None` from a daemon without tmux control.
    pub tmux: Option<TmuxInfo>,
    /// Where its tmux sessions are attached from, or why a terminal here
    /// cannot ([`crate::terminal::attach_host`]).
    pub terminal: Result<AttachHost, String>,
    /// Read through its host's hub ([`crate::terminal_window::hub_member`]);
    /// `None` on the daemon's own address.
    pub hub: Option<HubRoute>,
}

/// How a daemon read through its host's hub was reached.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HubRoute {
    /// Its `/hub/p/<member>/` segment.
    pub member: String,
    /// The hub said it brokers the read-only live terminal for the app's
    /// token ([`SessionsRead::hub_terminal`]).
    pub terminal: bool,
}

/// One daemon's group in the window.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SessionGroup {
    pub daemon: String,
    pub name: String,
    /// "local", or "remote · <connection>".
    pub location: String,
    pub waiting: usize,
    /// Sessions started by hand on the daemon's host.
    pub external: usize,
    pub error: Option<String>,
    /// Set while the daemon reports tmux missing (see [`tmux_warning`]).
    pub tmux_warning: Option<String>,
    /// The daemon can start a session in tmux ("New session…").
    pub new_session: bool,
    /// Why its tmux sessions have no "Open in Terminal", while it has
    /// sessions the app would otherwise attach to.
    pub terminal_note: Option<String>,
    /// Where "Open in Terminal" attaches from. Not sent to the page.
    #[serde(skip)]
    pub attach_host: Option<AttachHost>,
    /// Through its host's hub: why its controllable sessions have no
    /// "Live terminal" (the hub does not offer one), or that the one they
    /// have is read-only.
    pub live_terminal_note: Option<String>,
    /// The hub member it was read through; `None` on the daemon's own
    /// address. Not sent to the page.
    #[serde(skip)]
    pub hub_member: Option<String>,
    /// The remote connection's name; `None` for a local daemon. Not sent
    /// to the page (`location` says it).
    #[serde(skip)]
    pub remote: Option<String>,
    pub sessions: Vec<Session>,
}

/// Everything the window shows.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SessionsView {
    pub waiting: usize,
    pub total: usize,
    /// Sessions started by hand, across daemons (included in `total`).
    pub external: usize,
    pub groups: Vec<SessionGroup>,
    /// "Open in Terminal"'s configured terminal (#278).
    pub terminal: TerminalPref,
}

/// The `terminal_command` preference as the window shows it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct TerminalPref {
    /// The button's label: "Open in Terminal", or "Open in <name>".
    pub label: String,
    /// The stored value as JSON text (empty for the default).
    pub command: String,
    /// Why the stored value is not used (the default is used instead).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

impl Default for TerminalPref {
    fn default() -> Self {
        TerminalPref {
            label: crate::terminal_command::label(None),
            command: String::new(),
            error: None,
        }
    }
}

impl TerminalPref {
    /// The preference stored as `value`, validated for `os`.
    pub fn of(value: Option<&serde_json::Value>, os: crate::platform::Os) -> Self {
        use crate::terminal_command::{field_text, from_saved, label};
        let (cmd, error) = match from_saved(value, os) {
            Ok(c) => (c, None),
            Err(e) => (None, Some(e)),
        };
        TerminalPref {
            label: label(cmd.as_ref()),
            command: field_text(value),
            error,
        }
    }
}

/// Groups the reads by daemon. Within a group, sessions waiting for input
/// come first and sessions started by hand last (each daemon already lists
/// them so; this keeps it true for any daemon). Groups with a waiting
/// session come first, then local daemons, then by name.
pub fn aggregate(daemons: Vec<DaemonSessions>) -> SessionsView {
    let mut groups: Vec<SessionGroup> = daemons
        .into_iter()
        .map(|d| {
            let (mut sessions, error) = match d.result {
                Ok(s) => (s, None),
                Err(e) => (Vec::new(), Some(e)),
            };
            sessions.sort_by_key(|s| (!s.waiting(), s.external()));
            // #278 phase 2: the daemon offers a live terminal (#298) for a
            // controllable session when its platform runs one. Through the
            // host's hub only when the hub said it brokers one for the
            // app's token, and then read-only (#334).
            let runs = d.tmux.as_ref().is_some_and(|t| t.available && t.terminal);
            let hub_offers = d.hub.as_ref().is_none_or(|h| h.terminal);
            let live = runs && hub_offers;
            for s in &mut sessions {
                s.open_terminal = !s.attach.is_empty() && d.terminal.is_ok();
                s.live_terminal = live && s.controllable && !s.id.is_empty();
                s.live_terminal_read_only = s.live_terminal && d.hub.is_some();
            }
            let attachable = sessions.iter().any(|s| !s.attach.is_empty());
            let controllable = sessions.iter().any(|s| s.controllable);
            let offered = sessions.iter().any(|s| s.live_terminal);
            SessionGroup {
                live_terminal_note: match &d.hub {
                    Some(_) if offered => Some(crate::terminal_window::HUB_READ_ONLY_NOTE.into()),
                    Some(_) if runs && controllable => {
                        Some(crate::terminal_window::HUB_NOTE.into())
                    }
                    _ => None,
                },
                hub_member: d.hub.map(|h| h.member),
                remote: d.remote.clone(),
                terminal_note: d.terminal.as_ref().err().filter(|_| attachable).cloned(),
                attach_host: d.terminal.ok(),
                waiting: sessions.iter().filter(|s| s.waiting()).count(),
                external: sessions.iter().filter(|s| s.external()).count(),
                location: match &d.remote {
                    Some(c) => format!("remote · {c}"),
                    None => "local".into(),
                },
                tmux_warning: d.tmux.as_ref().filter(|t| !t.available).map(tmux_warning),
                new_session: d.tmux.as_ref().is_some_and(|t| t.available),
                daemon: d.key,
                name: d.name,
                error,
                sessions,
            }
        })
        .collect();
    groups.sort_by(|a, b| {
        (a.waiting == 0, a.location != "local", &a.name, &a.daemon).cmp(&(
            b.waiting == 0,
            b.location != "local",
            &b.name,
            &b.daemon,
        ))
    });
    SessionsView {
        waiting: groups.iter().map(|g| g.waiting).sum(),
        total: groups.iter().map(|g| g.sessions.len()).sum(),
        external: groups.iter().map(|g| g.external).sum(),
        groups,
        terminal: TerminalPref::default(),
    }
}

/// One read of the Sessions window: a daemon's API (local, or a tunnel's
/// local end), its token and how the window names it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SessionsJob {
    pub key: String,
    pub url: String,
    pub token: Option<String>,
    pub name: String,
    /// The remote connection's name; `None` for a local daemon.
    pub remote: Option<String>,
    /// Where its tmux sessions are attached from ([`DaemonSessions::terminal`]).
    pub terminal: Result<AttachHost, String>,
}

/// Reads every daemon in parallel with `fetch` (each read is bounded by the
/// client's timeout) and aggregates the answers.
pub fn read_all<F>(jobs: &[SessionsJob], fetch: F) -> SessionsView
where
    F: Fn(&str, Option<&str>) -> Result<SessionsRead, FetchError> + Sync,
{
    let fetch = &fetch;
    let reads: Vec<DaemonSessions> = std::thread::scope(|s| {
        let handles: Vec<_> = jobs
            .iter()
            .map(|j| {
                s.spawn(move || {
                    let read = fetch(&j.url, j.token.as_deref()).map_err(|e| match e {
                        // An older daemon has no sessions endpoint.
                        FetchError::Status(404) => {
                            "this daemon has no Sessions API (update it)".to_string()
                        }
                        e => e.to_string(),
                    });
                    let (result, tmux, hub_terminal) = match read {
                        Ok(r) => (Ok(r.sessions), r.tmux, r.hub_terminal),
                        Err(e) => (Err(e), None, false),
                    };
                    DaemonSessions {
                        key: j.key.clone(),
                        name: j.name.clone(),
                        remote: j.remote.clone(),
                        result,
                        tmux,
                        terminal: j.terminal.clone(),
                        hub: crate::terminal_window::hub_member(&j.url).map(|member| HubRoute {
                            member,
                            terminal: hub_terminal,
                        }),
                    }
                })
            })
            .collect();
        handles.into_iter().filter_map(|h| h.join().ok()).collect()
    });
    aggregate(reads)
}

/// The script that hands `view` to the page (`window.__itervoxSessions`).
/// JSON is valid JavaScript; U+2028/U+2029 are escaped for older engines.
pub fn push_script(view: &SessionsView) -> String {
    let json = serde_json::to_string(view)
        .unwrap_or_else(|_| "{\"waiting\":0,\"total\":0,\"external\":0,\"groups\":[]}".into())
        .replace('\u{2028}', "\\u2028")
        .replace('\u{2029}', "\\u2029");
    format!("window.__itervoxSessions&&window.__itervoxSessions({json});")
}

/// The app-internal path the page navigates to when a session is chosen.
pub const OPEN_PATH: &str = "/__itervox/open-session";
/// The path the page navigates to once loaded, asking for data.
pub const READY_PATH: &str = "/__itervox/ready";
/// The path the page navigates to for "New session…" (#178 tmux).
pub const NEW_SESSION_PATH: &str = "/__itervox/new-session";
/// The path the page navigates to for "Open in Terminal" (#278).
pub const OPEN_TERMINAL_PATH: &str = "/__itervox/open-terminal";
/// The path the page navigates to for "Live terminal" (#278 phase 2).
pub const OPEN_LIVE_TERMINAL_PATH: &str = "/__itervox/open-live-terminal";
/// The path the page navigates to to save the terminal command
/// (`?value=<JSON text>`; an empty value resets it to the default).
pub const TERMINAL_COMMAND_PATH: &str = "/__itervox/terminal-command";
/// The path the page navigates to for "Stop" (#375).
pub const STOP_SESSION_PATH: &str = "/__itervox/stop-session";

/// What a navigation of the Sessions page asks for.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum PageAction {
    /// The page loaded: push the current view.
    Ready,
    /// Open `session` (its key) in the dashboard of `daemon`.
    Open { daemon: String, session: String },
    /// Open the dashboard of `daemon` at the New session form.
    NewSession { daemon: String },
    /// Open a terminal attached to `session` (its key) of `daemon`.
    OpenTerminal { daemon: String, session: String },
    /// Open the live terminal window of `session` (its key) of `daemon`.
    OpenLiveTerminal { daemon: String, session: String },
    /// Stop the agent of `session` (its key) of `daemon`, once confirmed.
    StopSession { daemon: String, session: String },
    /// Save `value` (JSON text) as the terminal command; empty resets it.
    SetTerminalCommand { value: String },
}

/// The action behind a navigation of the Sessions page, or `None` for an
/// ordinary navigation (the page itself loading).
pub fn page_action(url: &str) -> Option<PageAction> {
    let rest = url.split_once("://").map(|(_, r)| r).unwrap_or(url);
    let path_and_query = &rest[rest.find('/')?..];
    let (path, query) = path_and_query
        .split_once('?')
        .unwrap_or((path_and_query, ""));
    match path {
        READY_PATH => Some(PageAction::Ready),
        NEW_SESSION_PATH => query
            .split('&')
            .find_map(|pair| pair.strip_prefix("daemon="))
            .and_then(percent_decode)
            .filter(|d| !d.is_empty())
            .map(|daemon| PageAction::NewSession { daemon }),
        TERMINAL_COMMAND_PATH => {
            let raw = query
                .split('&')
                .find_map(|pair| pair.strip_prefix("value="))
                .unwrap_or("");
            percent_decode(raw).map(|value| PageAction::SetTerminalCommand { value })
        }
        OPEN_PATH | OPEN_TERMINAL_PATH | OPEN_LIVE_TERMINAL_PATH | STOP_SESSION_PATH => {
            let mut daemon = None;
            let mut session = None;
            for pair in query.split('&') {
                let (k, v) = pair.split_once('=').unwrap_or((pair, ""));
                match k {
                    "daemon" => daemon = percent_decode(v),
                    "id" => session = percent_decode(v),
                    _ => {}
                }
            }
            match (daemon, session) {
                (Some(d), Some(s)) if !d.is_empty() && !s.is_empty() => Some(match path {
                    OPEN_PATH => PageAction::Open {
                        daemon: d,
                        session: s,
                    },
                    OPEN_TERMINAL_PATH => PageAction::OpenTerminal {
                        daemon: d,
                        session: s,
                    },
                    STOP_SESSION_PATH => PageAction::StopSession {
                        daemon: d,
                        session: s,
                    },
                    _ => PageAction::OpenLiveTerminal {
                        daemon: d,
                        session: s,
                    },
                }),
                _ => None,
            }
        }
        _ => None,
    }
}

/// What "Open in Terminal" attaches to for `session` (its key) of
/// `daemon`: the host and tmux session from `view`, the view the window
/// last showed, when it offered the action there; else `None`.
pub fn terminal_target(
    view: &SessionsView,
    daemon: &str,
    session: &str,
) -> Option<(AttachHost, String)> {
    let g = view.groups.iter().find(|g| g.daemon == daemon)?;
    let s = g
        .sessions
        .iter()
        .find(|s| s.key == session && s.open_terminal)?;
    Some((g.attach_host.clone()?, s.attach.clone()))
}

/// What "Stop" stops (#375): the issue whose agent runs, and how the
/// confirmation names its project.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StopTarget {
    pub identifier: String,
    /// The group's name, with a remote daemon's connection in parentheses.
    pub project: String,
}

/// What "Stop" stops for `session` (its key) of `daemon`: the issue of a
/// session `view`, the view the window last showed, offered Stop for;
/// else `None`. The page's word is never taken for the issue.
pub fn stop_target(view: &SessionsView, daemon: &str, session: &str) -> Option<StopTarget> {
    let g = view.groups.iter().find(|g| g.daemon == daemon)?;
    let s = g.sessions.iter().find(|s| s.key == session && s.stop)?;
    Some(StopTarget {
        identifier: s.identifier.clone(),
        project: match g.remote.as_deref() {
            Some(c) if !c.is_empty() => format!("{} ({c})", g.name),
            _ => g.name.clone(),
        },
    })
}

/// What "Live terminal" opens for `session` (its key) of `daemon`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LiveTerminalTarget {
    /// The session's id, the one the terminal route takes.
    pub id: String,
    /// Its window ([`crate::terminal_window::window_label`]).
    pub window: String,
    /// Its window's title ([`crate::terminal_window::window_title`]).
    pub title: String,
    /// The hub member it goes through (read-only); `None` on the daemon's
    /// own address. The window opens only on that same route.
    pub hub_member: Option<String>,
}

/// The live terminal window of `session` (its key) of `daemon`, from
/// `view`, the view the window last showed, when it offered "Open
/// terminal" there; else `None`.
pub fn live_terminal_target(
    view: &SessionsView,
    daemon: &str,
    session: &str,
) -> Option<LiveTerminalTarget> {
    let g = view.groups.iter().find(|g| g.daemon == daemon)?;
    let s = g
        .sessions
        .iter()
        .find(|s| s.key == session && s.live_terminal)?;
    let remote = g.remote.as_deref();
    Some(match &g.hub_member {
        Some(member) => LiveTerminalTarget {
            id: s.id.clone(),
            window: crate::terminal_window::hub_window_label(daemon, member, &s.id),
            title: crate::terminal_window::hub_window_title(&s.label, &g.name, remote),
            hub_member: Some(member.clone()),
        },
        None => LiveTerminalTarget {
            id: s.id.clone(),
            window: crate::terminal_window::window_label(daemon, &s.id),
            title: crate::terminal_window::window_title(&s.label, &g.name, remote),
            hub_member: None,
        },
    })
}

/// The dashboard route of one session: `{base}sessions?id=<key>`.
pub fn session_link(base_url: &str, key: &str) -> String {
    let mut b = base_url.to_string();
    if !b.ends_with('/') {
        b.push('/');
    }
    format!("{b}sessions?id={}", percent_encode(key))
}

/// The dashboard route of the New session form: `{base}sessions?new=1`.
pub fn new_session_link(base_url: &str) -> String {
    let mut b = base_url.to_string();
    if !b.ends_with('/') {
        b.push('/');
    }
    format!("{b}sessions?new=1")
}

/// Percent-encodes everything but RFC 3986 unreserved characters.
pub fn percent_encode(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

/// Decodes `%XX` and `+`; `None` for a malformed escape or invalid UTF-8.
pub fn percent_decode(s: &str) -> Option<String> {
    let bytes = s.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        match bytes[i] {
            b'%' => {
                let hex = s.get(i + 1..i + 3)?;
                out.push(u8::from_str_radix(hex, 16).ok()?);
                i += 3;
            }
            b'+' => {
                out.push(b' ');
                i += 1;
            }
            b => {
                out.push(b);
                i += 1;
            }
        }
    }
    String::from_utf8(out).ok()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn session(identifier: &str, status: &str) -> Session {
        Session {
            id: format!("sess-{identifier}"),
            run_id: String::new(),
            key: format!("sess-{identifier}"),
            owner: "itervox".into(),
            identifier: identifier.into(),
            label: identifier.into(),
            kind: String::new(),
            cwd: String::new(),
            in_use_reason: String::new(),
            tmux: false,
            tmux_label: String::new(),
            controllable: false,
            title: String::new(),
            profile: String::new(),
            backend: "claude".into(),
            worker_host: String::new(),
            status: status.into(),
            input_context: String::new(),
            started_at: String::new(),
            queued_at: String::new(),
            attach: String::new(),
            open_terminal: false,
            live_terminal: false,
            live_terminal_read_only: false,
            stop: false,
        }
    }

    /// #375: "Stop" is offered for an agent itervox runs for an issue —
    /// never for a session waiting for input or resuming, one started by
    /// hand, or a tmux session without an issue — including through a
    /// host's hub; the app stops only a session it offered Stop for, and
    /// for the issue its own view names.
    #[test]
    fn stop_offered_only_for_running_issue_runs() {
        let body = br#"{"generatedAt":"x","sessions":[
          {"id":"sess-1","owner":"itervox","identifier":"ENG-1","status":"running","backend":"claude"},
          {"id":"","runId":"run-2","owner":"itervox","identifier":"ENG-2","kind":"reviewer","status":"running"},
          {"id":"sess-3","owner":"itervox","identifier":"ENG-3","status":"input_required"},
          {"id":"sess-4","owner":"itervox","identifier":"ENG-4","status":"pending_input_resume"},
          {"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","status":"running","cwd":"/w","controllable":true},
          {"id":"hand-1","owner":"external","identifier":"","status":"running","cwd":"/w","inUseReason":"pid 4"}
        ]}"#;
        let read = parse_read(body).unwrap();
        let offered: Vec<_> = read
            .sessions
            .iter()
            .filter(|s| s.stop)
            .map(|s| s.key.as_str())
            .collect();
        assert_eq!(offered, vec!["sess-1", "run-2"]);

        let key = "remote/prod//srv/app/WORKFLOW.md";
        let view = aggregate(vec![DaemonSessions {
            key: key.into(),
            name: "app".into(),
            remote: Some("Prod".into()),
            result: Ok(read.sessions.clone()),
            tmux: read.tmux.clone(),
            terminal: Ok(AttachHost::Local),
            hub: Some(HubRoute {
                member: "app".into(),
                terminal: false,
            }),
        }]);
        let js = push_script(&view);
        assert!(js.contains(r#""stop":true"#) && js.contains(r#""stop":false"#));
        assert_eq!(
            stop_target(&view, key, "sess-1"),
            Some(StopTarget {
                identifier: "ENG-1".into(),
                project: "app (Prod)".into()
            })
        );
        assert_eq!(
            stop_target(&view, key, "run-2").map(|t| t.identifier),
            Some("ENG-2".into())
        );
        for not_offered in ["sess-3", "sess-4", "itervox-abc123", "hand-1", "ENG-1", ""] {
            assert_eq!(stop_target(&view, key, not_offered), None, "{not_offered}");
        }
        assert_eq!(stop_target(&view, "/other/WORKFLOW.md", "sess-1"), None);

        let local = aggregate(vec![DaemonSessions {
            key: "/w/WORKFLOW.md".into(),
            name: "web".into(),
            remote: None,
            result: Ok(read.sessions),
            tmux: None,
            terminal: Ok(AttachHost::Local),
            hub: None,
        }]);
        assert_eq!(
            stop_target(&local, "/w/WORKFLOW.md", "sess-1"),
            Some(StopTarget {
                identifier: "ENG-1".into(),
                project: "web".into()
            })
        );

        assert_eq!(
            page_action(
                "tauri://localhost/__itervox/stop-session?daemon=%2Fw%2FWORKFLOW.md&id=sess-1"
            ),
            Some(PageAction::StopSession {
                daemon: "/w/WORKFLOW.md".into(),
                session: "sess-1".into()
            })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/stop-session?daemon=%2Fw%2FWORKFLOW.md"),
            None
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/stop-session?id=sess-1"),
            None
        );

        let html = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../dist/sessions.html"
        ))
        .expect("desktop/dist/sessions.html");
        assert!(html.contains(STOP_SESSION_PATH));
        assert!(html.contains("if (s.stop)"));
        assert!(html.contains("el('button', 'terminal chip stop', 'Stop')"));
        assert!(html.contains("stopSession(g.daemon, s.key)"));
        assert!(
            !html.contains("confirm("),
            "the app asks with a native dialog, not the page"
        );
    }

    #[test]
    fn parses_the_sessions_endpoint() {
        let body = br#"{"generatedAt":"2026-10-15T09:00:00Z","sessions":[
          {"id":"sess-1","owner":"itervox","identifier":"ENG-1","status":"input_required","inputContext":"Which DB?","backend":"claude","queuedAt":"2026-10-15T08:59:00Z"},
          {"id":"","runId":"run-2","owner":"itervox","identifier":"ENG-2","status":"running","workerHost":"vm-1","startedAt":"2026-10-15T08:00:00Z","messages":[{"id":"m","text":"t","status":"queued","queuedAt":"x"}]},
          {"id":"","owner":"itervox","identifier":"ENG-3","status":"running"}
        ]}"#;
        let s = parse_sessions(body).unwrap();
        assert_eq!(s.len(), 2, "a row with no key is skipped");
        assert_eq!(s[0].key, "sess-1");
        assert!(s[0].waiting());
        assert_eq!(s[0].input_context, "Which DB?");
        assert_eq!(
            s[1].key, "run-2",
            "the run id addresses a session until the CLI reports one"
        );
        assert_eq!(s[1].worker_host, "vm-1");
        assert!(parse_sessions(b"{}").unwrap().is_empty());
        assert!(parse_sessions(b"nope").is_err());
    }

    #[test]
    fn groups_by_daemon_with_waiting_sessions_first() {
        let view = aggregate(vec![
            DaemonSessions {
                terminal: Ok(AttachHost::Local),
                hub: None,
                tmux: None,
                key: "/a/WORKFLOW.md".into(),
                name: "alpha".into(),
                remote: None,
                result: Ok(vec![session("A-1", "running")]),
            },
            DaemonSessions {
                terminal: Ok(AttachHost::Local),
                hub: None,
                tmux: None,
                key: "remote:vm:/srv/WORKFLOW.md".into(),
                name: "server".into(),
                remote: Some("vm".into()),
                result: Ok(vec![
                    session("R-1", "running"),
                    session("R-2", "input_required"),
                ]),
            },
            DaemonSessions {
                terminal: Ok(AttachHost::Local),
                hub: None,
                tmux: None,
                key: "/b/WORKFLOW.md".into(),
                name: "beta".into(),
                remote: None,
                result: Err("token required".into()),
            },
        ]);
        assert_eq!((view.waiting, view.total), (1, 3));
        let names: Vec<_> = view.groups.iter().map(|g| g.name.as_str()).collect();
        assert_eq!(names, vec!["server", "alpha", "beta"]);
        let remote = &view.groups[0];
        assert_eq!(remote.location, "remote · vm");
        assert_eq!(remote.waiting, 1);
        let order: Vec<_> = remote
            .sessions
            .iter()
            .map(|s| s.identifier.as_str())
            .collect();
        assert_eq!(order, vec!["R-2", "R-1"]);
        assert_eq!(view.groups[2].error.as_deref(), Some("token required"));
    }

    #[test]
    fn push_script_hands_json_to_the_page() {
        let mut s = session("ENG-1", "running");
        s.title = "a\u{2028}b</script>".into();
        let view = aggregate(vec![DaemonSessions {
            terminal: Ok(AttachHost::Local),
            hub: None,
            tmux: None,
            key: "k".into(),
            name: "n".into(),
            remote: None,
            result: Ok(vec![s]),
        }]);
        let js = push_script(&view);
        assert!(js.starts_with("window.__itervoxSessions&&window.__itervoxSessions({"));
        assert!(js.contains(r#""identifier":"ENG-1""#));
        assert!(js.contains("a\\u2028b"));
        assert!(!js.contains('\u{2028}'));
    }

    #[test]
    fn page_actions_are_parsed_from_navigations() {
        assert_eq!(
            page_action(
                "tauri://localhost/__itervox/open-session?daemon=%2Fa%2FWORKFLOW.md&id=sess-1"
            ),
            Some(PageAction::Open {
                daemon: "/a/WORKFLOW.md".into(),
                session: "sess-1".into()
            })
        );
        assert_eq!(
            page_action("http://tauri.localhost/__itervox/ready"),
            Some(PageAction::Ready)
        );
        assert_eq!(page_action("tauri://localhost/sessions.html"), None);
        assert_eq!(
            page_action("tauri://localhost/__itervox/open-session?daemon=x"),
            None
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/open-session?daemon=x&id=%ZZ"),
            None
        );
    }

    #[test]
    fn session_links_open_the_dashboard_route() {
        assert_eq!(
            session_link("http://127.0.0.1:8090/", "sess-1"),
            "http://127.0.0.1:8090/sessions?id=sess-1"
        );
        assert_eq!(
            session_link("http://127.0.0.1:8090", "a b/c"),
            "http://127.0.0.1:8090/sessions?id=a%20b%2Fc"
        );
        assert_eq!(
            percent_decode(&percent_encode("x/y z?é")).unwrap(),
            "x/y z?é"
        );
    }

    /// A one-shot HTTP server answering `GET /api/v1/sessions` with `body`;
    /// reports the request line and Authorization header it saw.
    fn serve_sessions(body: &'static str) -> (String, std::sync::mpsc::Receiver<String>) {
        use std::io::{BufRead, BufReader, Write};
        let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = l.local_addr().unwrap();
        let (tx, rx) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            let (mut s, _) = l.accept().unwrap();
            let mut r = BufReader::new(s.try_clone().unwrap());
            let mut first = String::new();
            r.read_line(&mut first).unwrap();
            let mut auth = String::new();
            loop {
                let mut line = String::new();
                r.read_line(&mut line).unwrap();
                if line == "\r\n" || line.is_empty() {
                    break;
                }
                if line.to_ascii_lowercase().starts_with("authorization:") {
                    auth = line["authorization:".len()..].trim().to_string();
                }
            }
            tx.send(format!("{} {auth}", first.trim())).unwrap();
            write!(
                s,
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            )
            .unwrap();
        });
        (format!("http://{addr}/"), rx)
    }

    /// #178 acceptance: the Sessions window lists the running itervox
    /// sessions of every daemon — a local one and a remote one read through
    /// its tunnel's local end, each with its own token — with the session
    /// waiting for input badged (status) and sorted first.
    #[test]
    fn sessions_window_lists_sessions_from_local_and_remote_daemons() {
        let (local, local_seen) = serve_sessions(
            r#"{"generatedAt":"x","sessions":[{"id":"sess-l","owner":"itervox","identifier":"LOC-1","status":"running","backend":"claude"}]}"#,
        );
        let (remote, remote_seen) = serve_sessions(
            r#"{"generatedAt":"x","sessions":[{"id":"sess-w","owner":"itervox","identifier":"REM-2","status":"input_required","inputContext":"Which DB?"},{"id":"sess-r","owner":"itervox","identifier":"REM-1","status":"running","workerHost":"gpu-1"}]}"#,
        );
        let jobs = vec![
            SessionsJob {
                key: "/work/app/WORKFLOW.md".into(),
                url: local,
                token: Some("local-token".into()),
                name: "app".into(),
                remote: None,
                terminal: Ok(AttachHost::Local),
            },
            SessionsJob {
                key: "remote:prod:/srv/app/WORKFLOW.md".into(),
                url: remote,
                token: Some("remote-token".into()),
                name: "server".into(),
                remote: Some("PROD".into()),
                terminal: Ok(AttachHost::Local),
            },
        ];
        let view = read_all(&jobs, crate::client::fetch_sessions);
        assert_eq!(
            local_seen.recv().unwrap(),
            "GET /api/v1/sessions HTTP/1.1 Bearer local-token"
        );
        assert_eq!(
            remote_seen.recv().unwrap(),
            "GET /api/v1/sessions HTTP/1.1 Bearer remote-token"
        );
        assert_eq!((view.total, view.waiting), (3, 1));
        let g: Vec<_> = view
            .groups
            .iter()
            .map(|g| (g.name.as_str(), g.location.as_str()))
            .collect();
        assert_eq!(g, vec![("server", "remote · PROD"), ("app", "local")]);
        let first = &view.groups[0].sessions[0];
        assert_eq!(first.identifier, "REM-2");
        assert!(first.waiting());
        assert_eq!(view.groups[1].sessions[0].key, "sess-l");
    }

    #[test]
    fn an_unreadable_daemon_shows_its_error() {
        let jobs = vec![SessionsJob {
            key: "k".into(),
            url: "http://127.0.0.1:1/".into(),
            token: None,
            name: "down".into(),
            remote: None,
            terminal: Ok(AttachHost::Local),
        }];
        let view = read_all(&jobs, |_, _| Err(FetchError::Status(404)));
        assert!(view.groups[0]
            .error
            .as_deref()
            .unwrap()
            .contains("no Sessions API"));
        let view = read_all(&jobs, |_, _| Err(FetchError::Unauthorized));
        assert_eq!(view.groups[0].error.as_deref(), Some("token required"));
    }

    /// #178 step 3: sessions started by hand on a daemon's host are listed
    /// read-only after the daemon's own, named by title or directory, with
    /// why one still counts as running.
    #[test]
    fn sessions_window_lists_hand_started_sessions_after_own() {
        let body = br#"{"generatedAt":"x","sessions":[
          {"id":"hand-1","owner":"external","identifier":"","title":"Add health check","status":"exited","cwd":"/work/app","backend":"claude"},
          {"id":"hand-2","owner":"external","identifier":"","status":"running","cwd":"/work/app/svc","inUseReason":"codex process 42 has the transcript open"},
          {"id":"sess-w","owner":"itervox","identifier":"ENG-2","status":"input_required"},
          {"id":"","owner":"external","identifier":"","status":"exited","cwd":"/x"}
        ]}"#;
        let parsed = parse_sessions(body).unwrap();
        assert_eq!(parsed.len(), 3, "a row with no key is still skipped");
        let view = aggregate(vec![DaemonSessions {
            terminal: Ok(AttachHost::Local),
            hub: None,
            tmux: None,
            key: "/work/app/WORKFLOW.md".into(),
            name: "app".into(),
            remote: None,
            result: Ok(parsed),
        }]);
        assert_eq!((view.total, view.waiting, view.external), (3, 1, 2));
        let g = &view.groups[0];
        assert_eq!(g.external, 2);
        let order: Vec<_> = g
            .sessions
            .iter()
            .map(|s| (s.label.as_str(), s.external()))
            .collect();
        assert_eq!(
            order,
            vec![("ENG-2", false), ("Add health check", true), ("svc", true)]
        );
        assert_eq!(
            g.sessions[2].in_use_reason,
            "codex process 42 has the transcript open"
        );
        let js = push_script(&view);
        assert!(js.contains(r#""external":2"#));
        assert!(js.contains(r#""inUseReason":"codex process 42 has the transcript open""#));
    }

    /// Drift guard: the route and query parameter the links use are the
    /// ones the dashboard serves.
    #[test]
    fn session_route_matches_the_dashboard() {
        let app = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../web/src/App.tsx"
        ))
        .expect("web/src/App.tsx");
        assert!(app.contains(r#"path="/sessions""#));
        let page = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../web/src/pages/Sessions/index.tsx"
        ))
        .expect("web/src/pages/Sessions/index.tsx");
        assert!(page.contains("params.get('id')"));
        assert!(
            page.contains("params.get('new') === '1'"),
            "the dashboard opens the New session form on ?new=1"
        );
    }

    /// #178 tmux: a session in a tmux pane carries the window's "tmux" badge
    /// (and whether the dashboard can control it), a daemon without tmux
    /// shows the install warning instead of "New session…", and a daemon
    /// with tmux offers "New session…", which opens /sessions?new=1.
    #[test]
    fn sessions_window_shows_tmux_badge() {
        let with_tmux = br#"{"generatedAt":"x","tmux":{"available":true,"version":"tmux 3.4","installHint":"brew install tmux","control":true},"sessions":[
          {"id":"hand-1","owner":"external","identifier":"","status":"running","cwd":"/work/app","tmuxPane":{"id":"%3","label":"work:0.0"},"controllable":true},
          {"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","status":"running","cwd":"/work/app","tmuxPane":null,"controllable":true},
          {"id":"hand-2","owner":"external","identifier":"","status":"exited","cwd":"/work/app","tmuxPane":null,"controllable":false}
        ]}"#;
        let read = parse_read(with_tmux).unwrap();
        assert_eq!(read.tmux.as_ref().map(|t| t.available), Some(true));
        let s = &read.sessions;
        assert!(s[0].tmux && s[0].controllable);
        assert_eq!(s[0].tmux_label, "work:0.0");
        assert!(s[1].tmux, "a session itervox started in tmux is badged too");
        assert!(!s[2].tmux && !s[2].controllable);

        let without = br#"{"generatedAt":"x","tmux":{"available":false,"installHint":"brew install tmux","control":false},"sessions":[]}"#;
        let missing = parse_read(without).unwrap();
        let old = parse_read(br#"{"generatedAt":"x","sessions":[]}"#).unwrap();
        assert_eq!(old.tmux, None, "a daemon without tmux control");
        let daemon = |key: &str, read: SessionsRead| DaemonSessions {
            key: key.into(),
            name: key.into(),
            remote: None,
            result: Ok(read.sessions),
            tmux: read.tmux,
            terminal: Ok(AttachHost::Local),
            hub: None,
        };
        let view = aggregate(vec![
            daemon("a", read),
            daemon("b", missing),
            daemon("c", old),
        ]);
        let by = |k: &str| view.groups.iter().find(|g| g.daemon == k).unwrap();
        assert!(by("a").new_session && by("a").tmux_warning.is_none());
        assert!(!by("b").new_session);
        assert_eq!(
            by("b").tmux_warning.as_deref(),
            Some("tmux not found — install it to control sessions from here: brew install tmux")
        );
        assert!(!by("c").new_session && by("c").tmux_warning.is_none());
        let js = push_script(&view);
        assert!(js.contains(r#""tmux":true"#));
        assert!(js.contains(r#""tmuxLabel":"work:0.0""#));
        assert!(js.contains(r#""controllable":true"#));
        assert!(js.contains(r#""tmuxWarning":"tmux not found"#));
        assert!(js.contains(r#""newSession":true"#));

        let html = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../dist/sessions.html"
        ))
        .expect("desktop/dist/sessions.html");
        assert!(html.contains("el('span', s.controllable ? 'tmux controllable' : 'tmux', 'tmux')"));
        assert!(html.contains("el('p', 'tmux-warning', g.tmuxWarning)"));
        assert!(html.contains(NEW_SESSION_PATH));
        assert!(html.contains("'New session…'"));

        assert_eq!(
            page_action(
                "tauri://localhost/__itervox/new-session?daemon=%2Fwork%2Fapp%2FWORKFLOW.md"
            ),
            Some(PageAction::NewSession {
                daemon: "/work/app/WORKFLOW.md".into()
            })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/new-session?daemon="),
            None
        );
        assert_eq!(
            new_session_link("http://127.0.0.1:8090"),
            "http://127.0.0.1:8090/sessions?new=1"
        );
    }

    /// #278: "Open in Terminal" is offered for itervox's own tmux sessions
    /// and for hand-started ones the daemon lets the app control
    /// (`sessions.tmux_control`), never for read-only or ordinary sessions;
    /// a daemon whose host a terminal cannot reach says why instead; the
    /// app attaches only to what it offered.
    #[test]
    fn open_in_terminal_hidden_for_sessions_the_app_may_not_attach_to() {
        let body = br#"{"generatedAt":"x","tmux":{"available":true,"installHint":"","control":false},"sessions":[
          {"id":"sess-1","owner":"itervox","identifier":"ENG-1","status":"running"},
          {"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","status":"running","cwd":"/w","controllable":true,"attachCommand":"tmux attach -t itervox-abc123"},
          {"id":"hand-1","owner":"external","identifier":"","status":"running","cwd":"/w","tmuxPane":{"id":"%3","label":"work:0.0"},"controllable":false},
          {"id":"hand-2","owner":"external","identifier":"","status":"running","cwd":"/w/b","tmuxPane":{"id":"%4","label":"mine:1.0"},"controllable":true}
        ]}"#;
        let read = parse_read(body).unwrap();
        let attach: Vec<_> = read
            .sessions
            .iter()
            .map(|s| (s.key.as_str(), s.attach.as_str()))
            .collect();
        assert_eq!(
            attach,
            vec![
                ("sess-1", ""),
                ("itervox-abc123", "itervox-abc123"),
                ("hand-1", ""),
                ("hand-2", "mine")
            ]
        );
        let group = |terminal: Result<AttachHost, String>| {
            aggregate(vec![DaemonSessions {
                key: "/w/WORKFLOW.md".into(),
                name: "w".into(),
                remote: None,
                result: Ok(read.sessions.clone()),
                tmux: read.tmux.clone(),
                terminal,
                hub: None,
            }])
        };
        let view = group(Ok(AttachHost::Ssh {
            destination: "me@vm".into(),
        }));
        let g = &view.groups[0];
        let offered: Vec<_> = g
            .sessions
            .iter()
            .filter(|s| s.open_terminal)
            .map(|s| s.key.as_str())
            .collect();
        assert_eq!(offered, vec!["itervox-abc123", "hand-2"]);
        assert_eq!(g.terminal_note, None);
        let js = push_script(&view);
        assert!(js.contains(r#""openTerminal":true"#));
        assert!(
            !js.contains(r#""attach""#),
            "the tmux name stays in the app"
        );
        assert!(!js.contains("attachHost") && !js.contains("me@vm"));

        assert_eq!(
            terminal_target(&view, "/w/WORKFLOW.md", "itervox-abc123"),
            Some((
                AttachHost::Ssh {
                    destination: "me@vm".into()
                },
                "itervox-abc123".into()
            ))
        );
        assert_eq!(terminal_target(&view, "/w/WORKFLOW.md", "hand-1"), None);
        assert_eq!(terminal_target(&view, "/w/WORKFLOW.md", "sess-1"), None);
        assert_eq!(terminal_target(&view, "/other", "itervox-abc123"), None);

        let blocked = group(Err(crate::terminal::IAP_PORT_NOTE.into()));
        let g = &blocked.groups[0];
        assert!(g.sessions.iter().all(|s| !s.open_terminal));
        assert_eq!(
            g.terminal_note.as_deref(),
            Some(crate::terminal::IAP_PORT_NOTE)
        );
        assert_eq!(
            terminal_target(&blocked, "/w/WORKFLOW.md", "itervox-abc123"),
            None
        );
        // No note where there is nothing to attach to.
        let plain = aggregate(vec![DaemonSessions {
            key: "k".into(),
            name: "k".into(),
            remote: None,
            result: Ok(vec![session("ENG-1", "running")]),
            tmux: None,
            terminal: Err("no".into()),
            hub: None,
        }]);
        assert_eq!(plain.groups[0].terminal_note, None);

        assert_eq!(
            page_action(
                "tauri://localhost/__itervox/open-terminal?daemon=%2Fw%2FWORKFLOW.md&id=itervox-abc123"
            ),
            Some(PageAction::OpenTerminal {
                daemon: "/w/WORKFLOW.md".into(),
                session: "itervox-abc123".into()
            })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/open-terminal?daemon=x"),
            None
        );

        let html = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../dist/sessions.html"
        ))
        .expect("desktop/dist/sessions.html");
        assert!(html.contains(OPEN_TERMINAL_PATH));
        assert!(html.contains("if (s.openTerminal)"));
        assert!(html.contains("'Open in Terminal'"));
        assert!(html.contains("g.terminalNote"));
    }

    /// #278 phase 2: "Live terminal" is offered for the controllable
    /// sessions of a daemon that reports a live terminal (`tmux.terminal`)
    /// and is read on its own address — never through a host's hub, never
    /// for read-only or ordinary sessions, never from an older daemon — and
    /// the app opens only what it offered, one window per session.
    #[test]
    fn open_live_terminal_offered_only_where_the_daemon_offers_one() {
        let body = br#"{"generatedAt":"x","tmux":{"available":true,"installHint":"","control":true,"terminal":true,"terminalWrite":false},"sessions":[
          {"id":"sess-1","owner":"itervox","identifier":"ENG-1","status":"running"},
          {"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","title":"Fix the flaky test","status":"running","cwd":"/w","controllable":true,"attachCommand":"tmux attach -t itervox-abc123"},
          {"id":"hand-1","owner":"external","identifier":"","status":"running","cwd":"/w","tmuxPane":{"id":"%3","label":"work:0.0"},"controllable":false},
          {"id":"hand-2","owner":"external","identifier":"","status":"running","cwd":"/w/b","tmuxPane":{"id":"%4","label":"mine:1.0"},"controllable":true}
        ]}"#;
        let read = parse_read(body).unwrap();
        assert_eq!(read.tmux.as_ref().map(|t| t.terminal), Some(true));
        let daemon =
            |read: &SessionsRead, hub: Option<HubRoute>, remote: Option<&str>| DaemonSessions {
                key: "/w/WORKFLOW.md".into(),
                name: "w".into(),
                remote: remote.map(Into::into),
                result: Ok(read.sessions.clone()),
                tmux: read.tmux.clone(),
                // The live terminal does not need a terminal here (an IAP
                // port tunnel, Windows): only the daemon's own socket.
                terminal: Err(crate::terminal::IAP_PORT_NOTE.into()),
                hub,
            };
        let view = aggregate(vec![daemon(&read, None, Some("PROD"))]);
        let g = &view.groups[0];
        let offered: Vec<_> = g
            .sessions
            .iter()
            .filter(|s| s.live_terminal)
            .map(|s| s.key.as_str())
            .collect();
        assert_eq!(offered, vec!["itervox-abc123", "hand-2"]);
        assert!(g.sessions.iter().all(|s| !s.open_terminal));
        assert_eq!(g.live_terminal_note, None);
        let js = push_script(&view);
        assert!(js.contains(r#""liveTerminal":true"#));
        assert!(
            !js.contains(r#""remote""#),
            "the connection stays in the app"
        );

        let t = live_terminal_target(&view, "/w/WORKFLOW.md", "itervox-abc123").unwrap();
        assert_eq!(t.id, "itervox-abc123");
        assert_eq!(
            t.window,
            crate::terminal_window::window_label("/w/WORKFLOW.md", "itervox-abc123")
        );
        assert_eq!(t.title, "Fix the flaky test — w (PROD) — Live terminal");
        assert_eq!(
            live_terminal_target(&view, "/w/WORKFLOW.md", "itervox-abc123"),
            Some(t.clone()),
            "the same session finds the same window"
        );
        assert_ne!(
            live_terminal_target(&view, "/w/WORKFLOW.md", "hand-2")
                .unwrap()
                .window,
            t.window
        );
        assert_eq!(
            live_terminal_target(&view, "/w/WORKFLOW.md", "hand-1"),
            None
        );
        assert_eq!(
            live_terminal_target(&view, "/w/WORKFLOW.md", "sess-1"),
            None
        );
        assert_eq!(
            live_terminal_target(&view, "/other", "itervox-abc123"),
            None
        );

        assert!(g.sessions.iter().all(|s| !s.live_terminal_read_only));
        assert_eq!(t.hub_member, None);
        assert!(js.contains(r#""liveTerminalReadOnly":false"#));

        // Through a host's hub that does not say it brokers the terminal
        // (older than #334): no action, and a note saying why.
        let route = |terminal: bool| {
            Some(HubRoute {
                member: "app".into(),
                terminal,
            })
        };
        let old_hub = aggregate(vec![daemon(&read, route(false), Some("PROD"))]);
        assert!(old_hub.groups[0].sessions.iter().all(|s| !s.live_terminal));
        assert_eq!(
            old_hub.groups[0].live_terminal_note.as_deref(),
            Some(crate::terminal_window::HUB_NOTE)
        );
        assert_eq!(
            live_terminal_target(&old_hub, "/w/WORKFLOW.md", "itervox-abc123"),
            None
        );

        // A daemon without the live terminal (Windows, older): no action.
        for tmux in [
            r#""tmux":{"available":true,"installHint":"","control":true,"terminal":false}"#,
            r#""tmux":{"available":true,"installHint":"","control":true}"#,
            r#""tmux":{"available":false,"installHint":"","control":true,"terminal":true}"#,
        ] {
            let body = format!(
                r#"{{"generatedAt":"x",{tmux},"sessions":[{{"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","status":"running","cwd":"/w","controllable":true}}]}}"#
            );
            let r = parse_read(body.as_bytes()).unwrap();
            let v = aggregate(vec![daemon(&r, None, None)]);
            assert!(!v.groups[0].sessions[0].live_terminal, "{tmux}");
            assert_eq!(v.groups[0].live_terminal_note, None);
        }

        assert_eq!(
            page_action(
                "tauri://localhost/__itervox/open-live-terminal?daemon=%2Fw%2FWORKFLOW.md&id=itervox-abc123"
            ),
            Some(PageAction::OpenLiveTerminal {
                daemon: "/w/WORKFLOW.md".into(),
                session: "itervox-abc123".into()
            })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/open-live-terminal?id=x"),
            None
        );

        let html = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../dist/sessions.html"
        ))
        .expect("desktop/dist/sessions.html");
        assert!(html.contains(OPEN_LIVE_TERMINAL_PATH));
        assert!(html.contains("if (s.liveTerminal)"));
        assert!(html.contains("'Live terminal'"));
        assert!(html.contains("g.liveTerminalNote"));
        assert!(
            html.contains("'Open in Terminal'"),
            "Open in Terminal stays as it is"
        );
    }

    /// #334: through a host's hub that brokers the read-only pass-through
    /// for the app's token, the same sessions get "Live terminal
    /// (read-only)": one window per (hub, member, session), never the
    /// direct one's, a read-only title, and the target names the member so
    /// the window opens only on that route. Only where the member offers a
    /// terminal (tmux.terminal, a controllable session with an id).
    #[test]
    fn hub_live_terminal_is_read_only_and_offered_only_where_the_hub_offers_it() {
        let body = br#"{"generatedAt":"x","tmux":{"available":true,"installHint":"","control":true,"terminal":true},"sessions":[
          {"id":"sess-1","owner":"itervox","identifier":"ENG-1","status":"running"},
          {"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","title":"Fix the flaky test","status":"running","cwd":"/w","controllable":true},
          {"id":"hand-1","owner":"external","identifier":"","status":"running","cwd":"/w","tmuxPane":{"id":"%3","label":"work:0.0"},"controllable":false}
        ]}"#;
        let read = parse_read(body).unwrap();
        let key = "remote:c1//srv/WORKFLOW.md";
        let daemon = |read: &SessionsRead, hub: Option<HubRoute>| DaemonSessions {
            key: key.into(),
            name: "app".into(),
            remote: Some("PROD".into()),
            result: Ok(read.sessions.clone()),
            tmux: read.tmux.clone(),
            terminal: Err(crate::terminal::IAP_PORT_NOTE.into()),
            hub,
        };
        let hub = Some(HubRoute {
            member: "app".into(),
            terminal: true,
        });
        let view = aggregate(vec![daemon(&read, hub.clone())]);
        let g = &view.groups[0];
        let offered: Vec<_> = g
            .sessions
            .iter()
            .filter(|s| s.live_terminal)
            .map(|s| s.key.as_str())
            .collect();
        assert_eq!(offered, vec!["itervox-abc123"]);
        assert!(g
            .sessions
            .iter()
            .all(|s| s.live_terminal_read_only == s.live_terminal));
        assert_eq!(
            g.live_terminal_note.as_deref(),
            Some(crate::terminal_window::HUB_READ_ONLY_NOTE)
        );
        let js = push_script(&view);
        assert!(js.contains(r#""liveTerminalReadOnly":true"#));
        assert!(!js.contains("hubMember"), "the route stays in the app");

        let t = live_terminal_target(&view, key, "itervox-abc123").unwrap();
        assert_eq!(t.id, "itervox-abc123");
        assert_eq!(t.hub_member.as_deref(), Some("app"));
        assert_eq!(
            t.window,
            crate::terminal_window::hub_window_label(key, "app", "itervox-abc123")
        );
        assert_ne!(
            t.window,
            crate::terminal_window::window_label(key, "itervox-abc123"),
            "never the window of the direct (maybe read-write) terminal"
        );
        assert_eq!(
            t.title,
            "Fix the flaky test — app (PROD hub) — Live terminal (read-only)"
        );
        assert_eq!(live_terminal_target(&view, key, "sess-1"), None);
        assert_eq!(live_terminal_target(&view, key, "hand-1"), None);

        // The hub offers it, the member does not run one: no action, no note.
        for tmux in [
            r#""tmux":{"available":true,"installHint":"","control":true,"terminal":false}"#,
            r#""tmux":{"available":false,"installHint":"","control":true,"terminal":true}"#,
        ] {
            let body = format!(
                r#"{{"generatedAt":"x",{tmux},"sessions":[{{"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","status":"running","cwd":"/w","controllable":true}}]}}"#
            );
            let r = parse_read(body.as_bytes()).unwrap();
            let v = aggregate(vec![daemon(&r, hub.clone())]);
            assert!(!v.groups[0].sessions[0].live_terminal, "{tmux}");
            assert_eq!(v.groups[0].live_terminal_note, None, "{tmux}");
        }

        let html = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../dist/sessions.html"
        ))
        .expect("desktop/dist/sessions.html");
        assert!(
            html.contains("s.liveTerminalReadOnly ? 'Live terminal (read-only)' : 'Live terminal'")
        );
        // Same action either way: the app resolves the route itself.
        assert!(html.contains("openLiveTerminal(g.daemon, s.key)"));
    }

    /// The Sessions window reads a hub-routed daemon at its hub path; that
    /// read is marked with its member, and its sessions get a live terminal
    /// (read-only) only when the hub's answer said it brokers one.
    #[test]
    fn hub_routed_reads_are_marked() {
        let jobs = vec![
            SessionsJob {
                key: "a".into(),
                url: "http://127.0.0.1:50001/hub/p/app/".into(),
                token: None,
                name: "a".into(),
                remote: Some("PROD".into()),
                terminal: Ok(AttachHost::Local),
            },
            SessionsJob {
                key: "b".into(),
                url: "http://127.0.0.1:50002/".into(),
                token: None,
                name: "b".into(),
                remote: Some("PROD".into()),
                terminal: Ok(AttachHost::Local),
            },
        ];
        let body = br#"{"generatedAt":"x","tmux":{"available":true,"installHint":"","control":true,"terminal":true},"sessions":[{"id":"itervox-abc123","owner":"itervox","kind":"tmux","identifier":"","status":"running","cwd":"/w","controllable":true}]}"#;
        let view = read_all(&jobs, |_, _| Ok(parse_read(body).unwrap()));
        let by = |k: &str| view.groups.iter().find(|g| g.daemon == k).unwrap();
        assert!(!by("a").sessions[0].live_terminal, "no hub header: none");
        assert_eq!(by("a").hub_member.as_deref(), Some("app"));
        assert!(by("b").sessions[0].live_terminal);
        assert!(!by("b").sessions[0].live_terminal_read_only);
        assert_eq!(by("b").hub_member, None);

        // The hub's answer carried the header: read-only through the hub.
        let view = read_all(&jobs, |url, _| {
            let mut r = parse_read(body).unwrap();
            r.hub_terminal = crate::terminal_window::via_hub(url);
            Ok(r)
        });
        let by = |k: &str| view.groups.iter().find(|g| g.daemon == k).unwrap();
        assert!(by("a").sessions[0].live_terminal);
        assert!(by("a").sessions[0].live_terminal_read_only);
        assert!(by("b").sessions[0].live_terminal);
        assert!(!by("b").sessions[0].live_terminal_read_only);
    }

    /// Drift guard: the page navigates to the paths the window intercepts
    /// and defines the function the push script calls.
    #[test]
    fn page_uses_the_intercepted_paths() {
        let html = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../dist/sessions.html"
        ))
        .expect("desktop/dist/sessions.html");
        assert!(html.contains(OPEN_PATH));
        assert!(html.contains(READY_PATH));
        assert!(html.contains("window.__itervoxSessions ="));
        assert!(
            html.contains("'origin', 'started outside itervox'"),
            "hand-started sessions are labelled in the list"
        );
        assert!(html.contains("s.label"));
        assert!(html.contains(TERMINAL_COMMAND_PATH));
        assert!(html.contains("view.terminal"));
        assert!(html.contains("window.__itervoxTerminalSaved ="));
    }

    /// #278: the terminal command is saved through an intercepted
    /// navigation; the view carries the label, the field's text and why a
    /// stored value is not used.
    #[test]
    fn terminal_command_setting_in_the_sessions_window() {
        assert_eq!(
            page_action(
                "tauri://localhost/__itervox/terminal-command?value=%5B%22ghostty%22%2C%22-e%22%2C%22%7Bcommand%7D%22%5D"
            ),
            Some(PageAction::SetTerminalCommand {
                value: r#"["ghostty","-e","{command}"]"#.into()
            })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/terminal-command?value="),
            Some(PageAction::SetTerminalCommand { value: "".into() })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/terminal-command"),
            Some(PageAction::SetTerminalCommand { value: "".into() })
        );
        assert_eq!(
            page_action("tauri://localhost/__itervox/terminal-command?value=%ZZ"),
            None
        );

        use crate::platform::Os;
        let default = TerminalPref::of(None, Os::Linux);
        assert_eq!(default, TerminalPref::default());
        assert_eq!(default.label, "Open in Terminal");
        let good = serde_json::json!(["ghostty", "-e", "{command}"]);
        let p = TerminalPref::of(Some(&good), Os::Linux);
        assert_eq!(p.label, "Open in ghostty");
        assert_eq!(p.command, r#"["ghostty","-e","{command}"]"#);
        assert_eq!(p.error, None);
        let bad = serde_json::json!(["ghostty", "-e"]);
        let p = TerminalPref::of(Some(&bad), Os::Linux);
        assert_eq!(p.label, "Open in Terminal");
        assert_eq!(p.command, r#"["ghostty","-e"]"#);
        assert!(p.error.unwrap().contains("{command}"));

        let mut view = aggregate(vec![]);
        view.terminal = TerminalPref::of(Some(&good), Os::Linux);
        let js = push_script(&view);
        assert!(js.contains(r#""terminal":{"label":"Open in ghostty","command":"[\"ghostty\",\"-e\",\"{command}\"]"}"#), "{js}");
    }
}
