//! Tauri glue: the tray icon and menu, the refresh thread, start/stop
//! threads, notifications and dashboard windows. The decisions live in the
//! plain modules; this file only wires them to the window system. The
//! dashboard windows and their project tabs (#244) are in `app_dash.rs`.

#[path = "app_dash.rs"]
mod dash;
#[path = "app_welcome.rs"]
mod welcome_win;

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::{Duration, Instant};

use tauri::menu::{IsMenuItem, Menu, MenuItem, PredefinedMenuItem, Submenu};
use tauri::tray::{MouseButtonState, TrayIcon, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Manager, RunEvent, Runtime, WebviewUrl, WebviewWindowBuilder, Wry};
use tauri_plugin_dialog::{DialogExt, MessageDialogButtons, MessageDialogKind};
use tauri_plugin_notification::NotificationExt;

use crate::app_hub;
use crate::app_material;
use crate::app_remote::RemoteShared;
use crate::app_update;
use crate::client;
use crate::control;
use crate::dashboard::{token_init_script, window_label};
use crate::hub_source::{hub_page_url, read_local, HubPage, HubReader, HubStatus};
use crate::machine_health::HealthAlert;
use crate::machine_poll::MachinePoller;
use crate::material::{self, Surface};
use crate::menu::{
    append_app_section, append_hub_section, append_model_servers_section, append_needs_you_section,
    build_menu, MenuAction, MenuEntry, MenuSpec,
};
use crate::model::{refresh_interval, Core, NotificationTargets, PendingOp};
use crate::projects::{project_key, validate_workflow_file, SavedProjects, PROJECTS_FILE};
use crate::rail::DashTarget;
use crate::registry::{registry_dir, DaemonLister};
use crate::remote::is_remote_key;
use crate::sessions::{
    live_terminal_target, new_session_link, page_action, push_script, read_all, session_link,
    stop_target, terminal_target, LiveTerminalTarget, PageAction, SessionsJob, SessionsView,
    StopTarget, TerminalPref,
};
use crate::supervisor::{self, last_line, output_log_name, record_for};
use crate::token::{generate_token, platform_store, TokenStore};

const TRAY_ID: &str = "itervox-tray";
/// The Sessions window (#178).
const SESSIONS_LABEL: &str = "sessions";

/// State shared by the tray, the refresh thread and the action threads.
struct Shared {
    core: Mutex<Core>,
    tokens: Arc<dyn TokenStore>,
    sidecar: Result<PathBuf, String>,
    projects_file: PathBuf,
    output_dir: PathBuf,
    menu_actions: Mutex<HashMap<String, MenuAction>>,
    targets: Mutex<NotificationTargets>,
    /// The dashboard windows and their project tabs (#244).
    dash: dash::Dash,
    /// The hub window: its label and the token and origin it was created
    /// with.
    hub_window: Mutex<Option<WindowEntry>>,
    window_generation: std::sync::atomic::AtomicU32,
    status_error: Mutex<Option<String>>,
    wake: Mutex<Sender<()>>,
    /// Remote connections and their tunnels (#156).
    remote: Arc<RemoteShared>,
    /// Keep-alive connections to the local daemons (#212).
    clients: client::ClientPool,
    /// The in-process registry reader with its sidecar fallback (#212).
    lister: Mutex<DaemonLister>,
    /// The next refresh runs the sidecar's full listing (menu opened).
    sweep: std::sync::atomic::AtomicBool,
    /// The hub's events stream (#229, #232).
    hub: Arc<app_hub::HubNotify>,
    /// Reads the hub's members in one request (#232).
    hub_reader: HubReader,
    /// The hub as the tray shows it, from the last refresh (#232).
    hub_status: Mutex<HubStatus>,
    /// The local daemons the hub covered in the last refresh: not polled,
    /// and left out of the busy check (#232).
    hub_covered: Mutex<std::collections::HashSet<String>>,
    /// Model servers and the GPU, read on their own thread.
    machine: Arc<MachinePoller>,
    /// The project list last pushed to the welcome window: what its Start
    /// and Open buttons may act on.
    welcome_last: Mutex<Option<crate::welcome::WelcomeView>>,
    /// The view last pushed to the Sessions window: the only sessions its
    /// "Open in Terminal" may attach to (#278).
    sessions_last: Mutex<SessionsView>,
    /// The open "Live terminal" and companion windows, by window key
    /// ([`crate::terminal_window::window_label`],
    /// [`crate::companion_window::window_label`]; the prefixes keep them
    /// apart): the window's label and what it was built with (origin and a
    /// token fingerprint, never the token).
    page_windows: Mutex<HashMap<String, (String, crate::terminal_window::Built)>>,
}

/// A hub window: label, token, origin.
type WindowEntry = (String, Option<String>, Option<String>);

fn lock<T>(m: &Mutex<T>) -> MutexGuard<'_, T> {
    m.lock().unwrap_or_else(PoisonError::into_inner)
}

/// ITERVOX_DESKTOP_DEBUG=1 prints every refresh to stderr (run the app
/// binary from a terminal: Itervox.app/Contents/MacOS/itervox-desktop).
fn debug_enabled() -> bool {
    std::env::var_os("ITERVOX_DESKTOP_DEBUG").is_some_and(|v| v == "1")
}

fn read_token_file(path: &str) -> Option<String> {
    std::fs::read_to_string(path).ok()
}

/// Entry point used by main.rs.
pub fn run() {
    let builder = tauri::Builder::default()
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(app_update::plugin());
    let app = builder
        .setup(|app| {
            // A menu-bar app has no Dock icon until a window opens. Linux
            // and Windows have no such policy: windows show in the taskbar
            // while open, and the tray icon is always there.
            #[cfg(target_os = "macos")]
            app.set_activation_policy(tauri::ActivationPolicy::Accessory);
            setup(app.handle())?;
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("itervox desktop: could not build the app");
    app.run(|app, event| match event {
        // Closing the last dashboard window must not quit a menu-bar app;
        // only the Quit item (an explicit exit code) does.
        RunEvent::ExitRequested { api, code, .. } if code.is_none() => api.prevent_exit(),
        // A focused window shows fresh state at once, whatever the
        // (adaptive) refresh interval (#212).
        RunEvent::WindowEvent {
            label,
            event: tauri::WindowEvent::Focused(true),
            ..
        } => {
            if let Some(shared) = app.try_state::<Arc<Shared>>() {
                shared.dash.note_focus(&label);
                wake(&shared);
            }
        }
        RunEvent::WindowEvent {
            label,
            event: tauri::WindowEvent::Destroyed,
            ..
        } => {
            if let Some(shared) = app.try_state::<Arc<Shared>>() {
                shared.dash.forget(&label);
                lock(&shared.page_windows).retain(|_, (l, _)| *l != label);
                let mut hub = lock(&shared.hub_window);
                if hub.as_ref().is_some_and(|(l, _, _)| *l == label) {
                    *hub = None;
                }
            }
            #[cfg(target_os = "macos")]
            if app.windows().keys().all(|l| *l == label) {
                let _ = app.set_activation_policy(tauri::ActivationPolicy::Accessory);
            }
        }
        // Opened again while it runs (Finder, the Dock, Spotlight): show a
        // window rather than nothing — a menu bar icon the notch hides is
        // otherwise the app's only sign of life.
        #[cfg(target_os = "macos")]
        RunEvent::Reopen {
            has_visible_windows,
            ..
        } => {
            if let Some(shared) = app.try_state::<Arc<Shared>>() {
                welcome_win::reopen(app, &shared, has_visible_windows);
            }
        }
        _ => {}
    });
}

fn setup(app: &AppHandle) -> Result<(), Box<dyn std::error::Error>> {
    let config_dir = app.path().app_config_dir()?;
    let log_dir = app.path().app_log_dir()?;
    let projects_file = config_dir.join(PROJECTS_FILE);
    let saved = match SavedProjects::load(&projects_file) {
        Ok(s) => s,
        Err(e) => {
            // Keep the unreadable file for the user instead of overwriting
            // it with the next change to the list.
            let backup = projects_file.with_extension("json.unreadable");
            let _ = std::fs::rename(&projects_file, &backup);
            error_dialog(
                app,
                &format!(
                    "The saved project list could not be read ({e}). It was moved to {}.",
                    backup.display()
                ),
            );
            SavedProjects::default()
        }
    };
    // #278: an unusable terminal command is reported (and shown in the
    // Sessions window); Open in Terminal uses the default meanwhile.
    if let Err(e) = crate::terminal_command::from_saved(
        saved.terminal_command.as_ref(),
        crate::platform::Os::current(),
    ) {
        eprintln!("itervox desktop: {e} Open in Terminal uses the default terminal.");
    }
    let exe = std::env::current_exe().ok();
    let sidecar = supervisor::resolve_sidecar(&supervisor::sidecar_candidates(
        exe.as_deref(),
        std::env::var_os(supervisor::DAEMON_OVERRIDE_ENV),
    ));
    let (wake_tx, wake_rx) = mpsc::channel();
    let since = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0);
    let (remote, tunnel_rx, remote_err) = RemoteShared::load(&config_dir, since);
    if let Some(e) = remote_err {
        error_dialog(app, &e);
    }
    let shared = Arc::new(Shared {
        core: Mutex::new(Core::with_since(saved, since)),
        tokens: platform_store().into(),
        sidecar,
        projects_file,
        output_dir: log_dir.join("daemons"),
        menu_actions: Mutex::default(),
        targets: Mutex::default(),
        dash: dash::Dash::default(),
        hub_window: Mutex::default(),
        window_generation: std::sync::atomic::AtomicU32::new(0),
        status_error: Mutex::new(None),
        wake: Mutex::new(wake_tx),
        remote,
        clients: client::ClientPool::default(),
        lister: Mutex::default(),
        sweep: std::sync::atomic::AtomicBool::new(false),
        hub: Arc::default(),
        hub_reader: HubReader::default(),
        hub_status: Mutex::default(),
        hub_covered: Mutex::default(),
        machine: Arc::default(),
        welcome_last: Mutex::default(),
        sessions_last: Mutex::default(),
        page_windows: Mutex::default(),
    });
    app.manage(Arc::clone(&shared));
    // A tunnel that comes up or goes down is shown, and read, at once.
    let tunnel_shared = Arc::clone(&shared);
    shared
        .remote
        .spawn_tunnel_thread(log_dir.join("tunnels"), tunnel_rx, move || {
            wake(&tunnel_shared)
        })?;
    let (change_app, change_shared) = (app.clone(), Arc::clone(&shared));
    app_update::setup(
        app,
        Arc::new(move || update_menu(&change_app, &change_shared)),
    )?;

    // The Mac tints a black template image for its menu bar; Linux and
    // Windows panels do not, so they get the full-colour icon (#260).
    #[cfg(target_os = "macos")]
    let icon = tauri::image::Image::from_bytes(include_bytes!("../icons/tray.png"))?;
    #[cfg(not(target_os = "macos"))]
    let icon = tauri::image::Image::from_bytes(include_bytes!("../icons/128x128.png"))?;
    let tray_shared = Arc::clone(&shared);
    let hover_shared = Arc::clone(&shared);
    TrayIconBuilder::with_id(TRAY_ID)
        .icon(icon)
        .icon_as_template(cfg!(target_os = "macos"))
        .tooltip("Itervox")
        .show_menu_on_left_click(true)
        .menu(&Menu::new(app)?)
        // The pointer reaching the icon, or a press on it, is the menu
        // about to open: refresh at once (#212), with the sidecar's full
        // listing so daemons of older binaries show too.
        .on_tray_icon_event(move |_tray, event| {
            if matches!(
                event,
                TrayIconEvent::Enter { .. }
                    | TrayIconEvent::Click {
                        button_state: MouseButtonState::Down,
                        ..
                    }
            ) {
                hover_shared
                    .sweep
                    .store(true, std::sync::atomic::Ordering::Relaxed);
                wake(&hover_shared);
            }
        })
        .on_menu_event(move |app, event| {
            let action = lock(&tray_shared.menu_actions)
                .get(event.id().as_ref())
                .cloned();
            if let Some(action) = action {
                handle_action(app, &tray_shared, action);
            }
        })
        .build(app)?;
    update_menu(app, &shared);
    app_update::refresh_cli_copy(app, shared.sidecar.as_deref().ok());
    // A first launch (nothing added yet) opens the welcome window: on a Mac
    // whose full menu bar hides the icon behind the notch, the app would
    // otherwise look as if it never started.
    let saved_count = lock(&shared.core).saved.projects.len();
    if crate::welcome::startup_window(saved_count, shared.remote.views().len()).is_some() {
        welcome_win::open(app, &shared);
    }

    // #244: the Projects menu's shortcuts act on the focused dashboard
    // window (its tab strip). The Mac has one app menu bar; Linux and Windows give
    // each dashboard window its own menu bar (app_dash.rs `create`), with
    // Ctrl accelerators (#260).
    #[cfg(target_os = "macos")]
    dash::install_app_menu(app, &shared)?;
    let rail_shared = Arc::clone(&shared);
    app.on_menu_event(move |app, event| {
        if event.id().as_ref() == crate::go_menu::GO_RELOAD_ID {
            let (app, shared) = (app.clone(), Arc::clone(&rail_shared));
            let _ = std::thread::Builder::new()
                .name("itervox-go".into())
                .spawn(move || dash::reload(&app, &shared));
            return;
        }
        // The Go menu: a page of the focused dashboard, in place.
        if let Some(path) = crate::go_menu::go_menu_path(event.id().as_ref()) {
            let (app, shared) = (app.clone(), Arc::clone(&rail_shared));
            let _ = std::thread::Builder::new()
                .name("itervox-go".into())
                .spawn(move || dash::go(&app, &shared, path));
            return;
        }
        // A tab's menu or the overflow list (native popups of a window's
        // tab strip): the item id names its window.
        if let Some((label, action)) = crate::rail::tab_menu_command(event.id().as_ref()) {
            let (app, shared) = (app.clone(), Arc::clone(&rail_shared));
            let _ = std::thread::Builder::new()
                .name("itervox-tabs".into())
                .spawn(move || dash::handle_action(&app, &shared, &label, action));
            return;
        }
        if let Some(cmd) = crate::rail::menu_command(event.id().as_ref()) {
            let (app, shared) = (app.clone(), Arc::clone(&rail_shared));
            let _ = std::thread::Builder::new()
                .name("itervox-rail".into())
                .spawn(move || dash::command(&app, &shared, cmd));
        }
    });

    let notify_shared = Arc::clone(&shared);
    let notify_app = app.clone();
    app.notification().on_action(move |performed| {
        let Some(n) = performed.notification() else {
            return;
        };
        let target = lock(&notify_shared.targets).get(n.id()).cloned();
        match target {
            Some((project, url)) if project == app_hub::HUB_TARGET => {
                open_hub(&notify_app, &notify_shared, &url)
            }
            Some((project, url)) => {
                open_dashboard(&notify_app, &notify_shared, &project, Some(url))
            }
            None => {}
        }
    })?;

    // #229/#232: one events stream to the local hub, when one serves.
    let register_shared = Arc::clone(&shared);
    let wake_shared = Arc::clone(&shared);
    app_hub::spawn(
        app,
        Arc::clone(&shared.hub),
        Arc::clone(&shared.tokens),
        shared.sidecar.clone(),
        Arc::new(move |project: &str, url: &str| {
            lock(&register_shared.targets).register(project, url)
        }),
        Arc::new(move || wake(&wake_shared)),
    )?;

    // Model servers and the GPU: probes and nvidia-smi run on their own
    // thread, never on the refresh thread or the main thread.
    let (machine_app, machine_shared) = (app.clone(), Arc::clone(&shared));
    let tools_remote = Arc::clone(&shared.remote);
    shared.machine.start(
        move || tools_remote.tools().clone(),
        move |alerts| machine_changed(&machine_app, &machine_shared, alerts),
    )?;

    let poll_app = app.clone();
    std::thread::Builder::new()
        .name("itervox-refresh".into())
        .spawn(move || refresh_loop(&poll_app, &shared, &wake_rx))?;
    Ok(())
}

fn refresh_loop(app: &AppHandle, shared: &Arc<Shared>, wake: &Receiver<()>) {
    loop {
        refresh(app, shared);
        // 3 s while agents run or wait for input, 15 s when all is idle.
        // Daemons the hub covers do not count: the hub stream wakes the
        // loop when their state changes (#232).
        let busy = {
            let covered = lock(&shared.hub_covered).clone();
            lock(&shared.core).busy_outside(&covered)
        } || shared.remote.busy();
        match wake.recv_timeout(refresh_interval(busy)) {
            Ok(()) | Err(RecvTimeoutError::Timeout) => {
                // Coalesce a burst of wake-ups into one refresh.
                while wake.try_recv().is_ok() {}
            }
            Err(RecvTimeoutError::Disconnected) => return,
        }
    }
}

fn wake(shared: &Shared) {
    let _ = lock(&shared.wake).send(());
}

/// Lists the daemons: the registry read in-process, the bundled daemon's
/// `status --all --json` at start, when `sweep` asks (at most every 30 s)
/// and when the registry holds a format this app does not know (#212).
fn list_daemons(shared: &Shared, sweep: bool) -> Result<Vec<crate::status::DaemonRecord>, String> {
    let dir = registry_dir();
    lock(&shared.lister).list(dir.as_deref(), sweep, Instant::now(), || {
        match &shared.sidecar {
            Ok(p) => supervisor::list_daemons(p),
            Err(e) => supervisor::list_without_sidecar(crate::platform::Os::current(), e),
        }
    })
}

fn refresh(app: &AppHandle, shared: &Arc<Shared>) {
    let sweep = shared
        .sweep
        .swap(false, std::sync::atomic::Ordering::Relaxed);
    let records = list_daemons(shared, sweep);
    let jobs = {
        let core = lock(&shared.core);
        core.fetch_jobs(
            records.as_deref().unwrap_or(&[]),
            shared.tokens.as_ref(),
            &read_token_file,
        )
    };
    // The machine-health thread reads every local daemon's model servers.
    shared
        .machine
        .submit(lock(&shared.core).named_jobs(jobs.clone()));
    // #232: with the hub's stream up, its members come from one projects
    // read; every other daemon is read in parallel over its kept-alive
    // connection (#212: a summary first, the full state only when it
    // changed). Without the hub, every daemon is.
    let session = shared.hub.live_session();
    let lock_present = session.is_some()
        || registry_dir()
            .and_then(|d| crate::hub_notify::read_hub_lock(&d))
            .is_some();
    let read = read_local(
        &shared.clients,
        &shared.hub_reader,
        session.as_ref().map(|(o, t)| (o.as_str(), t.as_str())),
        lock_present,
        records.as_deref().unwrap_or(&[]),
        &jobs,
    );
    let hub_changed = {
        let mut cur = lock(&shared.hub_status);
        let changed = *cur != read.hub;
        *cur = read.hub;
        changed
    };
    *lock(&shared.hub_covered) = read.via_hub;
    let mut outcome = lock(&shared.core).apply(records, read.states, Instant::now());
    if shared.hub.active.load(std::sync::atomic::Ordering::Relaxed) {
        // #229: the hub notifies for its members, per its settings.
        let core = lock(&shared.core);
        crate::hub_notify::leave_to_hub(&mut outcome.alerts, core.last_records());
    }
    let (remote_alerts, remote_changed) = shared.remote.refresh();
    outcome.alerts.extend(remote_alerts);
    let status_changed = {
        let mut cur = lock(&shared.status_error);
        let changed = *cur != outcome.status_error;
        cur.clone_from(&outcome.status_error);
        changed
    };
    if debug_enabled() {
        let core = lock(&shared.core);
        for v in core.views() {
            eprintln!(
                "itervox desktop: {} [{}] {}",
                v.name,
                v.key,
                v.status_line()
            );
        }
        if let Some(e) = &outcome.status_error {
            eprintln!("itervox desktop: status error: {e}");
        }
        for a in &outcome.alerts {
            eprintln!("itervox desktop: alert {} -> {}", a.title(), a.url);
        }
    }
    if !outcome.diff.is_empty()
        || !outcome.alerts.is_empty()
        || status_changed
        || remote_changed
        || hub_changed
    {
        update_menu(app, shared);
    }
    push_sessions(app, shared);
    // #244: the project tabs show this refresh; they read nothing themselves.
    dash::push_all(app, shared, false);
    welcome_win::push(app, shared, false);
    for alert in &outcome.alerts {
        let id = lock(&shared.targets).register(&alert.project, &alert.url);
        let _ = app
            .notification()
            .builder()
            .id(id)
            .title(alert.title())
            .body(alert.body())
            .show();
    }
}

/// A machine-health round changed what the tray shows: rebuild the menu,
/// push the project tabs and show the model-server notifications (a server that
/// was answering went down, or came back).
fn machine_changed(app: &AppHandle, shared: &Arc<Shared>, alerts: Vec<HealthAlert>) {
    if debug_enabled() {
        for line in shared.machine.menu_lines() {
            eprintln!("itervox desktop: machine {line}");
        }
    }
    update_menu(app, shared);
    dash::push_all(app, shared, false);
    for a in alerts {
        let _ = app
            .notification()
            .builder()
            .title(&a.title)
            .body(&a.body)
            .show();
    }
}

/// Rebuilds the tray menu from the model, on the main thread.
fn update_menu(app: &AppHandle, shared: &Arc<Shared>) {
    let (mut spec, needs_you, waiting) = {
        let core = lock(&shared.core);
        let status_error = lock(&shared.status_error).clone();
        let remotes = shared.remote.views();
        let waiting = core.views().iter().map(|v| v.needs_input()).sum::<usize>()
            + remotes
                .iter()
                .flat_map(|c| c.daemons.iter())
                .map(|d| d.needs_input())
                .sum::<usize>();
        (
            build_menu(
                core.views(),
                &remotes,
                core.recent_alerts(),
                status_error.as_deref(),
            ),
            crate::needs_you::collect(core.views(), &remotes),
            waiting,
        )
    };
    append_hub_section(&mut spec, &lock(&shared.hub_status));
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0);
    append_needs_you_section(&mut spec, &needs_you, waiting, now);
    append_model_servers_section(&mut spec, &shared.machine.menu_lines());
    let mut app_items = Vec::new();
    // #260: Windows without a bundled itervox.exe (#259) runs no local
    // daemon; the tray says what works instead.
    if let Some((label, url)) = crate::platform::no_local_daemon_notice(
        crate::platform::Os::current(),
        shared.sidecar.is_ok(),
    ) {
        app_items.push((
            label.to_string(),
            true,
            Some(MenuAction::OpenExternal(url.to_string())),
        ));
    }
    app_items.extend(app_update::menu_items(app, shared.sidecar.as_deref().ok()));
    append_app_section(&mut spec, app_items);
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = app.run_on_main_thread(move || {
        if let Err(e) = install_menu(&app2, &shared2, spec) {
            eprintln!("itervox desktop: could not update the menu: {e}");
        }
    });
}

fn install_menu(app: &AppHandle, shared: &Shared, spec: MenuSpec) -> tauri::Result<()> {
    let menu = Menu::new(app)?;
    for e in &spec.entries {
        append_entry(app, &menu, e)?;
    }
    if let Some(tray) = app.tray_by_id(TRAY_ID) {
        set_tray(&tray, menu, &spec)?;
    }
    *lock(&shared.menu_actions) = spec.actions;
    Ok(())
}

fn set_tray(tray: &TrayIcon<Wry>, menu: Menu<Wry>, spec: &MenuSpec) -> tauri::Result<()> {
    tray.set_menu(Some(menu))?;
    tray.set_tooltip(Some(&spec.tooltip))?;
    // The waiting count next to the icon: the Mac menu bar title, the
    // AppIndicator label on Linux. Windows' notification area has no text;
    // the tooltip carries the count there.
    #[cfg(any(target_os = "macos", target_os = "linux"))]
    tray.set_title(if spec.title.is_empty() {
        None
    } else {
        Some(spec.title.as_str())
    })?;
    Ok(())
}

trait Appendable<R: Runtime> {
    fn add(&self, item: &dyn IsMenuItem<R>) -> tauri::Result<()>;
}
impl<R: Runtime> Appendable<R> for Menu<R> {
    fn add(&self, item: &dyn IsMenuItem<R>) -> tauri::Result<()> {
        self.append(item)
    }
}
impl<R: Runtime> Appendable<R> for Submenu<R> {
    fn add(&self, item: &dyn IsMenuItem<R>) -> tauri::Result<()> {
        self.append(item)
    }
}

fn append_entry<R: Runtime>(
    app: &AppHandle<R>,
    parent: &dyn Appendable<R>,
    entry: &MenuEntry,
) -> tauri::Result<()> {
    match entry {
        MenuEntry::Separator => parent.add(&PredefinedMenuItem::separator(app)?),
        MenuEntry::Item {
            id,
            label,
            enabled,
            accelerator,
        } => {
            // ⌘Q on macOS, Ctrl+Q on Linux and Windows (platform::accelerator).
            let accel = accelerator
                .as_deref()
                .map(|a| crate::platform::accelerator(crate::platform::Os::current(), a));
            parent.add(&MenuItem::with_id(
                app,
                id.as_str(),
                label,
                *enabled,
                accel.as_deref(),
            )?)
        }
        MenuEntry::Submenu { label, items } => {
            let sub = Submenu::new(app, label, true)?;
            for i in items {
                append_entry(app, &sub, i)?;
            }
            parent.add(&sub)
        }
    }
}

fn handle_action(app: &AppHandle, shared: &Arc<Shared>, action: MenuAction) {
    match action {
        MenuAction::OpenDashboard(key) => open_dashboard(app, shared, &key, None),
        MenuAction::OpenInBrowser(key) => dash::open_in_browser(app, shared, &key),
        MenuAction::OpenUrl { project, url } => open_dashboard(app, shared, &project, Some(url)),
        MenuAction::NewTask(key) => dash::open_page(app, shared, &key, crate::menu::NEW_TASK_PATH),
        MenuAction::Start(key) => spawn_op(app, shared, key, PendingOp::Starting),
        MenuAction::Stop(key) => spawn_op(app, shared, key, PendingOp::Stopping),
        MenuAction::Restart(key) => spawn_op(app, shared, key, PendingOp::Restarting),
        MenuAction::Remove(key) => {
            let res = {
                let mut core = lock(&shared.core);
                core.saved.remove(&key);
                let r = core.saved.save(&shared.projects_file);
                // A stopped project's token is of no further use.
                if !core.view(&key).is_some_and(|v| v.running()) {
                    let _ = shared.tokens.delete(&key);
                }
                core.rebuild();
                r
            };
            if let Err(e) = res {
                error_dialog(app, &format!("Could not save the project list: {e}"));
            }
            update_menu(app, shared);
            dash::push_all(app, shared, false);
            welcome_win::push(app, shared, false);
        }
        MenuAction::RevealLog(key) => {
            let log = shared.output_dir.join(output_log_name(&key));
            if !log.exists() {
                error_dialog(
                    app,
                    "This app has not started that daemon yet, so there is no output log. The daemon's own logs are under ~/.itervox/logs.",
                );
                return;
            }
            open_path(&log);
        }
        MenuAction::AddProject => add_project(app, shared),
        MenuAction::AddRemote => remote_op(app, shared, |r| r.add_flow()),
        MenuAction::RemoteToken(key) => {
            remote_op(app, shared, move |r| r.token_flow(&key).map(|()| None))
        }
        MenuAction::Rediscover(id) => {
            remote_op(app, shared, move |r| r.rediscover_flow(&id).map(|()| None))
        }
        MenuAction::Reconnect(id) => shared.remote.reconnect(&id),
        MenuAction::RemoveRemote(id) => {
            if let Err(e) = shared.remote.remove(&id) {
                error_dialog(app, &format!("Could not save the remote list: {e}"));
            }
            wake(shared);
        }
        MenuAction::OpenSessions => open_sessions(app, shared),
        MenuAction::PauseAll => set_dispatch_all(app, shared, true),
        MenuAction::ResumeAll => set_dispatch_all(app, shared, false),
        MenuAction::HaltAll => halt_all(app, shared),
        MenuAction::RefreshNow => {
            shared
                .sweep
                .store(true, std::sync::atomic::Ordering::Relaxed);
            wake(shared)
        }
        MenuAction::OpenHub(page) => open_hub_page(app, shared, page),
        MenuAction::CheckForUpdates => app_update::check_now(app),
        MenuAction::InstallUpdate => {
            let (app2, shared2) = (app.clone(), Arc::clone(shared));
            app_update::install(app, Arc::new(move || update_menu(&app2, &shared2)));
        }
        MenuAction::InstallCli => {
            let (app2, shared2) = (app.clone(), Arc::clone(shared));
            app_update::install_cli(
                app,
                shared.sidecar.as_deref().ok(),
                Arc::new(move || update_menu(&app2, &shared2)),
            );
        }
        MenuAction::OpenExternal(url) => crate::platform::open(&url),
        MenuAction::ToggleAutostart => {
            app_update::toggle_autostart(app);
            update_menu(app, shared);
        }
        MenuAction::Quit => {
            // Tunnels belong to the app (unlike the daemons): stop them.
            shared.remote.shutdown();
            app.exit(0)
        }
    }
}

/// Runs a remote flow (prompts, ssh/gcloud) off the main thread; an error
/// shows in a dialog, a message in a notification.
fn remote_op(
    app: &AppHandle,
    shared: &Arc<Shared>,
    op: impl FnOnce(&RemoteShared) -> Result<Option<String>, String> + Send + 'static,
) {
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = std::thread::Builder::new()
        .name("itervox-remote".into())
        .spawn(move || {
            match op(&shared2.remote) {
                Ok(Some(msg)) => {
                    let _ = app2
                        .notification()
                        .builder()
                        .title("Itervox")
                        .body(msg)
                        .show();
                }
                Ok(None) => {}
                Err(e) => error_dialog(&app2, &e),
            }
            update_menu(&app2, &shared2);
            wake(&shared2);
        });
}

fn open_path(path: &Path) {
    crate::platform::open(&path.to_string_lossy());
}

fn error_dialog(app: &AppHandle, msg: &str) {
    app.dialog()
        .message(msg)
        .title("Itervox")
        .kind(MessageDialogKind::Error)
        .show(|_| {});
}

fn add_project(app: &AppHandle, shared: &Arc<Shared>) {
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    app.dialog()
        .file()
        .set_title("Choose a project's WORKFLOW.md")
        .add_filter("WORKFLOW.md", &["md"])
        .pick_file(move |picked| {
            let Some(path) = picked.and_then(|p| p.into_path().ok()) else {
                return;
            };
            if let Err(e) = validate_workflow_file(&path) {
                error_dialog(&app2, &e);
                return;
            }
            let key = project_key(&path, Path::new("/"));
            let res = {
                let mut core = lock(&shared2.core);
                core.saved.add(&key);
                let r = core.saved.save(&shared2.projects_file);
                core.rebuild();
                r
            };
            if let Err(e) = res {
                error_dialog(&app2, &format!("Could not save the project list: {e}"));
            }
            update_menu(&app2, &shared2);
            dash::push_all(&app2, &shared2, false);
            welcome_win::push(&app2, &shared2, false);
            wake(&shared2);
        });
}

/// Every daemon the app reads, as the Sessions window reads them: the local
/// daemons at their own address, the remote ones through their tunnel or
/// their host's hub, each with the token the app reads it with. The tray's
/// Pause all, Resume all and Halt all act on these (#213, #375), and the
/// Sessions window's Stop on one of them. Reads the token stores, so never
/// on the main thread.
fn daemon_jobs(shared: &Shared) -> Vec<SessionsJob> {
    let mut jobs = {
        let core = lock(&shared.core);
        core.session_jobs(
            core.last_records(),
            shared.tokens.as_ref(),
            &read_token_file,
        )
    };
    jobs.extend(shared.remote.session_jobs());
    jobs
}

/// Every daemon the app knows of that may run agents, by key and the name
/// its dialogs use: the local daemons in the registry and every remote
/// daemon of every connection. Halt all names the ones it cannot reach
/// ([`control::unreached`]).
fn known_daemons(shared: &Shared) -> Vec<(String, String)> {
    let mut known: Vec<(String, String)> = lock(&shared.core)
        .views()
        .iter()
        .filter(|v| v.running())
        .map(|v| (v.key.clone(), v.name.clone()))
        .collect();
    for c in shared.remote.views() {
        known.extend(
            c.daemons
                .iter()
                .map(|d| (d.key.clone(), format!("{} ({})", d.name, c.name))),
        );
    }
    known
}

/// Pauses (or resumes) all dispatch on every daemon the app reaches, local
/// and remote (#213; a resume also ends a halt, #375), off the main thread;
/// failures show in a dialog, and the next refresh shows the new state in
/// the menu.
fn set_dispatch_all(app: &AppHandle, shared: &Arc<Shared>, paused: bool) {
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = std::thread::Builder::new()
        .name("itervox-dispatch".into())
        .spawn(move || {
            let failed = control::set_dispatch_all(&daemon_jobs(&shared2), paused);
            if !failed.is_empty() {
                let verb = if paused { "pause" } else { "resume" };
                error_dialog(
                    &app2,
                    &control::failure_message(&format!("Could not {verb} dispatch on:"), &failed),
                );
            }
            wake(&shared2);
        });
}

/// Halt all agents now… (#375): after a confirmation that says how many
/// daemons it reaches (and names the ones it cannot), halts every one of
/// them, local and remote: all dispatch pauses and every running agent
/// stops now. Off the main thread; failures show in a dialog, and the next
/// refresh shows the halt.
fn halt_all(app: &AppHandle, shared: &Arc<Shared>) {
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = std::thread::Builder::new()
        .name("itervox-halt".into())
        .spawn(move || {
            let jobs = daemon_jobs(&shared2);
            if jobs.is_empty() {
                error_dialog(
                    &app2,
                    "No daemon can be reached, so there is nothing to halt.",
                );
                return;
            }
            let missed = control::unreached(&known_daemons(&shared2), &jobs);
            let (app3, shared3) = (app2.clone(), Arc::clone(&shared2));
            confirm(
                &app2,
                control::HALT_TITLE,
                control::halt_confirmation(jobs.len(), &missed),
                control::HALT_BUTTON,
                move || {
                    // Listed again: a tunnel may have moved while the
                    // dialog was open.
                    let jobs = daemon_jobs(&shared3);
                    let failed = if jobs.is_empty() {
                        vec!["no daemon can be reached any more".to_string()]
                    } else {
                        control::halt_all(&jobs)
                    };
                    if !failed.is_empty() {
                        error_dialog(&app3, &control::failure_message("Could not halt:", &failed));
                    }
                    wake(&shared3);
                },
            );
        });
}

/// Asks `message` in a native warning dialog whose buttons are `button`
/// and Cancel; `then` runs off the main thread once the person confirms.
fn confirm(
    app: &AppHandle,
    title: &str,
    message: String,
    button: &str,
    then: impl FnOnce() + Send + 'static,
) {
    app.dialog()
        .message(message)
        .title(title)
        .kind(MessageDialogKind::Warning)
        .buttons(MessageDialogButtons::OkCancelCustom(
            button.to_string(),
            control::CANCEL_BUTTON.to_string(),
        ))
        .show(move |confirmed| {
            if confirmed {
                then();
            }
        });
}

/// The Sessions window's Stop (#375): after a confirmation, asks the
/// daemon of `daemon` — reached as the window reads it, now — to stop the
/// agent of `target.identifier` and pause the issue. Through the daemon's
/// API only; a failure shows in a dialog, and the window shows the stop on
/// the next refresh.
fn stop_session(app: &AppHandle, shared: &Arc<Shared>, daemon: String, target: StopTarget) {
    let (app2, shared2) = (app.clone(), Arc::clone(shared));
    confirm(
        app,
        control::STOP_TITLE,
        control::stop_confirmation(&target.identifier, &target.project),
        control::STOP_BUTTON,
        move || {
            let jobs = daemon_jobs(&shared2);
            let job = jobs.iter().find(|j| j.key == daemon);
            if let Err(e) = control::stop(job, &target.identifier) {
                error_dialog(
                    &app2,
                    &format!("Could not stop the agent on {}: {e}", target.identifier),
                );
            }
            wake(&shared2);
        },
    );
}

/// Runs a start/stop/restart on its own thread; the menu shows it as
/// pending at once and the refresh loop settles it.
fn spawn_op(app: &AppHandle, shared: &Arc<Shared>, key: String, op: PendingOp) {
    let saved = {
        let mut core = lock(&shared.core);
        // A project the user starts or stops from the app stays listed
        // while stopped, so it can be started again.
        let added = core.saved.add(&key);
        core.begin(&key, op, Instant::now());
        if added {
            core.saved.save(&shared.projects_file)
        } else {
            Ok(())
        }
    };
    if let Err(e) = saved {
        error_dialog(app, &format!("Could not save the project list: {e}"));
    }
    update_menu(app, shared);
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = std::thread::Builder::new()
        .name("itervox-op".into())
        .spawn(move || {
            let res = match op {
                PendingOp::Starting => start_daemon(&app2, &shared2, &key, op),
                PendingOp::Stopping => stop_daemon(&shared2, &key),
                PendingOp::Restarting => stop_daemon(&shared2, &key)
                    .and_then(|()| start_daemon(&app2, &shared2, &key, op)),
            };
            if let Err(e) = res {
                lock(&shared2.core).fail(&key, e);
                update_menu(&app2, &shared2);
            }
            wake(&shared2);
        });
}

fn start_daemon(
    app: &AppHandle,
    shared: &Arc<Shared>,
    key: &str,
    op: PendingOp,
) -> Result<(), String> {
    let sidecar = shared.sidecar.clone()?;
    let workflow = Path::new(key);
    validate_workflow_file(workflow)?;
    if record_for(&list_daemons(shared, false)?, key).is_some() {
        return Err("already running".into());
    }
    let token = generate_token()?;
    shared.tokens.set(key, &token)?;
    let log = shared.output_dir.join(output_log_name(key));
    let spec = supervisor::start_spec(&sidecar, workflow, &token, &log)?;
    let mut child = spec
        .command()
        .and_then(|mut c| c.spawn())
        .map_err(|e| format!("could not start {}: {e}", sidecar.display()))?;
    // Reap the daemon if it exits while the app runs. An exit before the
    // registry listed it is a failed start: show the last output line.
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let key2 = key.to_string();
    let _ = std::thread::Builder::new()
        .name("itervox-reap".into())
        .spawn(move || {
            let Ok(status) = child.wait() else { return };
            let still_pending = lock(&shared2.core)
                .view(&key2)
                .is_some_and(|v| v.pending == Some(op) && !v.running());
            if still_pending {
                let out = std::fs::read_to_string(&log).unwrap_or_default();
                let line = last_line(&out);
                let msg = if line.is_empty() {
                    format!("exited ({status})")
                } else {
                    format!("exited: {line}")
                };
                lock(&shared2.core).fail(&key2, msg);
                update_menu(&app2, &shared2);
            }
            wake(&shared2);
        });
    Ok(())
}

fn stop_daemon(shared: &Shared, key: &str) -> Result<(), String> {
    let records = list_daemons(shared, false)?;
    let rec = record_for(&records, key).ok_or("not running")?;
    let pid = rec.pid;
    supervisor::request_stop(shared.sidecar.as_deref().ok(), pid, key)?;
    if !supervisor::wait_for_exit(
        || supervisor::process_alive(pid),
        supervisor::STOP_TIMEOUT,
        Duration::from_millis(200),
    ) {
        return Err("still draining agent turns — choose Stop again to stop at once".into());
    }
    Ok(())
}

/// Opens (or focuses and navigates) the dashboard window of a project:
/// the window already showing it, else a new window with the project tabs
/// (#244).
fn open_dashboard(app: &AppHandle, shared: &Arc<Shared>, key: &str, url: Option<String>) {
    dash::open(app, shared, key, url, dash::Mode::Reuse);
}

/// Opens a hub link (#229 notifications, #232 tray items) in the hub
/// window, with the app's admin hub token (the hub's Phones and
/// Notifications views are admin routes), created on first use off the
/// main thread; the stream's viewer token when that fails.
fn open_hub(app: &AppHandle, shared: &Arc<Shared>, url: &str) {
    let session = lock(&shared.hub.session).clone();
    let Some((origin, viewer)) = session else {
        error_dialog(app, "The hub is not running.");
        return;
    };
    if !url.starts_with(&format!("{origin}/hub/")) {
        return;
    }
    let Ok(parsed) = tauri::Url::parse(url) else {
        return;
    };
    let (app2, shared2) = (app.clone(), Arc::clone(shared));
    let _ = std::thread::Builder::new()
        .name("itervox-hub-window".into())
        .spawn(move || {
            let token = app_hub::admin_token(shared2.tokens.as_ref(), &shared2.sidecar, &origin)
                .unwrap_or(viewer);
            open_hub_window(&app2, &shared2, parsed, Some(origin), Some(token));
        });
}

/// Tray (#232): Open Hub Dashboard, Phone… (the Phones view's pairing QR
/// code, #231) and Notification Settings… (#229).
fn open_hub_page(app: &AppHandle, shared: &Arc<Shared>, page: HubPage) {
    let origin = lock(&shared.hub.session).as_ref().map(|(o, _)| o.clone());
    match origin {
        Some(o) => open_hub(app, shared, &hub_page_url(&o, page)),
        None => error_dialog(app, "The hub is not running."),
    }
}

/// Shows the hub window at `parsed`, handing it `token` on `origin`
/// through the initialization script. The hub is its own project switcher,
/// so its window has no project tabs.
fn open_hub_window(
    app: &AppHandle,
    shared: &Arc<Shared>,
    parsed: tauri::Url,
    origin: Option<String>,
    token: Option<String>,
) {
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = app.run_on_main_thread(move || {
        let mut hub = lock(&shared2.hub_window);
        if let Some((label, held, held_origin)) = hub.as_ref() {
            if let Some(w) = app2.get_webview_window(label) {
                if *held == token && *held_origin == origin {
                    let _ = w.navigate(parsed);
                    let _ = w.show();
                    let _ = w.set_focus();
                    return;
                }
                // The hub restarted with a new token or port: the window's
                // initialization script is stale, so replace the window.
                let _ = w.destroy();
            }
        }
        let generation = shared2
            .window_generation
            .fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let label = format!("{}-{generation}", window_label("hub"));
        #[cfg(target_os = "macos")]
        let _ = app2.set_activation_policy(tauri::ActivationPolicy::Regular);
        let (nav_origin, win_origin) = (origin.clone(), origin.clone());
        let (win_app, win_label) = (app2.clone(), label.clone());
        let mut b = WebviewWindowBuilder::new(&app2, &label, WebviewUrl::External(parsed))
            .title("Itervox hub")
            .inner_size(1280.0, 860.0)
            .min_inner_size(720.0, 480.0)
            // Links to another site open in the browser; the hub's own
            // pages (a project's dashboard) load in this window.
            .on_navigation(move |u| !send_out(nav_origin.as_deref(), u.as_str()))
            .on_new_window(move |u, _features| {
                if !send_out(win_origin.as_deref(), u.as_str())
                    && win_origin.is_some()
                    && crate::dashboard::origin_of(u.as_str()).is_some()
                {
                    if let Some(w) = win_app.get_webview_window(&win_label) {
                        let _ = w.navigate(u);
                    }
                }
                tauri::webview::NewWindowResponse::Deny
            })
            .on_download(dash::download_handler({
                let origin = origin.clone();
                move || origin.clone()
            }));
        if let (Some(t), Some(origin)) = (&token, origin.as_deref()) {
            b = b.initialization_script(token_init_script(origin, t));
        }
        match b.build() {
            Ok(w) => {
                *hub = Some((label, token, origin));
                let _ = w.set_focus();
            }
            Err(e) => eprintln!("itervox desktop: could not open the hub: {e}"),
        }
    });
}

/// Reads every daemon's sessions and hands them to the Sessions window,
/// while it is open (#178). Runs on the refresh thread.
fn push_sessions(app: &AppHandle, shared: &Arc<Shared>) {
    let Some(window) = app.get_webview_window(SESSIONS_LABEL) else {
        return;
    };
    let terminal = TerminalPref::of(
        lock(&shared.core).saved.terminal_command.as_ref(),
        crate::platform::Os::current(),
    );
    let jobs = daemon_jobs(shared);
    let mut view = read_all(&jobs, client::fetch_sessions);
    view.terminal = terminal;
    let _ = window.eval(push_script(&view));
    *lock(&shared.sessions_last) = view;
}

/// Shows the Sessions window, creating it on first use. Its page asks for
/// data and opens sessions by navigating to app-internal paths, which the
/// navigation handler intercepts (sessions.rs `page_action`).
fn open_sessions(app: &AppHandle, shared: &Arc<Shared>) {
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = app.run_on_main_thread(move || {
        if let Some(w) = app2.get_webview_window(SESSIONS_LABEL) {
            let _ = w.show();
            let _ = w.set_focus();
            wake(&shared2);
            return;
        }
        #[cfg(target_os = "macos")]
        let _ = app2.set_activation_policy(tauri::ActivationPolicy::Regular);
        let nav_app = app2.clone();
        let nav_shared = Arc::clone(&shared2);
        let material = app_material::material_for(Surface::Sessions);
        let mut builder = WebviewWindowBuilder::new(
            &app2,
            SESSIONS_LABEL,
            WebviewUrl::App("sessions.html".into()),
        )
        .title("Sessions — Itervox")
        .inner_size(560.0, 680.0)
        .min_inner_size(360.0, 320.0)
        .on_navigation(move |url| match page_action(url.as_str()) {
            Some(action) => {
                handle_page_action(&nav_app, &nav_shared, action);
                false
            }
            None => true,
        });
        // A system material behind the page: a transparent window and
        // webview, and the page told before it loads (material.rs).
        if let Some(m) = material {
            builder = builder
                .transparent(true)
                .initialization_script(material::init_script(m));
        }
        match builder.build() {
            Ok(w) => {
                if let Some(m) = material {
                    app_material::apply_or_clear(&w.as_ref().window(), m, |js| {
                        let _ = w.eval(js);
                    });
                }
                let _ = w.set_focus();
                wake(&shared2);
            }
            Err(e) => eprintln!("itervox desktop: could not open the Sessions window: {e}"),
        }
    });
}

fn handle_page_action(app: &AppHandle, shared: &Arc<Shared>, action: PageAction) {
    match action {
        PageAction::Ready => wake(shared),
        PageAction::Open { daemon, session } => {
            if is_remote_key(&daemon) {
                // Rebased onto the daemon's tunnel by RemoteShared::dashboard.
                let link = session_link("http://127.0.0.1/", &session);
                open_dashboard(app, shared, &daemon, Some(link));
                return;
            }
            let base = lock(&shared.core)
                .last_records()
                .iter()
                .find(|r| r.workflow == daemon)
                .map(|r| r.base_url());
            match base {
                Some(base) => {
                    open_dashboard(app, shared, &daemon, Some(session_link(&base, &session)))
                }
                None => error_dialog(app, "That project's daemon is not running."),
            }
        }
        PageAction::NewSession { daemon } => {
            if is_remote_key(&daemon) {
                let link = new_session_link("http://127.0.0.1/");
                open_dashboard(app, shared, &daemon, Some(link));
                return;
            }
            let base = lock(&shared.core)
                .last_records()
                .iter()
                .find(|r| r.workflow == daemon)
                .map(|r| r.base_url());
            match base {
                Some(base) => open_dashboard(app, shared, &daemon, Some(new_session_link(&base))),
                None => error_dialog(app, "That project's daemon is not running."),
            }
        }
        PageAction::OpenTerminal { daemon, session } => {
            // Only a session the window was shown with the action (#278).
            let Some((host, name)) =
                terminal_target(&lock(&shared.sessions_last), &daemon, &session)
            else {
                error_dialog(app, "That session can no longer be opened in a terminal.");
                return;
            };
            // The configured terminal, validated again now; an invalid one
            // is never run: the default is (the window shows why).
            let custom = crate::terminal_command::from_saved(
                lock(&shared.core).saved.terminal_command.as_ref(),
                crate::platform::Os::current(),
            )
            .ok()
            .flatten();
            let app2 = app.clone();
            let shared2 = Arc::clone(shared);
            // Off the main thread: resolving ssh/gcloud may run the login shell.
            std::thread::spawn(move || {
                if let Err(e) =
                    crate::terminal::open(&host, &name, shared2.remote.tools(), custom.as_ref())
                {
                    error_dialog(&app2, &e);
                }
            });
        }
        PageAction::SetTerminalCommand { value } => {
            set_terminal_command(app, shared, &value);
        }
        PageAction::OpenLiveTerminal { daemon, session } => {
            // Only a session the window was shown "Live terminal" for.
            let Some(target) =
                live_terminal_target(&lock(&shared.sessions_last), &daemon, &session)
            else {
                error_dialog(app, "That session's live terminal can no longer be opened.");
                return;
            };
            open_live_terminal(app, shared, &daemon, target);
        }
        PageAction::StopSession { daemon, session } => {
            // Only an agent the window was shown Stop for, and the issue
            // that view names (#375).
            let Some(target) = stop_target(&lock(&shared.sessions_last), &daemon, &session) else {
                error_dialog(app, "That agent is no longer running.");
                return;
            };
            stop_session(app, shared, daemon, target);
        }
    }
}

/// Saves the Sessions window's "Terminal command" field (#278): `value` is
/// its JSON text, empty for Reset to default. An invalid value is refused
/// and nothing is saved; either way the page is told the outcome
/// (`window.__itervoxTerminalSaved(pref, error)`).
fn set_terminal_command(app: &AppHandle, shared: &Arc<Shared>, value: &str) {
    let os = crate::platform::Os::current();
    let result = if value.trim().is_empty() {
        Ok(None)
    } else {
        crate::terminal_command::parse_text(value, os).map(|(v, _)| Some(v))
    }
    .and_then(|next| {
        let mut core = lock(&shared.core);
        let before = std::mem::replace(&mut core.saved.terminal_command, next);
        match core.saved.save(&shared.projects_file) {
            Ok(()) => Ok(TerminalPref::of(core.saved.terminal_command.as_ref(), os)),
            Err(e) => {
                core.saved.terminal_command = before;
                Err(format!("Could not save the terminal command: {e}"))
            }
        }
    });
    let (pref, error) = match result {
        Ok(p) => {
            lock(&shared.sessions_last).terminal = p.clone();
            (Some(p), None)
        }
        Err(e) => (None, Some(e)),
    };
    let js = |v: Option<String>| v.unwrap_or_else(|| "null".into());
    let script = format!(
        "window.__itervoxTerminalSaved&&window.__itervoxTerminalSaved({},{});",
        js(pref.and_then(|p| serde_json::to_string(&p).ok())),
        js(error.and_then(|e| serde_json::to_string(&e).ok())),
    )
    .replace('\u{2028}', "\\u2028")
    .replace('\u{2029}', "\\u2029");
    if let Some(w) = app.get_webview_window(SESSIONS_LABEL) {
        let _ = w.eval(script);
    }
    wake(shared);
}

/// Opens (or focuses) the terminal window of one session (#278 phase 2,
/// terminal_window.rs): the daemon's terminal-only page from its own
/// origin, the token handed over by the origin-guarded initialization
/// script, never in the URL. One window per session; closing it detaches.
/// For a project read through its host's hub (#334) the page is the hub's
/// (`<hub>/hub/p/<member>/sessions/terminal`), with the hub token and
/// bound to the hub's origin, and the terminal is read-only; it opens only
/// on the route the Sessions window offered it for.
fn open_live_terminal(
    app: &AppHandle,
    shared: &Arc<Shared>,
    daemon: &str,
    target: LiveTerminalTarget,
) {
    // A remote daemon's link is rebased onto its tunnel by dash::target.
    let base = if is_remote_key(daemon) {
        Some("http://127.0.0.1/".to_string())
    } else {
        lock(&shared.core)
            .last_records()
            .iter()
            .find(|r| r.workflow == daemon)
            .map(|r| r.base_url())
    };
    let Some(base) = base else {
        error_dialog(app, "That project's daemon is not running.");
        return;
    };
    let link = crate::terminal_window::page_link(&base, &target.id);
    let (t, _) = match dash::target(shared, daemon, Some(link)) {
        Ok(x) => x,
        Err(e) => {
            error_dialog(app, &e);
            return;
        }
    };
    // The route must still be the one "Live terminal" was offered for: a
    // hub-routed project (read-only through the hub) whose hub went down
    // since, or the other way round, is chosen again from the window.
    if crate::terminal_window::hub_member(&t.url) != target.hub_member {
        error_dialog(
            app,
            "That project's connection changed since the Sessions window showed it: choose Live terminal again.",
        );
        return;
    }
    let page = PageWindow {
        key: target.window,
        title: target.title,
        size: crate::terminal_window::WINDOW_SIZE,
        min_size: crate::terminal_window::MIN_WINDOW_SIZE,
        what: "terminal",
    };
    open_page_window(app, shared, page, t);
}

/// A window that shows one daemon page (the terminal window, the companion
/// window): its key in [`Shared::page_windows`], title and sizes, and what
/// to call it in an error.
struct PageWindow {
    key: String,
    title: String,
    size: (f64, f64),
    min_size: (f64, f64),
    what: &'static str,
}

/// Opens, focuses or rebuilds `page`'s window on `t` (the daemon's page,
/// its origin and token; [`crate::terminal_window::reopen_plan`]): the
/// token handed over by the origin-guarded initialization script, never in
/// the URL, and navigation kept on that origin.
fn open_page_window(app: &AppHandle, shared: &Arc<Shared>, page: PageWindow, t: DashTarget) {
    let (Ok(url), Some(origin)) = (tauri::Url::parse(&t.url), t.origin.clone()) else {
        error_dialog(app, "That project's dashboard has no web address to open.");
        return;
    };
    let app2 = app.clone();
    let shared2 = Arc::clone(shared);
    let _ = app.run_on_main_thread(move || {
        use crate::terminal_window::{reopen_plan, Built, Reopen};
        let next = Built::new(&origin, t.token.as_deref());
        let held = lock(&shared2.page_windows).get(&page.key).cloned();
        let open = held
            .as_ref()
            .and_then(|(label, _)| app2.get_webview_window(label));
        match reopen_plan(open.is_some(), held.as_ref().map(|(_, b)| b), &next) {
            Reopen::Focus => {
                if let Some(w) = open {
                    let _ = w.show();
                    let _ = w.unminimize();
                    let _ = w.set_focus();
                }
                return;
            }
            // The daemon's origin or token changed since the window was
            // built: its page cannot reconnect. Close it and build anew
            // under a fresh label (the old one is released only once the
            // close is processed).
            Reopen::Rebuild => {
                if let Some(w) = open {
                    let _ = w.destroy();
                }
            }
            Reopen::Create => {}
        }
        let n = shared2
            .window_generation
            .fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let label = format!("{}-{n}", page.key);
        #[cfg(target_os = "macos")]
        let _ = app2.set_activation_policy(tauri::ActivationPolicy::Regular);
        let (nav_origin, win_origin) = (origin.clone(), origin.clone());
        let mut builder = WebviewWindowBuilder::new(&app2, &label, WebviewUrl::External(url))
            .title(&page.title)
            .inner_size(page.size.0, page.size.1)
            .min_inner_size(page.min_size.0, page.min_size.1)
            // The page stays on the daemon's origin; a link to another
            // site (a pull request, the tracker) opens in the browser.
            .on_navigation(move |u| {
                if crate::terminal_window::navigation_allowed(&nav_origin, u.as_str()) {
                    return true;
                }
                send_out(Some(&nav_origin), u.as_str());
                false
            })
            .on_new_window(move |u, _features| {
                send_out(Some(&win_origin), u.as_str());
                tauri::webview::NewWindowResponse::Deny
            })
            .on_download(dash::download_handler({
                let origin = origin.clone();
                move || Some(origin.clone())
            }));
        if let Some(token) = t.token.as_deref() {
            builder = builder.initialization_script(token_init_script(&origin, token));
        }
        match builder.build() {
            Ok(w) => {
                lock(&shared2.page_windows).insert(page.key.clone(), (label, next));
                let _ = w.set_focus();
            }
            Err(e) => eprintln!(
                "itervox desktop: could not open the {} window: {e}",
                page.what
            ),
        }
    });
}

/// Opens `url` in the person's browser when it is another site than the
/// window's `origin` ([`crate::dashboard::link_target`]); whether it did.
fn send_out(origin: Option<&str>, url: &str) -> bool {
    use crate::dashboard::{link_target, LinkTarget};
    match link_target(origin, url) {
        LinkTarget::Browser => dash::open_link_in_browser(url),
        LinkTarget::Editor => dash::open_link_in_editor(url),
        LinkTarget::Stay => return false,
    }
    true
}

/// Opens (or focuses) the companion window of issue `req.identifier` of
/// `daemon` (companion_window.rs), asked for by that project's dashboard
/// webview: the daemon's companion page from its own origin (or, for a
/// project read through its host's hub, the hub's page for the member),
/// with the token handed over as for the terminal window. One window per
/// (daemon or hub member, issue): a second request focuses it, whatever
/// mode it asks for.
fn open_companion_window(
    app: &AppHandle,
    shared: &Arc<Shared>,
    daemon: &str,
    req: crate::companion_window::CompanionRequest,
) {
    use crate::companion_window as cw;
    let (base, project, remote) = page_base(shared, daemon);
    let Some(base) = base else {
        error_dialog(app, "That project's daemon is not running.");
        return;
    };
    let Some(link) = cw::page_link(&base, &req.identifier, req.mode) else {
        return;
    };
    let (t, _) = match dash::target(shared, daemon, Some(link)) {
        Ok(x) => x,
        Err(e) => {
            error_dialog(app, &e);
            return;
        }
    };
    let id = req.identifier.as_str();
    let (key, title) = match crate::terminal_window::hub_member(&t.url) {
        Some(member) => (
            cw::hub_window_label(daemon, &member, id),
            cw::hub_window_title(id, &project, remote.as_deref()),
        ),
        None => (
            cw::window_label(daemon, id),
            cw::window_title(id, &project, remote.as_deref()),
        ),
    };
    let page = PageWindow {
        key,
        title,
        size: cw::WINDOW_SIZE,
        min_size: cw::MIN_WINDOW_SIZE,
        what: "companion",
    };
    open_page_window(app, shared, page, t);
}

/// The route a project's dashboard webview was opened on: the origin its
/// token script is bound to, and the hub member it goes through (`None` on
/// the daemon's own address).
#[derive(Debug, Clone, PartialEq, Eq)]
struct ShownRoute {
    origin: String,
    hub_member: Option<String>,
}

impl ShownRoute {
    /// Whether a page window built now on `origin` and `url` (the
    /// project's current route) is on this same route: same origin and
    /// same hub member, or neither through a hub.
    fn matches(&self, origin: Option<&str>, url: &str) -> bool {
        origin == Some(self.origin.as_str())
            && crate::terminal_window::hub_member(url) == self.hub_member
    }
}

/// Where a page window of `daemon` starts from: the base its page link is
/// built on (`None` when its daemon is not running), the project's name,
/// and the remote connection's. A remote daemon's link is rebased onto
/// its tunnel (or its hub route) by dash::target.
fn page_base(shared: &Shared, daemon: &str) -> (Option<String>, String, Option<String>) {
    if is_remote_key(daemon) {
        let (project, conn) = shared.remote.names(daemon);
        return (Some("http://127.0.0.1/".to_string()), project, Some(conn));
    }
    let core = lock(&shared.core);
    let base = core
        .last_records()
        .iter()
        .find(|r| r.workflow == daemon)
        .map(|r| r.base_url());
    let project = core
        .view(daemon)
        .map(|v| v.name.clone())
        .unwrap_or_else(|| "itervox".into());
    (base, project, None)
}

/// Opens (or focuses) the live terminal window of session `id` (an
/// `itervox-<6 hex>` id, checked by
/// [`crate::terminal_window::live_terminal_request`]) of `daemon`, asked
/// for by that project's dashboard webview right after it started the
/// session with New session (#278). The same window "Live terminal" opens
/// from the Sessions window (same key, so either finds the other's), on
/// the route the dashboard shows the project through: the daemon's own
/// address, or its host's hub, where it is read-only. The session is not
/// looked up in the Sessions window's view (which is read only while that
/// window is open, and not yet refreshed): the page shows what the daemon
/// grants the token for that session, as the dashboard itself does.
fn open_started_session_terminal(
    app: &AppHandle,
    shared: &Arc<Shared>,
    daemon: &str,
    shown: &ShownRoute,
    id: &str,
) {
    use crate::terminal_window as tw;
    let (base, project, remote) = page_base(shared, daemon);
    let Some(base) = base else {
        error_dialog(app, "That project's daemon is not running.");
        return;
    };
    let (t, _) = match dash::target(shared, daemon, Some(tw::page_link(&base, id))) {
        Ok(x) => x,
        Err(e) => {
            error_dialog(app, &e);
            return;
        }
    };
    // Only on the route the asking dashboard is on: a dashboard shown
    // through the hub (read-only) never gets the tunnel's terminal, nor the
    // other way round, after the project's route changed since it opened.
    if !shown.matches(t.origin.as_deref(), &t.url) {
        error_dialog(
            app,
            "That project's connection changed since its dashboard opened: open the session's Live terminal from the Sessions window.",
        );
        return;
    }
    let (key, title) = match tw::hub_member(&t.url) {
        Some(member) => (
            tw::hub_window_label(daemon, &member, id),
            tw::hub_window_title(id, &project, remote.as_deref()),
        ),
        None => (
            tw::window_label(daemon, id),
            tw::window_title(id, &project, remote.as_deref()),
        ),
    };
    let page = PageWindow {
        key,
        title,
        size: crate::terminal_window::WINDOW_SIZE,
        min_size: crate::terminal_window::MIN_WINDOW_SIZE,
        what: "terminal",
    };
    open_page_window(app, shared, page, t);
}

#[cfg(test)]
mod tests {
    use super::ShownRoute;

    fn route(origin: &str, member: Option<&str>) -> ShownRoute {
        ShownRoute {
            origin: origin.into(),
            hub_member: member.map(String::from),
        }
    }

    /// A New session's terminal opens only on the route its dashboard is
    /// on: the hub's read-only route never turns into the tunnel's, nor
    /// the other way round, and never another origin or hub member.
    #[test]
    fn started_session_terminal_opens_only_on_the_dashboards_route() {
        let tunnel = "http://127.0.0.1:50002/sessions/terminal?id=itervox-abc123";
        let hub = "http://127.0.0.1:50001/hub/p/app/sessions/terminal?id=itervox-abc123";
        // Unchanged routes.
        let direct = route("http://127.0.0.1:50002", None);
        assert!(direct.matches(Some("http://127.0.0.1:50002"), tunnel));
        let via_hub = route("http://127.0.0.1:50001", Some("app"));
        assert!(via_hub.matches(Some("http://127.0.0.1:50001"), hub));
        // Shown through the hub, the project now on its tunnel: refused.
        assert!(!via_hub.matches(Some("http://127.0.0.1:50002"), tunnel));
        // Shown on the tunnel, the project now through the hub: refused.
        assert!(!direct.matches(Some("http://127.0.0.1:50001"), hub));
        // Same origin, but the route switched between hub and direct, or
        // to another member: refused.
        let same_origin_hub =
            "http://127.0.0.1:50002/hub/p/app/sessions/terminal?id=itervox-abc123";
        assert!(!direct.matches(Some("http://127.0.0.1:50002"), same_origin_hub));
        assert!(!route("http://127.0.0.1:50002", Some("app"))
            .matches(Some("http://127.0.0.1:50002"), tunnel));
        let other_member = "http://127.0.0.1:50001/hub/p/web/sessions/terminal?id=itervox-abc123";
        assert!(!via_hub.matches(Some("http://127.0.0.1:50001"), other_member));
        // A local daemon restarted on another port, or no origin: refused.
        let local = route("http://127.0.0.1:8090", None);
        assert!(local.matches(
            Some("http://127.0.0.1:8090"),
            "http://127.0.0.1:8090/sessions/terminal?id=itervox-abc123"
        ));
        assert!(!local.matches(
            Some("http://127.0.0.1:8091"),
            "http://127.0.0.1:8091/sessions/terminal?id=itervox-abc123"
        ));
        assert!(!local.matches(
            None,
            "http://127.0.0.1:8090/sessions/terminal?id=itervox-abc123"
        ));
    }
}
