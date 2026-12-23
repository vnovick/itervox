//! The terminal window (#278 phase 2): one app window per tmux session,
//! showing the daemon's own live terminal (#298) of that session.
//!
//! Reuse, not a copy: the window loads the daemon's dashboard at
//! [`TERMINAL_PAGE_PATH`] (`web/src/pages/TerminalWindow`), a page that
//! renders only the Sessions page's live terminal — the same xterm.js
//! renderer, ticket request (through `authedFetch`) and socket (through
//! `web/src/auth/terminalSocket.ts`). The app bundles no terminal of its
//! own and adds no write path: the daemon decides read-only or read-write
//! from the token's scope and `sessions.terminal_write`, and the page
//! shows the mode the daemon granted.
//!
//! Auth: the page is loaded from the daemon's origin — a local daemon's
//! address, or the local end of a remote daemon's SSH or IAP tunnel — and
//! gets the token the app already holds for that daemon from the
//! origin-guarded initialization script of [`crate::dashboard`], which
//! writes it to the window's `sessionStorage`. The URL never carries it,
//! so it is not in the webview history, the daemon's request log, or
//! anything the window could be restored from; it is gone with the window.
//!
//! Origin: the socket is opened by that page, so its `Origin` is the
//! page's origin and its `Host` the same `127.0.0.1:<port>` (a tunnel
//! forwards the bytes unchanged): the daemon's same-origin check passes,
//! exactly as it does for the app's dashboard windows.
//!
//! Through a host's hub (a project the app reads at `/hub/p/<member>/` on
//! the hub's tunnel, #232) the terminal is the hub's READ-ONLY
//! pass-through (#334): the window loads the same page from the hub's
//! dashboard, `<hub>/hub/p/<member>/sessions/terminal?id=…`, with the hub
//! token the app holds for that connection, handed over the same way and
//! bound to the hub's origin; the page asks the hub for a read ticket, and
//! the hub brokers it and relays no keystroke. It is offered only where
//! the hub says it brokers it for the app's token (every proxied response
//! carries [`HUB_TERMINAL_HEADER`]: read); a hub older than that gets
//! [`HUB_NOTE`] instead. Such a window has its own key per (hub, member,
//! session) ([`hub_window_label`]) and says read-only in its title
//! ([`hub_window_title`]).
//!
//! Closing the window closes the socket: the daemon detaches, and tmux
//! keeps the session running.
//!
//! New session: a project's dashboard webview in an app window that has
//! just started a tmux session asks for that session's window by
//! navigating to [`OPEN_LIVE_TERMINAL_PATH`]`?id=<session id>` on its own
//! origin, as it asks for a companion window
//! ([`crate::companion_window`]). The webview's navigation handler
//! intercepts that ([`live_terminal_request`]) and opens this window for
//! the project the webview shows, on the route it shows it through (its
//! daemon's address, or its host's hub, read-only). Only the id of a
//! session itervox starts (`itervox-<6 hex>`,
//! [`crate::terminal::is_itervox_session`]) is accepted: the page names a
//! session, never a window, a URL or a command. The dashboard knows it may
//! by the [`crate::dashboard::DESKTOP_FEATURES_GLOBAL`] list (it holds
//! [`FEATURE`]); a browser tab has neither and keeps the session in the
//! dashboard.

use crate::dashboard::origin_of;
use crate::sessions::{percent_decode, percent_encode};

/// The dashboard route of the terminal window's page (without the leading
/// slash), `web/src/pages/TerminalWindow/terminalWindowPath.ts`
/// `TERMINAL_WINDOW_PATH`.
pub const TERMINAL_PAGE_PATH: &str = "sessions/terminal";

/// Why a daemon reached through its host's hub has no "Live terminal": the
/// hub did not say it brokers the read-only terminal (an older hub).
pub const HUB_NOTE: &str =
    "The host's hub does not offer the live terminal (update itervox on the host): open the session's dashboard on the daemon's own tunnel, or use Open in Terminal.";

/// What a group read through its host's hub says while it offers the live
/// terminal: always read-only there.
pub const HUB_READ_ONLY_NOTE: &str =
    "Through the host's hub the live terminal is read-only: type in the session from its own dashboard, or use Open in Terminal.";

/// The response header a hub sets on every proxied response to a token
/// that may open the read-only live terminal through it, with the value
/// [`HUB_TERMINAL_READ`] (internal/hub `TerminalHeader`, drift-checked).
pub const HUB_TERMINAL_HEADER: &str = "X-Itervox-Hub-Terminal";
/// [`HUB_TERMINAL_HEADER`]'s value (internal/hub `TerminalHeaderRead`).
pub const HUB_TERMINAL_READ: &str = "read";

/// The window's size (logical pixels), and the smallest it may be resized to.
pub const WINDOW_SIZE: (f64, f64) = (960.0, 600.0);
pub const MIN_WINDOW_SIZE: (f64, f64) = (480.0, 280.0);

/// The prefix of a hub-proxied dashboard path (`/hub/p/<project>/`).
const HUB_PATH: &str = "/hub/p/";

/// The path a dashboard webview navigates to (on its own origin) to ask the
/// app for the live terminal window of a session it just started:
/// `?id=<session id>` (web/src/utils/liveTerminalWindow.ts
/// `DESKTOP_OPEN_LIVE_TERMINAL_PATH`).
pub const OPEN_LIVE_TERMINAL_PATH: &str = "/__itervox/open-live-terminal";

/// The feature the dashboard's initialization script announces
/// ([`crate::dashboard::DESKTOP_FEATURES_GLOBAL`]): the dashboard may ask
/// for a new session's live terminal window through
/// [`OPEN_LIVE_TERMINAL_PATH`] (web/src/utils/liveTerminalWindow.ts
/// `LIVE_TERMINAL_WINDOW_FEATURE`).
pub const FEATURE: &str = "live_terminal_window";

/// The session id behind a navigation of a dashboard webview whose page is
/// bound to `origin` asking for a new session's live terminal window, or
/// `None` for any other navigation (which the webview then handles as
/// before). Only a navigation to [`OPEN_LIVE_TERMINAL_PATH`] on that same
/// origin counts, with exactly one `id` and nothing else, and only the id
/// of a tmux session itervox started ([`crate::terminal::is_itervox_session`]).
pub fn live_terminal_request(origin: &str, url: &str) -> Option<String> {
    if origin_of(url).as_deref() != Some(origin) {
        return None;
    }
    let rest = url.split_once("://").map(|(_, r)| r)?;
    let path_and_query = &rest[rest.find('/')?..];
    let path_and_query = path_and_query.split('#').next().unwrap_or("");
    let (path, query) = path_and_query.split_once('?')?;
    if path != OPEN_LIVE_TERMINAL_PATH {
        return None;
    }
    let mut id = None;
    for pair in query.split('&') {
        let v = pair.strip_prefix("id=")?;
        if id.is_some() {
            return None;
        }
        id = Some(percent_decode(v)?);
    }
    id.filter(|i| crate::terminal::is_itervox_session(i))
}

/// The hub member `url` (a daemon's API base) goes through: the
/// `/hub/p/<member>/` segment, as it is in the URL; `None` for a daemon's
/// own address.
pub fn hub_member(url: &str) -> Option<String> {
    let path = url
        .split_once("://")
        .and_then(|(_, rest)| rest.find('/').map(|i| &rest[i..]))?;
    let after = path.strip_prefix(HUB_PATH)?;
    let member = after.split(['/', '?', '#']).next().unwrap_or("");
    (!member.is_empty()).then(|| member.to_string())
}

/// Whether `url` (a daemon's API base) goes through a host's hub.
pub fn via_hub(url: &str) -> bool {
    hub_member(url).is_some()
}

/// The terminal page of session `id` at `base`:
/// `{base}sessions/terminal?id=<id>`. It carries no token.
pub fn page_link(base: &str, id: &str) -> String {
    let mut b = base.to_string();
    if !b.ends_with('/') {
        b.push('/');
    }
    format!("{b}{TERMINAL_PAGE_PATH}?id={}", percent_encode(id))
}

/// The window key of session `id` of `daemon`: stable, so a second
/// "Live terminal" finds the window already open, and only `[a-z0-9-]`
/// as Tauri requires. The window's label is this key plus a generation
/// (`-<n>`), so a rebuilt window ([`Reopen::Rebuild`]) never waits for
/// the stale one's label to be released.
pub fn window_label(daemon: &str, id: &str) -> String {
    let mut h: u64 = 0xcbf29ce484222325;
    for b in daemon.bytes().chain([0u8]).chain(id.bytes()) {
        h ^= u64::from(b);
        h = h.wrapping_mul(0x100000001b3);
    }
    format!("terminal-{h:016x}")
}

/// The window key of session `id` of hub member `member` of `daemon` (its
/// key, which names the connection and so the hub): one window per (hub,
/// member, session), never the key of the same session opened on the
/// daemon's own tunnel ([`window_label`]), whose terminal may be
/// read-write.
pub fn hub_window_label(daemon: &str, member: &str, id: &str) -> String {
    let mut h: u64 = 0xcbf29ce484222325;
    for b in "hub"
        .bytes()
        .chain([0u8])
        .chain(daemon.bytes())
        .chain([0u8])
        .chain(member.bytes())
        .chain([0u8])
        .chain(id.bytes())
    {
        h ^= u64::from(b);
        h = h.wrapping_mul(0x100000001b3);
    }
    format!("terminal-hub-{h:016x}")
}

/// The title of a window opened through the host's hub: it says so, and
/// that the terminal is read-only.
pub fn hub_window_title(session: &str, project: &str, remote: Option<&str>) -> String {
    let via = match remote.filter(|r| !r.is_empty()) {
        Some(r) => format!("{r} hub"),
        None => "hub".to_string(),
    };
    format!("{session} — {project} ({via}) — Live terminal (read-only)")
}

/// The window's title: the session, then the project (and the remote
/// connection, for a remote daemon).
pub fn window_title(session: &str, project: &str, remote: Option<&str>) -> String {
    let project = match remote.filter(|r| !r.is_empty()) {
        Some(r) => format!("{project} ({r})"),
        None => project.to_string(),
    };
    format!("{session} — {project} — Live terminal")
}

/// Whether the terminal window may navigate to `url`: only pages of the
/// daemon's own origin (the page reloading, or a reconnect), and
/// `about:blank`, which some webviews route through the handler and which
/// carries nothing (the token script is origin-guarded, so it never runs
/// there); a link out goes nowhere.
pub fn navigation_allowed(origin: &str, url: &str) -> bool {
    url == "about:blank" || origin_of(url).is_some_and(|o| o == origin)
}

/// What a terminal window was built with: the daemon origin its page and
/// token script are bound to, and a fingerprint of that token. Never the
/// token itself, and never logged or persisted: the fingerprint is a hash
/// keyed per process, only compared in memory.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Built {
    origin: String,
    token: Option<u64>,
}

impl Built {
    pub fn new(origin: &str, token: Option<&str>) -> Self {
        Built {
            origin: origin.to_string(),
            token: token.map(token_fingerprint),
        }
    }
}

/// A keyed (random per process) hash of `token`.
fn token_fingerprint(token: &str) -> u64 {
    use std::hash::BuildHasher;
    static KEY: std::sync::OnceLock<std::collections::hash_map::RandomState> =
        std::sync::OnceLock::new();
    KEY.get_or_init(Default::default).hash_one(token)
}

/// What "Live terminal" does with the session's window.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Reopen {
    /// No window yet: build one.
    Create,
    /// The window was built for this origin and token: show and focus it.
    Focus,
    /// The window was built for another origin or token (the daemon
    /// restarted with a new token or port, or its tunnel reconnected on
    /// another local port): its page and token script are dead, so close
    /// it and build a fresh one. A window's initialization script cannot
    /// be changed in place: this is the dashboard windows' `Replace`
    /// (`rail::switch_plan`).
    Rebuild,
}

/// The plan for the session's window: `open` whether one is open, `held`
/// what it was built with (`None` when unknown), `next` the daemon's
/// current target.
pub fn reopen_plan(open: bool, held: Option<&Built>, next: &Built) -> Reopen {
    match (open, held) {
        (false, _) => Reopen::Create,
        (true, Some(h)) if h == next => Reopen::Focus,
        (true, _) => Reopen::Rebuild,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The page link is the daemon's route, and nothing in it is a
    /// credential: the window's URL is safe to keep.
    #[test]
    fn terminal_page_link_carries_no_token() {
        assert_eq!(
            page_link("http://127.0.0.1:8090/", "itervox-abc123"),
            "http://127.0.0.1:8090/sessions/terminal?id=itervox-abc123"
        );
        assert_eq!(
            page_link("http://127.0.0.1:50001", "a b/c"),
            "http://127.0.0.1:50001/sessions/terminal?id=a%20b%2Fc"
        );
        let link = page_link("http://127.0.0.1:8090/", "itervox-abc123");
        assert!(!link.contains("token"));
        // The token reaches the window only through the origin-guarded
        // initialization script.
        let script =
            crate::dashboard::token_init_script(&origin_of(&link).unwrap(), "secret-token-value");
        assert!(script.contains("window.location.origin!==\"http://127.0.0.1:8090\""));
        assert!(script.contains("sessionStorage.setItem"));
        assert!(!link.contains("secret-token-value"));
    }

    /// One window per session: the label is stable for a session and
    /// differs between sessions and between daemons.
    #[test]
    fn terminal_window_label_is_one_per_session() {
        let a = window_label("/w/WORKFLOW.md", "itervox-abc123");
        assert_eq!(a, window_label("/w/WORKFLOW.md", "itervox-abc123"));
        assert!(a.starts_with("terminal-"));
        assert!(a
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-'));
        assert_ne!(a, window_label("/w/WORKFLOW.md", "itervox-def456"));
        assert_ne!(a, window_label("/v/WORKFLOW.md", "itervox-abc123"));
        // The separator keeps (daemon, id) pairs apart.
        assert_ne!(window_label("ab", "c"), window_label("a", "bc"));
        // Never a dashboard window's label.
        assert_ne!(a, crate::dashboard::window_label("/w/WORKFLOW.md"));
    }

    #[test]
    fn terminal_window_title_names_session_and_project() {
        assert_eq!(
            window_title("itervox-abc123", "app", None),
            "itervox-abc123 — app — Live terminal"
        );
        assert_eq!(
            window_title("ENG-1", "server", Some("PROD")),
            "ENG-1 — server (PROD) — Live terminal"
        );
        assert_eq!(
            window_title("ENG-1", "server", Some("")),
            "ENG-1 — server — Live terminal"
        );
    }

    #[test]
    fn terminal_window_detects_hub_routes() {
        assert!(via_hub("http://127.0.0.1:50001/hub/p/app/"));
        assert!(!via_hub("http://127.0.0.1:50001/"));
        assert!(!via_hub("http://127.0.0.1:8090"));
        assert!(!via_hub("http://127.0.0.1:8090/x/hub/p/app/"));
    }

    #[test]
    fn terminal_window_stays_on_the_daemon_origin() {
        let o = "http://127.0.0.1:50001";
        assert!(navigation_allowed(
            o,
            "http://127.0.0.1:50001/sessions/terminal?id=x"
        ));
        assert!(!navigation_allowed(o, "http://127.0.0.1:8090/"));
        assert!(!navigation_allowed(o, "https://example.com/"));
        assert!(!navigation_allowed(o, "file:///etc/passwd"));
    }

    /// `about:blank` carries no token and is allowed; nothing that only
    /// looks like it is.
    #[test]
    fn terminal_window_allows_about_blank() {
        let o = "http://127.0.0.1:50001";
        assert!(navigation_allowed(o, "about:blank"));
        assert!(!navigation_allowed(o, "about:blank#x"));
        assert!(!navigation_allowed(o, "about:srcdoc"));
        assert!(!navigation_allowed(o, "data:text/html,hi"));
        assert!(!navigation_allowed(o, "javascript:alert(1)"));
    }

    /// Same target → focus; a changed origin (new port, tunnel reconnect)
    /// or token (daemon restart), or a token gained or lost → rebuild; no
    /// window → create. The fingerprint never shows the token.
    #[test]
    fn terminal_window_reopen_rebuilds_on_changed_origin_or_token() {
        let o = "http://127.0.0.1:50001";
        let built = Built::new(o, Some("tok-1"));
        assert_eq!(
            reopen_plan(true, Some(&built), &Built::new(o, Some("tok-1"))),
            Reopen::Focus
        );
        assert_eq!(
            reopen_plan(true, Some(&built), &Built::new(o, Some("tok-2"))),
            Reopen::Rebuild
        );
        assert_eq!(
            reopen_plan(
                true,
                Some(&built),
                &Built::new("http://127.0.0.1:50002", Some("tok-1"))
            ),
            Reopen::Rebuild
        );
        assert_eq!(
            reopen_plan(true, Some(&built), &Built::new(o, None)),
            Reopen::Rebuild
        );
        let none = Built::new(o, None);
        assert_eq!(
            reopen_plan(true, Some(&none), &Built::new(o, None)),
            Reopen::Focus
        );
        // A window whose build is unknown is not trusted.
        assert_eq!(reopen_plan(true, None, &built), Reopen::Rebuild);
        assert_eq!(reopen_plan(false, Some(&built), &built), Reopen::Create);
        assert_eq!(reopen_plan(false, None, &built), Reopen::Create);
        assert!(!format!("{built:?}").contains("tok-1"));
    }

    #[test]
    fn terminal_window_reads_the_hub_member() {
        assert_eq!(
            hub_member("http://127.0.0.1:50001/hub/p/app/").as_deref(),
            Some("app")
        );
        assert_eq!(
            hub_member("http://127.0.0.1:50001/hub/p/my%20app/sessions/terminal?id=x").as_deref(),
            Some("my%20app")
        );
        assert_eq!(hub_member("http://127.0.0.1:50001/hub/p/"), None);
        assert_eq!(hub_member("http://127.0.0.1:50001/hub/"), None);
        assert_eq!(hub_member("http://127.0.0.1:8090/"), None);
        assert_eq!(hub_member("http://127.0.0.1:8090/x/hub/p/app/"), None);
    }

    /// #334: through a host's hub the window opens the hub's page for the
    /// member, `<hub>/hub/p/<member>/sessions/terminal?id=…`: the Sessions
    /// window's link rebased onto the hub route (remote_model::rebase_url,
    /// what dash::target does), with no token in it; the token reaches the
    /// window only through the script bound to the hub's origin.
    #[test]
    fn hub_terminal_page_link_carries_no_token_and_is_the_hubs() {
        let hub_base = "http://127.0.0.1:50001/hub/p/app/";
        let link = crate::remote_model::rebase_url(
            &page_link("http://127.0.0.1/", "itervox-abc123"),
            hub_base,
        );
        assert_eq!(
            link,
            "http://127.0.0.1:50001/hub/p/app/sessions/terminal?id=itervox-abc123"
        );
        assert_eq!(page_link(hub_base, "itervox-abc123"), link);
        assert_eq!(hub_member(&link).as_deref(), Some("app"));
        assert!(!link.contains("token"));
        let origin = origin_of(&link).unwrap();
        assert_eq!(origin, "http://127.0.0.1:50001");
        let script = crate::dashboard::token_init_script(&origin, "hub-token-value");
        assert!(script.contains("window.location.origin!==\"http://127.0.0.1:50001\""));
        assert!(!link.contains("hub-token-value"));
    }

    /// One window per (hub, member, session), never the window of the same
    /// session opened on the daemon's own tunnel.
    #[test]
    fn hub_terminal_window_label_is_one_per_hub_member_session() {
        let k = "remote:c1//srv/WORKFLOW.md";
        let a = hub_window_label(k, "app", "itervox-abc123");
        assert_eq!(a, hub_window_label(k, "app", "itervox-abc123"));
        assert!(a.starts_with("terminal-hub-"));
        assert!(a
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-'));
        assert_ne!(a, hub_window_label(k, "app", "itervox-def456"));
        assert_ne!(a, hub_window_label(k, "app2", "itervox-abc123"));
        assert_ne!(
            a,
            hub_window_label("remote:c2//srv/WORKFLOW.md", "app", "itervox-abc123")
        );
        assert_ne!(
            hub_window_label(k, "ab", "c"),
            hub_window_label(k, "a", "bc")
        );
        assert_ne!(a, window_label(k, "itervox-abc123"));
        assert_ne!(a, crate::dashboard::window_label(k));
    }

    #[test]
    fn hub_terminal_window_title_says_hub_and_read_only() {
        assert_eq!(
            hub_window_title("ENG-1", "server", Some("PROD")),
            "ENG-1 — server (PROD hub) — Live terminal (read-only)"
        );
        assert_eq!(
            hub_window_title("ENG-1", "server", None),
            "ENG-1 — server (hub) — Live terminal (read-only)"
        );
    }

    /// The hub window stays on the hub's origin: not the member's own
    /// address, not another site.
    #[test]
    fn hub_terminal_window_stays_on_the_hub_origin() {
        let o = "http://127.0.0.1:50001";
        assert!(navigation_allowed(
            o,
            "http://127.0.0.1:50001/hub/p/app/sessions/terminal?id=x"
        ));
        assert!(navigation_allowed(o, "about:blank"));
        assert!(!navigation_allowed(
            o,
            "http://127.0.0.1:8090/sessions/terminal?id=x"
        ));
        assert!(!navigation_allowed(o, "https://example.com/hub/p/app/"));
    }

    /// Drift guard: the header the app reads is the one the hub sets.
    #[test]
    fn hub_terminal_header_matches_the_hub() {
        let go = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../internal/hub/terminal.go"
        ))
        .expect("internal/hub/terminal.go");
        assert!(go.contains(&format!("= \"{HUB_TERMINAL_HEADER}\"")));
        assert!(go.contains(&format!("TerminalHeaderRead = \"{HUB_TERMINAL_READ}\"")));
    }

    /// Drift guard: the route the app opens is the one the dashboard
    /// renders as the terminal-only page.
    /// The dashboard asks for a new session's window by a navigation on
    /// its own origin, naming only a session itervox started; anything
    /// else is an ordinary navigation.
    #[test]
    fn live_terminal_request_is_parsed_from_the_dashboards_navigation() {
        let o = "http://127.0.0.1:8090";
        assert_eq!(
            live_terminal_request(
                o,
                "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc123"
            )
            .as_deref(),
            Some("itervox-abc123")
        );
        assert_eq!(
            live_terminal_request(
                o,
                "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-0f9e8d#x"
            )
            .as_deref(),
            Some("itervox-0f9e8d")
        );
        // The hub's dashboard asks on the hub's origin, at the root path.
        assert_eq!(
            live_terminal_request(
                "http://127.0.0.1:50001",
                "http://127.0.0.1:50001/__itervox/open-live-terminal?id=itervox-abc123"
            )
            .as_deref(),
            Some("itervox-abc123")
        );
        // Not this origin: another daemon, another site, a scheme.
        for other in [
            "http://127.0.0.1:8091/__itervox/open-live-terminal?id=itervox-abc123",
            "https://example.com/__itervox/open-live-terminal?id=itervox-abc123",
            "https://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc123",
            "tauri://localhost/__itervox/open-live-terminal?id=itervox-abc123",
            "about:blank",
        ] {
            assert_eq!(live_terminal_request(o, other), None, "{other}");
        }
        // Not the action path, or not exactly one id of a session itervox
        // started: a hand-started session, a tmux target, a path, anything
        // that is not `itervox-<6 lowercase hex>`, or an extra parameter.
        for bad in [
            "http://127.0.0.1:8090/",
            "http://127.0.0.1:8090/sessions/terminal?id=itervox-abc123",
            "http://127.0.0.1:8090/hub/p/app/__itervox/open-live-terminal?id=itervox-abc123",
            "http://127.0.0.1:8090/__itervox/open-live-terminalx?id=itervox-abc123",
            "http://127.0.0.1:8090/__itervox/open-live-terminal/?id=itervox-abc123",
            "http://127.0.0.1:8090/__itervox/open-live-terminal",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=work",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-ABC123",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc1234",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc12",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc12g",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc123%3B%20id",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=..%2Fapi",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=%ZZ",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc123&id=itervox-def456",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?id=itervox-abc123&url=https://x",
            "http://127.0.0.1:8090/__itervox/open-live-terminal?ID=itervox-abc123",
        ] {
            assert_eq!(live_terminal_request(o, bad), None, "{bad}");
        }
    }

    /// The feature the dashboard's script announces is this module's, next
    /// to the companion window's.
    #[test]
    fn live_terminal_feature_is_announced_to_the_dashboard() {
        let s = crate::dashboard::dashboard_init_script("http://127.0.0.1:8090", Some("tok"));
        assert!(s.contains(&format!("\"{FEATURE}\"")), "{s}");
        assert!(
            s.contains(&format!("\"{}\"", crate::companion_window::FEATURE)),
            "{s}"
        );
        // The terminal-only window and the hub window get no feature list.
        assert!(
            !crate::dashboard::token_init_script("http://127.0.0.1:8090", "tok").contains(FEATURE)
        );
    }

    /// The dashboard asks with this module's feature name and path.
    #[test]
    fn live_terminal_request_matches_the_dashboard() {
        let web = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../web/src/utils/liveTerminalWindow.ts"
        ))
        .expect("web/src/utils/liveTerminalWindow.ts");
        assert!(web.contains(&format!("LIVE_TERMINAL_WINDOW_FEATURE = '{FEATURE}'")));
        assert!(web.contains(&format!(
            "DESKTOP_OPEN_LIVE_TERMINAL_PATH = '{OPEN_LIVE_TERMINAL_PATH}'"
        )));
        assert!(web.contains("?id=${encodeURIComponent(id)}"));
    }

    #[test]
    fn terminal_page_path_matches_the_dashboard() {
        let path = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../web/src/pages/TerminalWindow/terminalWindowPath.ts"
        ))
        .expect("web/src/pages/TerminalWindow/terminalWindowPath.ts");
        assert!(path.contains(&format!("TERMINAL_WINDOW_PATH = '/{TERMINAL_PAGE_PATH}'")));
        assert!(path.contains("get('id')"));
        // #334: the page renders under a hub project's basename too.
        assert!(path.contains("ctx.mode === 'hubProject'"));
        let app = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../web/src/App.tsx"
        ))
        .expect("web/src/App.tsx");
        assert!(app.contains("if (isTerminalWindowPath())"));
    }
}
