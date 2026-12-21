//! The app's levers on the daemons (#213, #375): the tray's Pause all
//! agents, Resume all agents and Halt all agents now…, and the Sessions
//! window's Stop.
//!
//! They act on the daemons the app reads, with the routes and tokens it
//! reads them with ([`SessionsJob`], the Sessions window's reads): a local
//! daemon at its own address, a remote one through its tunnel or through
//! its host's hub (`hub/p/<member>/`, with the hub token). Everything goes
//! through each daemon's API; nothing here writes to an agent's process.
//! This module sends the requests (in parallel, each bounded by
//! [`client::CONTROL_TIMEOUT`]) and words the confirmations and failures;
//! `app.rs` shows the dialogs, off the main thread.

use crate::client::{self, FetchError};
use crate::sessions::SessionsJob;

/// The reason a halt from the tray records on each daemon (#375).
pub const HALT_REASON: &str = "Halted from the Itervox app";
/// The reason a Stop from the Sessions window records on the issue (#375).
pub const STOP_REASON: &str = "Stopped from the Itervox app";

/// The halt confirmation's title and confirming button.
pub const HALT_TITLE: &str = "Halt all agents?";
pub const HALT_BUTTON: &str = "Halt all agents";
/// The Stop confirmation's title and confirming button.
pub const STOP_TITLE: &str = "Stop this agent?";
pub const STOP_BUTTON: &str = "Stop agent";
/// The other button of both confirmations.
pub const CANCEL_BUTTON: &str = "Cancel";

/// How a dialog names a daemon: its project, with a remote one's
/// connection in parentheses.
pub fn daemon_label(j: &SessionsJob) -> String {
    match j.remote.as_deref() {
        Some(c) if !c.is_empty() => format!("{} ({c})", j.name),
        _ => j.name.clone(),
    }
}

/// The halt confirmation, under [`HALT_TITLE`]: how many daemons, that
/// every running agent stops now, that nothing starts until resumed, and
/// what is kept (resuming dispatch leaves the stopped issues paused, one
/// by one, as the daemon does). `unreached` names the daemons the halt
/// cannot reach and so leaves running ([`unreached`]).
pub fn halt_confirmation(daemons: usize, unreached: &[String]) -> String {
    let (count, them) = if daemons == 1 {
        ("1 daemon".to_string(), "it")
    } else {
        (format!("{daemons} daemons"), "them")
    };
    let mut text = format!(
        "This halts {count}. Every agent running on {them} stops now, and nothing new starts until you choose Resume all agents.\n\nWorkspaces and branches are kept; stopped issues stay paused until you resume them."
    );
    if !unreached.is_empty() {
        let it = if unreached.len() == 1 { "it" } else { "them" };
        text.push_str(&format!(
            "\n\nNot halted, because the app cannot reach {it}: {}.",
            unreached.join(", ")
        ));
    }
    text
}

/// The daemons the app knows of but cannot send to (no token it can use,
/// or a tunnel that is not up): the names in `known` (key, name) whose key
/// is not one of `jobs`.
pub fn unreached(known: &[(String, String)], jobs: &[SessionsJob]) -> Vec<String> {
    known
        .iter()
        .filter(|(key, _)| !jobs.iter().any(|j| j.key == *key))
        .map(|(_, name)| name.clone())
        .collect()
}

/// The Stop confirmation, under [`STOP_TITLE`], for the agent on
/// `identifier` of `project`.
pub fn stop_confirmation(identifier: &str, project: &str) -> String {
    format!(
        "The agent working on {identifier} in {project} stops now, and the issue stays paused until you resume it.\n\nIts workspace and branch are kept."
    )
}

/// Why a control request failed, as the dialogs say it.
pub fn why(e: &FetchError) -> String {
    match e {
        FetchError::Status(403) => {
            "refused (HTTP 403): the app's token for this daemon needs operator scope".into()
        }
        FetchError::Status(503) => "the daemon is busy (HTTP 503); try again".into(),
        e => e.to_string(),
    }
}

/// Why a halt failed: [`why`], and a daemon older than the halt (404).
fn halt_why(e: &FetchError) -> String {
    match e {
        FetchError::Status(404) => {
            "this daemon has no halt yet (update it); Pause all agents still stops new runs there"
                .into()
        }
        e => why(e),
    }
}

/// Runs `act` on every daemon in parallel and returns one line per
/// failure, "name: why", in the order of `jobs`.
pub fn run_all<F>(jobs: &[SessionsJob], act: F) -> Vec<String>
where
    F: Fn(&SessionsJob) -> Result<(), String> + Sync,
{
    let act = &act;
    std::thread::scope(|s| {
        let handles: Vec<_> = jobs.iter().map(|j| s.spawn(move || act(j))).collect();
        handles
            .into_iter()
            .zip(jobs)
            .filter_map(|(h, j)| {
                let failed = match h.join() {
                    Ok(res) => res.err(),
                    Err(_) => Some("the request failed".to_string()),
                };
                failed.map(|e| format!("{}: {e}", daemon_label(j)))
            })
            .collect()
    })
}

/// Pauses (or resumes) all dispatch on every daemon in `jobs` (#213);
/// running agents continue. A resume also ends a halt (#375).
pub fn set_dispatch_all(jobs: &[SessionsJob], paused: bool) -> Vec<String> {
    run_all(jobs, |j| {
        client::set_dispatch_paused(&j.url, j.token.as_deref(), paused).map_err(|e| why(&e))
    })
}

/// Halts every daemon in `jobs` (#375), recording [`HALT_REASON`].
pub fn halt_all(jobs: &[SessionsJob]) -> Vec<String> {
    run_all(jobs, |j| {
        client::halt(&j.url, j.token.as_deref(), HALT_REASON).map_err(|e| halt_why(&e))
    })
}

/// Stops the agent on `identifier` of the daemon `job` reaches (#375),
/// recording [`STOP_REASON`]; `None` when that daemon can no longer be
/// reached.
pub fn stop(job: Option<&SessionsJob>, identifier: &str) -> Result<(), String> {
    let j = job.ok_or("its daemon can no longer be reached")?;
    client::stop_issue(&j.url, j.token.as_deref(), identifier, STOP_REASON).map_err(|e| match e {
        FetchError::Status(404) => "it is no longer running".to_string(),
        e => why(&e),
    })
}

/// A failure dialog: `lead`, then one line per daemon.
pub fn failure_message(lead: &str, failures: &[String]) -> String {
    format!("{lead}\n{}", failures.join("\n"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::client::tests::Recorder;
    use crate::model::Core;
    use crate::projects::SavedProjects;
    use crate::remote::{token_key, Connection, HubListing, RemoteDaemon, Remotes, Transport};
    use crate::remote_model::RemoteCore;
    use crate::status::DaemonRecord;
    use crate::terminal::AttachHost;
    use crate::token::{MemoryTokenStore, TokenStore};
    use crate::tunnel::{TunnelPhase, TunnelStatus};

    fn port(url: &str) -> u16 {
        url.trim_end_matches('/')
            .rsplit(':')
            .next()
            .unwrap()
            .parse()
            .unwrap()
    }

    fn up(id: &str, port: u16) -> TunnelStatus {
        TunnelStatus {
            id: id.into(),
            local_port: port,
            phase: TunnelPhase::Up,
            pid: Some(1),
            starts: 1,
            last_error: None,
        }
    }

    fn job(name: &str, remote: Option<&str>, url: &str, token: Option<&str>) -> SessionsJob {
        SessionsJob {
            key: format!("/{name}/WORKFLOW.md"),
            url: url.into(),
            token: token.map(Into::into),
            name: name.into(),
            remote: remote.map(Into::into),
            terminal: Ok(AttachHost::Local),
        }
    }

    /// #375: Halt all reaches every daemon the app reads — a local one at
    /// its own address with the token the app holds for it, a remote one
    /// through its own tunnel with its token, and a remote one through its
    /// host's hub (`hub/p/<member>/`) with the hub token — and sends the
    /// reason. A daemon that refuses is named in the failures; the others
    /// are halted all the same. Resume all goes the same routes.
    #[test]
    fn halt_all_reaches_local_and_remote_daemons_through_their_routes() {
        let local = Recorder::start(|_| (200, r#"{"dispatchPaused":{"halt":true}}"#));
        let hub = Recorder::start(|_| (200, r#"{"dispatchPaused":{"halt":true}}"#));
        let solo = Recorder::start(|path| {
            if path.ends_with("/halt") {
                (403, r#"{"error":{"code":"insufficient_scope"}}"#)
            } else {
                (200, r#"{"dispatchPaused":null}"#)
            }
        });

        // A local daemon the app started (its supervisor token).
        let tokens = MemoryTokenStore::default();
        tokens
            .set("/work/app/WORKFLOW.md", "local-token-123456")
            .unwrap();
        let rec = DaemonRecord {
            schema_version: 1,
            pid: 7,
            workflow: "/work/app/WORKFLOW.md".into(),
            url: local.url.clone(),
            token_required: true,
            token_source: "supervisor".into(),
            ..Default::default()
        };
        let core = Core::new(SavedProjects::default());
        let mut jobs = core.session_jobs(&[rec], &tokens, &|_: &str| None::<String>);

        // A remote host whose hub covers "alpha"; "solo" has its own tunnel.
        let daemon = |name: &str, port: u16| RemoteDaemon {
            workflow: format!("/srv/{name}/WORKFLOW.md"),
            remote_host: "127.0.0.1".into(),
            remote_port: port,
            token_required: true,
            token_source: "generated".into(),
            token_file: format!("/srv/{name}/.itervox/api-token"),
            local_port: 0,
        };
        let mut c = Connection::new(
            "prod".into(),
            "Prod".into(),
            Transport::Ssh {
                destination: "me@box".into(),
            },
        );
        c.daemons = vec![daemon("alpha", 8090), daemon("solo", 8093)];
        let listing: HubListing = serde_json::from_str(
            r#"{"hub": {"schema_version": 1, "pid": 4, "url": "http://127.0.0.1:8089/hub/",
                 "host": "127.0.0.1", "port": 8089, "version": "v0.3.4",
                 "workflow": "/srv/alpha/WORKFLOW.md", "started_at": ""},
               "members": [
                 {"name": "alpha", "workflow": "/srv/alpha/WORKFLOW.md", "url": "", "pid": 1, "version": ""}]}"#,
        )
        .unwrap();
        c.hub = listing.hub_for(&c.daemons);
        let remotes = Remotes {
            connections: vec![c],
        };
        let remote_tokens = MemoryTokenStore::default();
        remote_tokens
            .set("remote/prod/hub", "hub-token-123456")
            .unwrap();
        let solo_key = token_key("prod", "/srv/solo/WORKFLOW.md");
        remote_tokens.set(&solo_key, "solo-token-123456").unwrap();
        let tunnels = vec![
            up("remote/prod/hub", port(&hub.url)),
            up(&solo_key, port(&solo.url)),
        ];
        jobs.extend(RemoteCore::new(0).session_jobs(&remotes, &tunnels, &remote_tokens));

        let routes: Vec<(String, String, Option<String>)> = jobs
            .iter()
            .map(|j| (daemon_label(j), j.url.clone(), j.token.clone()))
            .collect();
        assert_eq!(
            routes,
            [
                (
                    "app".to_string(),
                    local.url.clone(),
                    Some("local-token-123456".to_string())
                ),
                (
                    "alpha (Prod)".to_string(),
                    format!("{}hub/p/alpha/", hub.url),
                    Some("hub-token-123456".to_string())
                ),
                (
                    "solo (Prod)".to_string(),
                    solo.url.clone(),
                    Some("solo-token-123456".to_string())
                ),
            ]
        );

        let failed = halt_all(&jobs);
        assert_eq!(
            failed,
            ["solo (Prod): refused (HTTP 403): the app's token for this daemon needs operator scope"]
        );
        let reason = serde_json::json!({ "reason": HALT_REASON });
        for (server, request, auth) in [
            (&local, "POST /api/v1/halt", "Bearer local-token-123456"),
            (
                &hub,
                "POST /hub/p/alpha/api/v1/halt",
                "Bearer hub-token-123456",
            ),
            (&solo, "POST /api/v1/halt", "Bearer solo-token-123456"),
        ] {
            let seen = server.seen();
            assert_eq!(seen.len(), 1, "{request}: {seen:?}");
            assert_eq!(seen[0].request, request);
            assert_eq!(seen[0].auth, auth);
            assert_eq!(seen[0].json(), reason, "{request}");
        }

        // Resume all agents ends the halts on the same routes.
        assert!(set_dispatch_all(&jobs, false).is_empty());
        let last = |r: &Recorder| r.seen().last().map(|s| (s.request.clone(), s.auth.clone()));
        assert_eq!(
            last(&local),
            Some((
                "POST /api/v1/dispatch/resume".into(),
                "Bearer local-token-123456".into()
            ))
        );
        assert_eq!(
            last(&hub),
            Some((
                "POST /hub/p/alpha/api/v1/dispatch/resume".into(),
                "Bearer hub-token-123456".into()
            ))
        );
        assert_eq!(
            last(&solo),
            Some((
                "POST /api/v1/dispatch/resume".into(),
                "Bearer solo-token-123456".into()
            ))
        );
    }

    /// A daemon older than the halt (404) and a busy one (503) are named
    /// with what to do; an unreachable one with why.
    #[test]
    fn halt_failures_say_what_to_do() {
        let old = Recorder::start(|_| (404, "{}"));
        let busy = Recorder::start(|_| (503, "{}"));
        let failed = halt_all(&[
            job("old", None, &old.url, None),
            job("busy", Some("EU"), &busy.url, Some("t")),
            job("gone", None, "http://127.0.0.1:1/", None),
        ]);
        assert_eq!(failed.len(), 3, "{failed:?}");
        assert_eq!(
            failed[0],
            "old: this daemon has no halt yet (update it); Pause all agents still stops new runs there"
        );
        assert_eq!(
            failed[1],
            "busy (EU): the daemon is busy (HTTP 503); try again"
        );
        assert!(failed[2].starts_with("gone: unreachable: "), "{failed:?}");
        assert_eq!(
            failure_message("Could not halt:", &failed[..1]),
            format!("Could not halt:\n{}", failed[0])
        );
        assert!(halt_all(&[]).is_empty());
    }

    /// #375: Stop cancels the issue's run on its daemon with the reason, and
    /// says why it could not.
    #[test]
    fn stop_cancels_the_issue_with_the_reason() {
        let ok = Recorder::start(|_| (200, r#"{"cancelled":true}"#));
        let j = job(
            "app",
            Some("Prod"),
            &format!("{}hub/p/app/", ok.url),
            Some("hub-t"),
        );
        assert_eq!(stop(Some(&j), "ENG-7"), Ok(()));
        let seen = ok.seen();
        assert_eq!(
            seen[0].request,
            "POST /hub/p/app/api/v1/issues/ENG-7/cancel"
        );
        assert_eq!(seen[0].auth, "Bearer hub-t");
        assert_eq!(seen[0].json(), serde_json::json!({ "reason": STOP_REASON }));

        let gone = Recorder::start(|_| (404, "{}"));
        let viewer = Recorder::start(|_| (403, "{}"));
        assert_eq!(
            stop(Some(&job("app", None, &gone.url, None)), "ENG-7"),
            Err("it is no longer running".into())
        );
        assert_eq!(
            stop(Some(&job("app", None, &viewer.url, None)), "ENG-7"),
            Err("refused (HTTP 403): the app's token for this daemon needs operator scope".into())
        );
        assert_eq!(
            stop(None, "ENG-7"),
            Err("its daemon can no longer be reached".into())
        );
    }

    /// The confirmations say how many daemons, that running agents stop
    /// now, that nothing starts until resumed, and that work is kept.
    #[test]
    fn confirmations_say_what_happens() {
        assert_eq!(
            halt_confirmation(1, &[]),
            "This halts 1 daemon. Every agent running on it stops now, and nothing new starts until you choose Resume all agents.\n\nWorkspaces and branches are kept; stopped issues stay paused until you resume them."
        );
        let three = halt_confirmation(3, &[]);
        assert!(
            three.starts_with("This halts 3 daemons. Every agent running on them stops now"),
            "{three}"
        );
        // A daemon the app cannot reach is named: the halt leaves it running.
        assert!(halt_confirmation(1, &["web".into()])
            .ends_with("\n\nNot halted, because the app cannot reach it: web."));
        assert!(halt_confirmation(2, &["web".into(), "api (Prod)".into()])
            .ends_with("\n\nNot halted, because the app cannot reach them: web, api (Prod)."));
        assert_eq!(
            stop_confirmation("ENG-1", "api (Prod)"),
            "The agent working on ENG-1 in api (Prod) stops now, and the issue stays paused until you resume it.\n\nIts workspace and branch are kept."
        );
        assert_eq!(
            (
                HALT_TITLE,
                HALT_BUTTON,
                STOP_TITLE,
                STOP_BUTTON,
                CANCEL_BUTTON
            ),
            (
                "Halt all agents?",
                "Halt all agents",
                "Stop this agent?",
                "Stop agent",
                "Cancel"
            )
        );
        assert_eq!(daemon_label(&job("app", None, "u", None)), "app");
        assert_eq!(daemon_label(&job("app", Some(""), "u", None)), "app");
        assert_eq!(
            daemon_label(&job("app", Some("Prod"), "u", None)),
            "app (Prod)"
        );
        assert!(HALT_REASON.len() <= 500 && STOP_REASON.len() <= 500);
    }

    /// The daemons known but not reachable are the ones with no job: no
    /// token the app can use, or a tunnel that is not up.
    #[test]
    fn unreached_daemons_are_the_known_ones_without_a_job() {
        let known = vec![
            ("/app/WORKFLOW.md".to_string(), "app".to_string()),
            ("/locked/WORKFLOW.md".to_string(), "locked".to_string()),
            (
                "remote/prod//srv/api/WORKFLOW.md".to_string(),
                "api (Prod)".to_string(),
            ),
        ];
        let jobs = [job("app", None, "http://127.0.0.1:8090/", Some("t"))];
        assert_eq!(unreached(&known, &jobs), ["locked", "api (Prod)"]);
        assert!(unreached(&known[..1], &jobs).is_empty());
        assert!(unreached(&[], &jobs).is_empty());
    }
}
