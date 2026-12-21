//! Itervox menu-bar app (#128): a thin Tauri v2 shell over the itervox
//! daemons, local and remote (#156), on macOS, Linux and Windows (#260).
//! Everything but `app`, `app_remote` and `app_update` is plain Rust with
//! unit tests; those three wire it to Tauri. What differs per platform is
//! in `platform` (and `autostart`), keyed by `platform::Os` so the tests
//! cover every platform from any one.

pub mod autostart;
pub mod cli_tool;
pub mod client;
pub mod companion_window;
pub mod control;
pub mod daemon_state;
pub mod dashboard;
pub mod events;
pub mod go_menu;
pub mod gpu;
pub mod hub_notify;
pub mod hub_source;
pub mod machine_health;
pub mod machine_poll;
pub mod material;
pub mod menu;
pub mod model;
pub mod needs_you;
pub mod platform;
pub mod projects;
pub mod prompt;
pub mod rail;
pub mod registry;
pub mod remote;
pub mod remote_model;
pub mod remote_ops;
pub mod sessions;
pub mod shellpath;
pub mod status;
pub mod supervisor;
pub mod sysevents;
pub mod terminal;
pub mod terminal_command;
pub mod terminal_window;
pub mod token;
pub mod tunnel;
pub mod update;
pub mod welcome;

mod app;
mod app_hub;
mod app_material;
mod app_remote;
mod app_update;

pub use app::run;
