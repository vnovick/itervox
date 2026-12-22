//! The companion window: one app window per issue, showing the daemon's
//! "Plan & review" companion page of that issue.
//!
//! Built like the terminal window ([`crate::terminal_window`], read its
//! module doc): the window loads the daemon's dashboard at
//! [`COMPANION_PAGE_PATH`]`/{identifier}` (optional `?mode=plan|run|review`),
//! a page of the daemon's own SPA. The app bundles nothing of the page and
//! adds no write path: what the page may do is what the daemon grants the
//! token (its scope), exactly as in a dashboard window.
//!
//! Auth: the page is loaded from the daemon's origin (a local daemon's
//! address, or the local end of a remote daemon's tunnel) and gets the
//! token the app already holds for that daemon from the origin-guarded
//! initialization script of [`crate::dashboard`]. The URL never carries
//! it. The window may only navigate within that origin
//! ([`crate::terminal_window::navigation_allowed`]), and is rebuilt when the
//! daemon's origin or token changed since it was built
//! ([`crate::terminal_window::reopen_plan`]).
//!
//! Through a host's hub (a project the app reads at `/hub/p/<member>/` on
//! the hub's tunnel, #232) the window loads the hub's page for the member,
//! `<hub>/hub/p/<member>/companion/<identifier>`, with the hub token, bound
//! to the hub's origin. Such a window has its own key per (hub, member,
//! issue) ([`hub_window_label`]) and says in its title that it goes
//! through the hub ([`hub_window_title`]). It does not say read-only: the
//! hub proxies a member's viewer and operator routes with the member token
//! matching the hub token's scope (internal/hub/proxy.go), so the page's
//! own scope checks decide what it offers, as in the hub's dashboard.
//!
//! The request: a project's dashboard webview in an app window asks for
//! the window by navigating to [`OPEN_COMPANION_PATH`]`?id=<identifier>`
//! (`&mode=plan|run|review`) on its own origin; the webview's navigation
//! handler intercepts that ([`companion_request`]) and opens the window for
//! the project that webview shows. The dashboard knows it may by the
//! [`crate::dashboard::DESKTOP_FEATURES_GLOBAL`] list its initialization
//! script sets (it holds [`FEATURE`]); a browser tab has neither.

use crate::dashboard::origin_of;
use crate::sessions::{percent_decode, percent_encode};

/// The dashboard route of the companion page (without the leading slash),
/// followed by `/{identifier}`.
pub const COMPANION_PAGE_PATH: &str = "companion";

/// The path a dashboard webview navigates to (on its own origin) to ask the
/// app for an issue's companion window: `?id=<identifier>&mode=<mode>`.
pub const OPEN_COMPANION_PATH: &str = "/__itervox/open-companion";

/// The feature the dashboard's initialization script announces
/// ([`crate::dashboard::DESKTOP_FEATURES_GLOBAL`]): the dashboard may ask
/// for a companion window through [`OPEN_COMPANION_PATH`].
pub const FEATURE: &str = "companion_window";

/// The window's size (logical pixels), and the smallest it may be resized to.
pub const WINDOW_SIZE: (f64, f64) = (1280.0, 860.0);
pub const MIN_WINDOW_SIZE: (f64, f64) = (640.0, 420.0);

/// The longest identifier the window accepts.
const MAX_IDENTIFIER: usize = 64;

/// The page's mode (`?mode=`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Mode {
    Plan,
    Run,
    Review,
}

impl Mode {
    pub fn parse(s: &str) -> Option<Mode> {
        match s {
            "plan" => Some(Mode::Plan),
            "run" => Some(Mode::Run),
            "review" => Some(Mode::Review),
            _ => None,
        }
    }

    pub fn as_str(self) -> &'static str {
        match self {
            Mode::Plan => "plan",
            Mode::Run => "run",
            Mode::Review => "review",
        }
    }
}

/// Whether `id` is a plain tracker identifier: 1–64 ASCII letters, digits,
/// `-`, `_` and `.`, not only dots (never `.` or `..`, which a URL path
/// would resolve); a GitHub issue's `#<digits>` too (the GitHub adapter's
/// identifier, internal/tracker/github/normalize.go), whose `#` the page
/// link escapes. Nothing else ever reaches a URL.
pub fn valid_identifier(id: &str) -> bool {
    if id.is_empty() || id.len() > MAX_IDENTIFIER {
        return false;
    }
    if let Some(n) = id.strip_prefix('#') {
        return !n.is_empty() && n.bytes().all(|b| b.is_ascii_digit());
    }
    id.bytes()
        .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.'))
        && !id.bytes().all(|b| b == b'.')
}

/// The companion page of issue `id` at `base`:
/// `{base}companion/<id>[?mode=<mode>]`. `None` for an identifier
/// [`valid_identifier`] refuses. It carries no token.
pub fn page_link(base: &str, id: &str, mode: Option<Mode>) -> Option<String> {
    if !valid_identifier(id) {
        return None;
    }
    let mut b = base.to_string();
    if !b.ends_with('/') {
        b.push('/');
    }
    let mut link = format!("{b}{COMPANION_PAGE_PATH}/{}", percent_encode(id));
    if let Some(m) = mode {
        link.push_str("?mode=");
        link.push_str(m.as_str());
    }
    Some(link)
}

/// FNV-1a over `parts`, a NUL byte between two parts (as the terminal
/// window's labels), so `("ab", "c")` and `("a", "bc")` differ.
fn fnv(parts: &[&str]) -> u64 {
    let mut h: u64 = 0xcbf29ce484222325;
    for (i, p) in parts.iter().enumerate() {
        let sep: &[u8] = if i > 0 { &[0] } else { &[] };
        for &b in sep.iter().chain(p.as_bytes()) {
            h ^= u64::from(b);
            h = h.wrapping_mul(0x100000001b3);
        }
    }
    h
}

/// The window key of issue `id` of `daemon`: stable, so a second request
/// finds the window already open (whatever its mode), and only `[a-z0-9-]`
/// as Tauri requires. The window's label is this key plus a generation, as
/// for the terminal window.
pub fn window_label(daemon: &str, id: &str) -> String {
    format!("companion-{:016x}", fnv(&[daemon, id]))
}

/// The window key of issue `id` of hub member `member` of `daemon` (the
/// connection's key): one window per (hub, member, issue), never the key of
/// the same issue opened on the daemon's own tunnel ([`window_label`]).
pub fn hub_window_label(daemon: &str, member: &str, id: &str) -> String {
    format!("companion-hub-{:016x}", fnv(&["hub", daemon, member, id]))
}

/// The window's title: the issue, then the project (and the remote
/// connection, for a remote daemon), like the terminal window's.
pub fn window_title(id: &str, project: &str, remote: Option<&str>) -> String {
    let project = match remote.filter(|r| !r.is_empty()) {
        Some(r) => format!("{project} ({r})"),
        None => project.to_string(),
    };
    format!("{id} — {project} — Plan & review")
}

/// The title of a window opened through the host's hub: it says so.
pub fn hub_window_title(id: &str, project: &str, remote: Option<&str>) -> String {
    let via = match remote.filter(|r| !r.is_empty()) {
        Some(r) => format!("{r} hub"),
        None => "hub".to_string(),
    };
    format!("{id} — {project} ({via}) — Plan & review")
}

/// What a dashboard webview asked for: the issue's companion window.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CompanionRequest {
    pub identifier: String,
    pub mode: Option<Mode>,
}

/// The companion request behind a navigation of a dashboard webview whose
/// page is bound to `origin`, or `None` for any other navigation (which the
/// webview then performs as before). Only a navigation to
/// [`OPEN_COMPANION_PATH`] on that same origin counts, with a valid `id`;
/// an unknown `mode` is dropped (the page picks its own).
pub fn companion_request(origin: &str, url: &str) -> Option<CompanionRequest> {
    if origin_of(url).as_deref() != Some(origin) {
        return None;
    }
    let rest = url.split_once("://").map(|(_, r)| r)?;
    let path_and_query = &rest[rest.find('/')?..];
    let path_and_query = path_and_query.split('#').next().unwrap_or("");
    let (path, query) = path_and_query
        .split_once('?')
        .unwrap_or((path_and_query, ""));
    if path != OPEN_COMPANION_PATH {
        return None;
    }
    let mut identifier = None;
    let mut mode = None;
    for pair in query.split('&') {
        let (k, v) = pair.split_once('=').unwrap_or((pair, ""));
        match k {
            "id" => identifier = percent_decode(v),
            "mode" => mode = percent_decode(v).as_deref().and_then(Mode::parse),
            _ => {}
        }
    }
    let identifier = identifier.filter(|i| valid_identifier(i))?;
    Some(CompanionRequest { identifier, mode })
}

/// The companion request behind a page asking for `/companion/<id>` (the
/// dashboard's `companionHref`, opened in a new window when the page does
/// not know it runs in the app) on the same `origin`; `None` otherwise.
pub fn companion_page_request(origin: &str, url: &str) -> Option<CompanionRequest> {
    if origin_of(url).as_deref() != Some(origin) {
        return None;
    }
    let rest = url.split_once("://").map(|(_, r)| r)?;
    let path_and_query = &rest[rest.find('/')?..];
    let path_and_query = path_and_query.split('#').next().unwrap_or("");
    let (path, query) = path_and_query
        .split_once('?')
        .unwrap_or((path_and_query, ""));
    let id = path.strip_prefix("/companion/")?.trim_end_matches('/');
    if id.contains('/') {
        return None;
    }
    let identifier = percent_decode(id).filter(|i| valid_identifier(i))?;
    let mode = query
        .split('&')
        .find_map(|p| p.strip_prefix("mode="))
        .and_then(percent_decode)
        .as_deref()
        .and_then(Mode::parse);
    Some(CompanionRequest { identifier, mode })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::terminal_window::{hub_member, navigation_allowed, reopen_plan, Built, Reopen};

    #[test]
    fn companion_identifier_is_a_plain_tracker_identifier() {
        for ok in [
            "ENG-1",
            "itv_412",
            "v1.2",
            "a",
            "local-3",
            "#12",
            &"A".repeat(64),
        ] {
            assert!(valid_identifier(ok), "{ok:?}");
        }
        for bad in [
            "",
            ".",
            "..",
            "...",
            "ENG 1",
            "ENG/1",
            "../x",
            "ENG-1?mode=x",
            "ENG-1#x",
            "#",
            "#1a",
            "a#1",
            "%2E%2E",
            "ENG-é",
            "ENG\n1",
            &"A".repeat(65),
        ] {
            assert!(!valid_identifier(bad), "{bad:?}");
        }
    }

    /// The page link is the daemon's route, and nothing in it is a
    /// credential: the window's URL is safe to keep.
    #[test]
    fn companion_page_link_carries_no_token() {
        assert_eq!(
            page_link("http://127.0.0.1:8090/", "ENG-1", None).as_deref(),
            Some("http://127.0.0.1:8090/companion/ENG-1")
        );
        assert_eq!(
            page_link("http://127.0.0.1:50001", "ITV-412", Some(Mode::Plan)).as_deref(),
            Some("http://127.0.0.1:50001/companion/ITV-412?mode=plan")
        );
        assert_eq!(
            page_link("http://127.0.0.1:8090/", "ENG-1", Some(Mode::Run)).as_deref(),
            Some("http://127.0.0.1:8090/companion/ENG-1?mode=run")
        );
        assert_eq!(
            page_link("http://127.0.0.1:8090/", "ENG-1", Some(Mode::Review)).as_deref(),
            Some("http://127.0.0.1:8090/companion/ENG-1?mode=review")
        );
        // A GitHub issue's `#` is escaped, so it is part of the path.
        assert_eq!(
            page_link("http://127.0.0.1:8090/", "#12", None).as_deref(),
            Some("http://127.0.0.1:8090/companion/%2312")
        );
        // No URL is built for anything else.
        assert_eq!(page_link("http://127.0.0.1:8090/", "../api", None), None);
        assert_eq!(page_link("http://127.0.0.1:8090/", "a/b", None), None);
        assert_eq!(page_link("http://127.0.0.1:8090/", "", None), None);

        let link = page_link("http://127.0.0.1:8090/", "ENG-1", Some(Mode::Plan)).unwrap();
        assert!(!link.contains("token"));
        let script =
            crate::dashboard::token_init_script(&origin_of(&link).unwrap(), "secret-token-value");
        assert!(script.contains("window.location.origin!==\"http://127.0.0.1:8090\""));
        assert!(script.contains("sessionStorage.setItem"));
        assert!(!link.contains("secret-token-value"));
    }

    #[test]
    fn companion_modes_round_trip() {
        for m in [Mode::Plan, Mode::Run, Mode::Review] {
            assert_eq!(Mode::parse(m.as_str()), Some(m));
        }
        assert_eq!(Mode::parse("Plan"), None);
        assert_eq!(Mode::parse(""), None);
        assert_eq!(Mode::parse("edit"), None);
    }

    /// One window per issue: the label is stable for an issue and differs
    /// between issues and between daemons, and is never a terminal or
    /// dashboard window's.
    #[test]
    fn companion_window_label_is_one_per_issue() {
        let a = window_label("/w/WORKFLOW.md", "ENG-1");
        assert_eq!(a, window_label("/w/WORKFLOW.md", "ENG-1"));
        assert!(a.starts_with("companion-"));
        assert!(a
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-'));
        assert_ne!(a, window_label("/w/WORKFLOW.md", "ENG-2"));
        assert_ne!(a, window_label("/v/WORKFLOW.md", "ENG-1"));
        // The separator keeps (daemon, id) pairs apart.
        assert_ne!(window_label("ab", "c"), window_label("a", "bc"));
        assert_ne!(
            a,
            crate::terminal_window::window_label("/w/WORKFLOW.md", "ENG-1")
        );
        assert_ne!(a, crate::dashboard::window_label("/w/WORKFLOW.md"));
    }

    /// One window per (hub, member, issue), never the window of the same
    /// issue opened on the daemon's own tunnel.
    #[test]
    fn hub_companion_window_label_is_one_per_hub_member_issue() {
        let k = "remote:c1//srv/WORKFLOW.md";
        let a = hub_window_label(k, "app", "ENG-1");
        assert_eq!(a, hub_window_label(k, "app", "ENG-1"));
        assert!(a.starts_with("companion-hub-"));
        assert!(a
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-'));
        assert_ne!(a, hub_window_label(k, "app", "ENG-2"));
        assert_ne!(a, hub_window_label(k, "app2", "ENG-1"));
        assert_ne!(
            a,
            hub_window_label("remote:c2//srv/WORKFLOW.md", "app", "ENG-1")
        );
        assert_ne!(
            hub_window_label(k, "ab", "c"),
            hub_window_label(k, "a", "bc")
        );
        assert_ne!(a, window_label(k, "ENG-1"));
        assert_ne!(
            a,
            crate::terminal_window::hub_window_label(k, "app", "ENG-1")
        );
    }

    #[test]
    fn companion_window_title_names_issue_and_project() {
        assert_eq!(
            window_title("ENG-1", "app", None),
            "ENG-1 — app — Plan & review"
        );
        assert_eq!(
            window_title("ENG-1", "server", Some("PROD")),
            "ENG-1 — server (PROD) — Plan & review"
        );
        assert_eq!(
            window_title("ENG-1", "server", Some("")),
            "ENG-1 — server — Plan & review"
        );
    }

    #[test]
    fn hub_companion_window_title_says_hub() {
        assert_eq!(
            hub_window_title("ENG-1", "server", Some("PROD")),
            "ENG-1 — server (PROD hub) — Plan & review"
        );
        assert_eq!(
            hub_window_title("ENG-1", "server", None),
            "ENG-1 — server (hub) — Plan & review"
        );
    }

    /// Through a host's hub the window opens the hub's page for the member:
    /// the link rebased onto the hub route (what dash::target does for a
    /// remote daemon), with no token in it; the token reaches the window
    /// only through the script bound to the hub's origin.
    #[test]
    fn hub_companion_page_link_carries_no_token_and_is_the_hubs() {
        let hub_base = "http://127.0.0.1:50001/hub/p/app/";
        let link = crate::remote_model::rebase_url(
            &page_link("http://127.0.0.1/", "ENG-1", Some(Mode::Review)).unwrap(),
            hub_base,
        );
        assert_eq!(
            link,
            "http://127.0.0.1:50001/hub/p/app/companion/ENG-1?mode=review"
        );
        assert_eq!(
            page_link(hub_base, "ENG-1", Some(Mode::Review)).as_deref(),
            Some(link.as_str())
        );
        assert_eq!(hub_member(&link).as_deref(), Some("app"));
        assert!(!link.contains("token"));
        let origin = origin_of(&link).unwrap();
        assert_eq!(origin, "http://127.0.0.1:50001");
        let script = crate::dashboard::token_init_script(&origin, "hub-token-value");
        assert!(script.contains("window.location.origin!==\"http://127.0.0.1:50001\""));
        assert!(!link.contains("hub-token-value"));
    }

    /// The window stays on the origin its token script is bound to.
    #[test]
    fn companion_window_stays_on_the_daemon_origin() {
        let o = "http://127.0.0.1:50001";
        assert!(navigation_allowed(
            o,
            "http://127.0.0.1:50001/companion/ENG-1?mode=plan"
        ));
        assert!(navigation_allowed(
            o,
            "http://127.0.0.1:50001/hub/p/app/companion/ENG-1"
        ));
        assert!(navigation_allowed(o, "about:blank"));
        assert!(!navigation_allowed(
            o,
            "http://127.0.0.1:8090/companion/ENG-1"
        ));
        assert!(!navigation_allowed(
            o,
            "https://example.com/companion/ENG-1"
        ));
    }

    /// Same target → focus; a changed origin or token → rebuild.
    #[test]
    fn companion_window_reopen_rebuilds_on_changed_origin_or_token() {
        let o = "http://127.0.0.1:8090";
        let built = Built::new(o, Some("tok-1"));
        assert_eq!(
            reopen_plan(true, Some(&built), &Built::new(o, Some("tok-1"))),
            Reopen::Focus
        );
        assert_eq!(
            reopen_plan(true, Some(&built), &Built::new(o, Some("tok-2"))),
            Reopen::Rebuild
        );
        assert_eq!(reopen_plan(false, None, &built), Reopen::Create);
    }

    /// The dashboard asks for the window by a navigation on its own origin;
    /// anything else is an ordinary navigation.
    #[test]
    fn companion_request_is_parsed_from_the_dashboards_navigation() {
        let o = "http://127.0.0.1:8090";
        assert_eq!(
            companion_request(
                o,
                "http://127.0.0.1:8090/__itervox/open-companion?id=ENG-1&mode=plan"
            ),
            Some(CompanionRequest {
                identifier: "ENG-1".into(),
                mode: Some(Mode::Plan),
            })
        );
        assert_eq!(
            companion_request(
                o,
                "http://127.0.0.1:8090/__itervox/open-companion?mode=review&id=%2312"
            ),
            Some(CompanionRequest {
                identifier: "#12".into(),
                mode: Some(Mode::Review),
            })
        );
        // An unknown mode is dropped, not refused.
        assert_eq!(
            companion_request(
                o,
                "http://127.0.0.1:8090/__itervox/open-companion?id=ENG-1&mode=edit"
            ),
            Some(CompanionRequest {
                identifier: "ENG-1".into(),
                mode: None,
            })
        );
        assert_eq!(
            companion_request(o, "http://127.0.0.1:8090/__itervox/open-companion?id=ENG-1"),
            Some(CompanionRequest {
                identifier: "ENG-1".into(),
                mode: None,
            })
        );
        // Not this origin: another daemon, another site, a scheme.
        for other in [
            "http://127.0.0.1:8091/__itervox/open-companion?id=ENG-1",
            "https://example.com/__itervox/open-companion?id=ENG-1",
            "tauri://localhost/__itervox/open-companion?id=ENG-1",
            "about:blank",
        ] {
            assert_eq!(companion_request(o, other), None, "{other}");
        }
        // Not the action path, or no valid identifier.
        for bad in [
            "http://127.0.0.1:8090/",
            "http://127.0.0.1:8090/companion/ENG-1",
            "http://127.0.0.1:8090/hub/p/app/__itervox/open-companion?id=ENG-1",
            "http://127.0.0.1:8090/__itervox/open-companionx?id=ENG-1",
            "http://127.0.0.1:8090/__itervox/open-companion",
            "http://127.0.0.1:8090/__itervox/open-companion?id=",
            "http://127.0.0.1:8090/__itervox/open-companion?id=..",
            "http://127.0.0.1:8090/__itervox/open-companion?id=a%2Fb",
            "http://127.0.0.1:8090/__itervox/open-companion?id=%ZZ",
        ] {
            assert_eq!(companion_request(o, bad), None, "{bad}");
        }
        // The hub's dashboard asks on the hub's origin, at the root path.
        assert_eq!(
            companion_request(
                "http://127.0.0.1:50001",
                "http://127.0.0.1:50001/__itervox/open-companion?id=ENG-1"
            )
            .map(|r| r.identifier)
            .as_deref(),
            Some("ENG-1")
        );
    }

    /// The feature the dashboard's script announces is this module's.
    #[test]
    fn companion_feature_is_announced_to_the_dashboard() {
        let s = crate::dashboard::dashboard_init_script("http://127.0.0.1:8090", None);
        assert!(
            s.contains(&format!(
                "window.{}=[\"{FEATURE}\"];",
                crate::dashboard::DESKTOP_FEATURES_GLOBAL
            )),
            "{s}"
        );
    }

    #[test]
    fn the_companion_page_in_a_new_window_is_the_companion_window() {
        let o = "http://127.0.0.1:8090";
        assert_eq!(
            companion_page_request(o, "http://127.0.0.1:8090/companion/ENG-7?mode=review"),
            Some(CompanionRequest {
                identifier: "ENG-7".into(),
                mode: Some(Mode::Review)
            })
        );
        assert_eq!(
            companion_page_request(o, "http://127.0.0.1:8090/companion/ENG-7/"),
            Some(CompanionRequest {
                identifier: "ENG-7".into(),
                mode: None
            })
        );
        assert_eq!(
            companion_page_request(o, "http://127.0.0.1:8091/companion/ENG-7"),
            None
        );
        assert_eq!(
            companion_page_request(o, "http://127.0.0.1:8090/companion/"),
            None
        );
        assert_eq!(
            companion_page_request(o, "http://127.0.0.1:8090/companion/a/b"),
            None
        );
        assert_eq!(
            companion_page_request(o, "http://127.0.0.1:8090/issues"),
            None
        );
    }
}
