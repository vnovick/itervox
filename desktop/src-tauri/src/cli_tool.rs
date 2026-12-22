//! The command-line tool the app manages (#130).
//!
//! **Install Command-Line Tool…** puts a symlink named `itervox` into
//! `/usr/local/bin` (when the user can write there) or else
//! `~/.local/bin`, pointing at the daemon bundled in the app
//! (`Itervox.app/Contents/MacOS/itervox`). That symlink is what "the CLI the
//! app manages" means: an app update replaces the bundle in place, so the
//! symlink, and every `itervox` command run through it, follows the update
//! with nothing to do. A file the app did not create (a Homebrew or
//! hand-copied `itervox`) is never touched by [`try_install`]: when it is
//! another itervox, [`replace`] moves it aside (to the Trash on the Mac)
//! only after the person agrees in a dialog; anything else stays.
//!
//! **Linux (#260)** links `~/.local/bin/itervox` only (no root), and says so
//! when that directory is not on PATH. From a `.deb` the link points at the
//! installed `/usr/bin/itervox`. An AppImage mounts itself at a new
//! temporary path on every launch, so a link into it would break: the app
//! copies the daemon to `~/.local/share/itervox/bin/itervox`, links that,
//! and refreshes the copy when a newer AppImage starts.
//!
//! **Windows (#260)** has no symlinks for this: the app adds its install
//! directory, where `itervox.exe` sits, to the user's PATH instead.

use std::io::ErrorKind;
use std::path::{Path, PathBuf};

use crate::platform::Os;

/// The name of the link the app installs.
pub const LINK_NAME: &str = "itervox";

/// Where the link may go on the Mac, in order of preference.
pub fn link_dirs(home: Option<&Path>) -> Vec<PathBuf> {
    let mut dirs = vec![PathBuf::from("/usr/local/bin")];
    if let Some(h) = home {
        dirs.push(h.join(".local/bin"));
    }
    dirs
}

/// How the command-line tool is installed on a platform.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CliPlan {
    /// A symlink named `itervox` in the first usable of `dirs`, pointing at
    /// `target` (the Mac, Linux).
    Link { dirs: Vec<PathBuf>, target: PathBuf },
    /// `dir` (where `itervox.exe` is) added to the user's PATH (Windows).
    UserPath { dir: PathBuf },
}

/// The AppImage's stable copy of the daemon: the link target on Linux when
/// the app runs from an AppImage.
pub fn appimage_copy(home: &Path) -> PathBuf {
    home.join(".local/share/itervox/bin").join(LINK_NAME)
}

/// Whether `sidecar` lies inside the running AppImage's mount (`$APPDIR`).
pub fn in_appimage(sidecar: &Path, appdir: Option<&Path>) -> bool {
    appdir.is_some_and(|d| !d.as_os_str().is_empty() && sidecar.starts_with(d))
}

/// The plan for `os`: the Mac as before; Linux `~/.local/bin` (pointing at
/// the AppImage copy when `appdir` holds the sidecar); Windows the user
/// PATH. `None` when there is no home directory to install into.
pub fn plan(os: Os, home: Option<&Path>, sidecar: &Path, appdir: Option<&Path>) -> Option<CliPlan> {
    match os {
        Os::Mac => Some(CliPlan::Link {
            dirs: link_dirs(home),
            target: sidecar.to_path_buf(),
        }),
        Os::Linux => {
            let home = home?;
            let target = if in_appimage(sidecar, appdir) {
                appimage_copy(home)
            } else {
                sidecar.to_path_buf()
            };
            Some(CliPlan::Link {
                dirs: vec![home.join(".local/bin")],
                target,
            })
        }
        Os::Windows => sidecar
            .parent()
            .map(|d| CliPlan::UserPath { dir: d.into() }),
    }
}

/// What is at a link location.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum LinkState {
    Absent,
    /// A symlink to this app's bundled daemon.
    Managed,
    /// A symlink the app installed earlier, pointing into another (moved,
    /// deleted or second) copy of the app.
    Stale(PathBuf),
    /// Anything else: not ours, never replaced.
    Foreign,
}

/// Whether `target` is the bundled daemon of some `.app`, or of some
/// AppImage mount (`/tmp/.mount_Itervo…/usr/bin/itervox`, a link an older
/// build may have made).
fn is_bundle_sidecar(target: &Path) -> bool {
    let app = target.ends_with(Path::new("Contents/MacOS").join(LINK_NAME))
        && target
            .ancestors()
            .nth(3)
            .and_then(Path::extension)
            .is_some_and(|e| e == "app");
    let appimage = target.ends_with(Path::new("usr/bin").join(LINK_NAME))
        && target
            .ancestors()
            .nth(3)
            .and_then(Path::file_name)
            .is_some_and(|n| n.to_string_lossy().starts_with(".mount_"));
    app || appimage
}

pub fn inspect(link: &Path, sidecar: &Path) -> LinkState {
    let Ok(meta) = std::fs::symlink_metadata(link) else {
        return LinkState::Absent;
    };
    if !meta.file_type().is_symlink() {
        return LinkState::Foreign;
    }
    match std::fs::read_link(link) {
        Ok(t) if t == sidecar => LinkState::Managed,
        Ok(t) if is_bundle_sidecar(&t) => LinkState::Stale(t),
        _ => LinkState::Foreign,
    }
}

/// The state of the managed command-line tool across `dirs`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CliStatus {
    /// Not installed (or only someone else's `itervox` exists).
    NotInstalled,
    Installed(PathBuf),
    /// A link of ours points into another copy of the app.
    NeedsRepair(PathBuf),
}

pub fn status(dirs: &[PathBuf], sidecar: &Path) -> CliStatus {
    let mut stale = None;
    for d in dirs {
        let link = d.join(LINK_NAME);
        match inspect(&link, sidecar) {
            LinkState::Managed => return CliStatus::Installed(link),
            LinkState::Stale(_) if stale.is_none() => stale = Some(link),
            _ => {}
        }
    }
    stale.map_or(CliStatus::NotInstalled, CliStatus::NeedsRepair)
}

/// The menu item for `status` on `os`: Windows says PATH, not a link.
pub fn menu_item_for(os: Os, status: &CliStatus) -> (String, bool) {
    if os != Os::Windows {
        return menu_item(status);
    }
    match status {
        CliStatus::NotInstalled | CliStatus::NeedsRepair(_) => {
            ("Add Command-Line Tool to PATH…".into(), true)
        }
        CliStatus::Installed(p) => (format!("Command-line tool: {} on PATH", p.display()), false),
    }
}

/// The menu item for `status`: label and whether it is clickable.
pub fn menu_item(status: &CliStatus) -> (String, bool) {
    match status {
        CliStatus::NotInstalled => ("Install Command-Line Tool…".into(), true),
        CliStatus::Installed(p) => (format!("Command-line tool: {}", p.display()), false),
        CliStatus::NeedsRepair(_) => ("Repair Command-Line Tool…".into(), true),
    }
}

/// Whether the app runs from a translocated (read-only, randomised) path:
/// Gatekeeper does that to an app opened from its download location. Links
/// into it would break, and the app cannot update itself there.
pub fn is_translocated(path: &Path) -> bool {
    path.components()
        .any(|c| c.as_os_str() == "AppTranslocation")
}

#[cfg(unix)]
fn symlink(target: &Path, link: &Path) -> std::io::Result<()> {
    std::os::unix::fs::symlink(target, link)
}

/// Windows installs through the user PATH, never a link.
#[cfg(not(unix))]
fn symlink(_target: &Path, _link: &Path) -> std::io::Result<()> {
    Err(std::io::Error::new(
        ErrorKind::Unsupported,
        "symbolic links are not used on this platform",
    ))
}

/// Points `link` at `target` atomically (a temporary link renamed over it).
fn replace_symlink(link: &Path, target: &Path) -> std::io::Result<()> {
    let tmp = link.with_file_name(format!(".{LINK_NAME}.tmp-{}", std::process::id()));
    match std::fs::remove_file(&tmp) {
        Err(e) if e.kind() != ErrorKind::NotFound => return Err(e),
        _ => {}
    }
    symlink(target, &tmp)?;
    std::fs::rename(&tmp, link).inspect_err(|_| {
        let _ = std::fs::remove_file(&tmp);
    })
}

/// What sits at a link location the app did not create.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Occupant {
    /// An itervox installed another way. `homebrew` is the version when it
    /// is a link into Homebrew's Cellar; `None` for a copied or built
    /// binary (or a link to one).
    Itervox { homebrew: Option<String> },
    /// Something that is not itervox; `points_to` when it is a link.
    Other { points_to: Option<PathBuf> },
}

impl Occupant {
    /// How a dialog names it: "Homebrew's itervox 0.2.1".
    pub fn describe(&self) -> String {
        match self {
            Occupant::Itervox { homebrew: Some(v) } => format!("Homebrew's itervox {v}"),
            Occupant::Itervox { homebrew: None } => "an itervox installed separately".into(),
            Occupant::Other { points_to: Some(t) } => format!("a link to {}", t.display()),
            Occupant::Other { points_to: None } => "a file that is not itervox".into(),
        }
    }
}

/// A string every itervox binary carries: its Go module path.
const ITERVOX_MARK: &[u8] = b"github.com/vnovick/itervox";

/// Most of a file read to find [`ITERVOX_MARK`].
const MAX_SNIFF: u64 = 512 << 20;

/// The Homebrew version when `target` is a link into `…/Cellar/itervox/<v>/`.
fn homebrew_version(target: &Path) -> Option<String> {
    let parts: Vec<String> = target
        .components()
        .map(|c| c.as_os_str().to_string_lossy().into_owned())
        .collect();
    parts
        .windows(3)
        .find(|w| w[0] == "Cellar" && w[1] == LINK_NAME)
        .map(|w| w[2].clone())
}

/// Whether the file at `path` (followed through links) is an itervox
/// binary. It is read, never run.
fn is_itervox_binary(path: &Path) -> bool {
    use std::io::Read;
    let mut bytes = Vec::new();
    let read = std::fs::File::open(path).and_then(|f| f.take(MAX_SNIFF).read_to_end(&mut bytes));
    read.is_ok() && bytes.windows(ITERVOX_MARK.len()).any(|w| w == ITERVOX_MARK)
}

/// What occupies `link`, which [`inspect`] found [`LinkState::Foreign`].
pub fn occupant(link: &Path) -> Occupant {
    let points_to = std::fs::read_link(link).ok();
    if let Some(v) = points_to.as_deref().and_then(homebrew_version) {
        return Occupant::Itervox { homebrew: Some(v) };
    }
    if is_itervox_binary(link) {
        return Occupant::Itervox { homebrew: None };
    }
    Occupant::Other { points_to }
}

/// Why one location could not take the link.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Problem {
    /// `link` exists and the app did not create it.
    Occupied { link: PathBuf, occupant: Occupant },
    /// The user may not write to `dir` (`/usr/local/bin` on most Macs).
    NoPermission { dir: PathBuf },
    /// Anything else that failed in `dir`.
    Failed { dir: PathBuf, error: String },
}

impl Problem {
    fn line(&self) -> String {
        match self {
            Problem::Occupied { link, occupant } => format!(
                "{} is {}, not managed by Itervox.",
                link.display(),
                occupant.describe()
            ),
            Problem::NoPermission { dir } => {
                format!(
                    "{}: you do not have permission to write there.",
                    dir.display()
                )
            }
            Problem::Failed { dir, error } => format!("{}: {error}", dir.display()),
        }
    }
}

/// Why the command-line tool was not installed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum InstallError {
    /// The app runs from where it was downloaded (Gatekeeper's copy).
    Translocated,
    /// Every location had a problem, one per location.
    Blocked(Vec<Problem>),
}

impl InstallError {
    /// The dialog text: one line per location.
    pub fn message(&self) -> String {
        match self {
            InstallError::Translocated => {
                "Move Itervox to the Applications folder and open it from there first.".into()
            }
            InstallError::Blocked(problems) => {
                let mut msg = String::from("Could not install the command-line tool:");
                for p in problems {
                    msg.push_str("\n• ");
                    msg.push_str(&p.line());
                }
                msg
            }
        }
    }
}

/// Installs (or repairs) the link: the first of `dirs` where it is already
/// ours, or else the first that is free or ours-but-stale and writable.
/// Returns the link path. A file the app did not create is never replaced
/// here: [`replace`] does that, after the person says so.
pub fn try_install(dirs: &[PathBuf], sidecar: &Path) -> Result<PathBuf, InstallError> {
    if is_translocated(sidecar) {
        return Err(InstallError::Translocated);
    }
    if let CliStatus::Installed(p) = status(dirs, sidecar) {
        return Ok(p);
    }
    let mut problems = Vec::new();
    for d in dirs {
        let link = d.join(LINK_NAME);
        match inspect(&link, sidecar) {
            LinkState::Managed => return Ok(link),
            LinkState::Foreign => {
                problems.push(Problem::Occupied {
                    occupant: occupant(&link),
                    link,
                });
                continue;
            }
            LinkState::Absent | LinkState::Stale(_) => {}
        }
        let res = std::fs::create_dir_all(d).and_then(|()| replace_symlink(&link, sidecar));
        match res {
            Ok(()) => return Ok(link),
            Err(e) if e.kind() == ErrorKind::PermissionDenied => {
                problems.push(Problem::NoPermission { dir: d.clone() });
            }
            Err(e) => problems.push(Problem::Failed {
                dir: d.clone(),
                error: e.to_string(),
            }),
        }
    }
    Err(InstallError::Blocked(problems))
}

/// [`try_install`], its error as the dialog text.
pub fn install(dirs: &[PathBuf], sidecar: &Path) -> Result<PathBuf, String> {
    try_install(dirs, sidecar).map_err(|e| e.message())
}

/// The first location holding another itervox, which [`replace`] may
/// swap for the app's link once the person agrees.
pub fn replaceable(problems: &[Problem]) -> Option<(PathBuf, Occupant)> {
    problems.iter().find_map(|p| match p {
        Problem::Occupied { link, occupant } if matches!(occupant, Occupant::Itervox { .. }) => {
            Some((link.clone(), occupant.clone()))
        }
        _ => None,
    })
}

/// Where a replaced itervox goes: the Trash on the Mac, else a folder of
/// the app's own (Linux has no one Trash every desktop agrees on).
pub fn replaced_dir(os: Os, home: &Path) -> PathBuf {
    match os {
        Os::Mac => home.join(".Trash"),
        _ => home.join(".local/share/itervox/replaced"),
    }
}

/// A name in `dir` nothing uses yet: `itervox (replaced)`, then `… 2`.
fn free_name(dir: &Path) -> PathBuf {
    let base = format!("{LINK_NAME} (replaced by Itervox)");
    let mut candidate = dir.join(&base);
    let mut n = 2;
    while std::fs::symlink_metadata(&candidate).is_ok() {
        candidate = dir.join(format!("{base} {n}"));
        n += 1;
    }
    candidate
}

/// Moves the other itervox at `link` into `keep` and links the app's
/// `target` in its place. Only an [`Occupant::Itervox`] is moved, checked
/// again here, so a file that changed since the dialog is left alone.
/// Returns where the old one went.
pub fn replace(link: &Path, target: &Path, keep: &Path) -> Result<PathBuf, String> {
    if !matches!(occupant(link), Occupant::Itervox { .. }) {
        return Err(format!(
            "{} changed since Itervox looked at it; nothing was replaced.",
            link.display()
        ));
    }
    std::fs::create_dir_all(keep).map_err(|e| format!("{}: {e}", keep.display()))?;
    let moved = free_name(keep);
    std::fs::rename(link, &moved)
        .map_err(|e| format!("Could not move {} aside: {e}", link.display()))?;
    if let Err(e) = replace_symlink(link, target) {
        let _ = std::fs::rename(&moved, link);
        return Err(format!("Could not link {}: {e}", link.display()));
    }
    Ok(moved)
}

/// The system-wide location the Mac prefers.
pub const SYSTEM_BIN: &str = "/usr/local/bin";

/// Whether linking in `system_bin` as an administrator would install the
/// tool: the person could not write there, and nothing (or only a stale
/// link of ours) is in the way.
pub fn admin_can_install(problems: &[Problem], system_bin: &Path, target: &Path) -> bool {
    let denied = problems
        .iter()
        .any(|p| matches!(p, Problem::NoPermission { dir } if dir == system_bin));
    denied
        && matches!(
            inspect(&system_bin.join(LINK_NAME), target),
            LinkState::Absent | LinkState::Stale(_)
        )
}

/// Quotes `s` for `/bin/sh`.
fn sh_quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', r"'\''"))
}

/// The AppleScript that links `system_bin/itervox` to `target` with
/// administrator rights (macOS asks for the password).
pub fn admin_link_script(system_bin: &Path, target: &Path) -> String {
    let dir = sh_quote(&system_bin.to_string_lossy());
    let link = sh_quote(&system_bin.join(LINK_NAME).to_string_lossy());
    let shell = format!(
        "/bin/mkdir -p {dir} && /bin/ln -sfn {} {link}",
        sh_quote(&target.to_string_lossy())
    );
    let applescript = shell.replace('\\', r"\\").replace('"', "\\\"");
    format!("do shell script \"{applescript}\" with administrator privileges")
}

/// Whether `osascript` failed because the person cancelled the password
/// prompt (AppleScript error -128).
pub fn admin_cancelled(stderr: &str) -> bool {
    stderr.contains("(-128)")
}

/// Another `itervox` that a shell with `path` runs before `link`, if any.
pub fn shadowed_by(link: &Path, path: &std::ffi::OsStr) -> Option<PathBuf> {
    let first = crate::shellpath::find_in_path(LINK_NAME, path)?;
    (first != link).then_some(first)
}

/// What to add to the success message when `other` runs before `link`.
pub fn shadow_note(link: &Path, other: &Path) -> String {
    let dir = link.parent().unwrap_or(Path::new("/"));
    let brew = std::fs::read_link(other)
        .ok()
        .and_then(|t| homebrew_version(&t))
        .is_some();
    let remove = if brew {
        "run `brew uninstall itervox`".to_string()
    } else {
        format!("remove {}", other.display())
    };
    format!(
        "\n\nYour shell finds {} first, so `itervox` still runs that copy. To use the app's, {remove}, or put {} earlier on your PATH.",
        other.display(),
        dir.display()
    )
}

/// Whether `dir` is on the `PATH`-style list `path`.
pub fn on_path(dir: &Path, path: &str) -> bool {
    std::env::split_paths(path).any(|p| p == dir)
}

/// What to tell the user after installing `link` on `os`, given the app's
/// `PATH`. Linux names `~/.local/bin` when it is not on PATH.
pub fn installed_message(os: Os, link: &Path, target: &Path, path: &str) -> String {
    let dir = link.parent().unwrap_or(Path::new("/"));
    let mut msg = format!(
        "Installed {} → {}. It updates together with the app.",
        link.display(),
        target.display()
    );
    if on_path(dir, path) {
        return msg;
    }
    match os {
        Os::Mac if dir == Path::new("/usr/local/bin") => {}
        Os::Mac => msg.push_str(&format!(
            " If a new terminal does not find `itervox`, add {} to your PATH.",
            dir.display()
        )),
        Os::Linux => msg.push_str(&format!(
            " {} is not on your PATH: add it in your shell profile (for example `export PATH=\"$HOME/.local/bin:$PATH\"` in ~/.profile), then open a new terminal.",
            dir.display()
        )),
        Os::Windows => {}
    }
    msg
}

/// Copies the daemon to the AppImage's stable location `copy` (Linux),
/// atomically and executable, when it differs from `sidecar`. Returns
/// whether it wrote.
pub fn refresh_copy(sidecar: &Path, copy: &Path) -> std::io::Result<bool> {
    let new = std::fs::read(sidecar)?;
    if std::fs::read(copy).is_ok_and(|old| old == new) {
        return Ok(false);
    }
    let dir = copy.parent().unwrap_or(Path::new("."));
    std::fs::create_dir_all(dir)?;
    let tmp = dir.join(format!(".{LINK_NAME}.tmp-{}", std::process::id()));
    std::fs::write(&tmp, &new)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&tmp, std::fs::Permissions::from_mode(0o755))?;
    }
    std::fs::rename(&tmp, copy).inspect_err(|_| {
        let _ = std::fs::remove_file(&tmp);
    })?;
    Ok(true)
}

/// Linux AppImage: installs the stable copy, then links it.
pub fn try_install_with_copy(
    dirs: &[PathBuf],
    sidecar: &Path,
    copy: &Path,
) -> Result<PathBuf, InstallError> {
    refresh_copy(sidecar, copy).map_err(|e| {
        InstallError::Blocked(vec![Problem::Failed {
            dir: copy.to_path_buf(),
            error: e.to_string(),
        }])
    })?;
    try_install(dirs, copy)
}

/// [`try_install_with_copy`], its error as the dialog text.
pub fn install_with_copy(dirs: &[PathBuf], sidecar: &Path, copy: &Path) -> Result<PathBuf, String> {
    try_install_with_copy(dirs, sidecar, copy).map_err(|e| e.message())
}

/// Normalises a PATH entry for comparison on Windows: no trailing
/// separator, case-insensitive.
fn windows_path_key(entry: &str) -> String {
    entry
        .trim()
        .trim_end_matches(['\\', '/'])
        .to_ascii_lowercase()
}

/// Whether the Windows PATH value `path` (`;`-separated) holds `dir`.
pub fn windows_path_has(path: &str, dir: &Path) -> bool {
    let want = windows_path_key(&dir.to_string_lossy());
    path.split(';').any(|e| windows_path_key(e) == want)
}

/// The user PATH value with `dir` appended, or `None` when it is there
/// already. Other entries, their order and spelling are kept.
pub fn windows_path_with(path: &str, dir: &Path) -> Option<String> {
    if windows_path_has(path, dir) {
        return None;
    }
    let d = dir.to_string_lossy();
    let base = path.trim_end_matches(';');
    Some(if base.is_empty() {
        d.into_owned()
    } else {
        format!("{base};{d}")
    })
}

/// The state of the Windows tool: installed when the user PATH holds the
/// directory.
pub fn windows_status(user_path: &str, dir: &Path) -> CliStatus {
    if windows_path_has(user_path, dir) {
        CliStatus::Installed(dir.to_path_buf())
    } else {
        CliStatus::NotInstalled
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[cfg_attr(not(unix), allow(dead_code))]
    struct Fixture {
        _tmp: tempfile::TempDir,
        dirs: Vec<PathBuf>,
        sidecar: PathBuf,
    }

    #[cfg_attr(not(unix), allow(dead_code))]
    fn fixture() -> Fixture {
        let tmp = tempfile::tempdir().unwrap();
        let app = tmp.path().join("Applications/Itervox.app/Contents/MacOS");
        std::fs::create_dir_all(&app).unwrap();
        let sidecar = app.join("itervox");
        std::fs::write(&sidecar, "#!/bin/sh\n").unwrap();
        let dirs = vec![
            tmp.path().join("usr-local-bin"),
            tmp.path().join("home/.local/bin"),
        ];
        Fixture {
            _tmp: tmp,
            dirs,
            sidecar,
        }
    }

    #[cfg(unix)]
    #[test]
    fn install_links_the_bundled_daemon_and_is_idempotent() {
        let f = fixture();
        std::fs::create_dir_all(&f.dirs[0]).unwrap();
        assert_eq!(status(&f.dirs, &f.sidecar), CliStatus::NotInstalled);
        let link = install(&f.dirs, &f.sidecar).unwrap();
        assert_eq!(link, f.dirs[0].join("itervox"));
        assert_eq!(std::fs::read_link(&link).unwrap(), f.sidecar);
        assert_eq!(
            status(&f.dirs, &f.sidecar),
            CliStatus::Installed(link.clone())
        );
        assert_eq!(install(&f.dirs, &f.sidecar).unwrap(), link);
        assert_eq!(
            menu_item(&status(&f.dirs, &f.sidecar)),
            (format!("Command-line tool: {}", link.display()), false)
        );
    }

    #[cfg(unix)]
    #[test]
    fn the_link_follows_an_in_place_app_update() {
        let f = fixture();
        let link = install(&f.dirs, &f.sidecar).unwrap();
        // The updater swaps the bundle at the same path.
        std::fs::write(&f.sidecar, "#!/bin/sh\necho new\n").unwrap();
        assert_eq!(
            std::fs::read_to_string(&link).unwrap(),
            "#!/bin/sh\necho new\n"
        );
        assert_eq!(status(&f.dirs, &f.sidecar), CliStatus::Installed(link));
    }

    #[cfg(unix)]
    #[test]
    fn a_foreign_itervox_is_never_replaced() {
        let f = fixture();
        std::fs::create_dir_all(&f.dirs[0]).unwrap();
        let brew = f.dirs[0].join("itervox");
        std::fs::write(&brew, "brew").unwrap();
        // Falls through to ~/.local/bin, creating it.
        let link = install(&f.dirs, &f.sidecar).unwrap();
        assert_eq!(link, f.dirs[1].join("itervox"));
        assert_eq!(std::fs::read_to_string(&brew).unwrap(), "brew");
        // A foreign symlink is not ours either.
        std::os::unix::fs::symlink("/opt/homebrew/bin/itervox", f.dirs[1].join("x")).unwrap();
        std::fs::rename(f.dirs[1].join("x"), &link).unwrap();
        assert_eq!(inspect(&link, &f.sidecar), LinkState::Foreign);
        let err = install(&f.dirs, &f.sidecar).unwrap_err();
        assert!(err.contains("not managed by Itervox"), "{err}");
    }

    #[cfg(unix)]
    #[test]
    fn a_link_into_a_moved_app_is_repaired() {
        let f = fixture();
        std::fs::create_dir_all(&f.dirs[0]).unwrap();
        let old = PathBuf::from("/Users/me/Downloads/Itervox.app/Contents/MacOS/itervox");
        let link = f.dirs[0].join("itervox");
        std::os::unix::fs::symlink(&old, &link).unwrap();
        assert_eq!(inspect(&link, &f.sidecar), LinkState::Stale(old));
        assert_eq!(
            status(&f.dirs, &f.sidecar),
            CliStatus::NeedsRepair(link.clone())
        );
        assert_eq!(
            menu_item(&status(&f.dirs, &f.sidecar)).0,
            "Repair Command-Line Tool…"
        );
        assert_eq!(install(&f.dirs, &f.sidecar).unwrap(), link);
        assert_eq!(std::fs::read_link(&link).unwrap(), f.sidecar);
        // No temporary link is left behind.
        assert_eq!(std::fs::read_dir(&f.dirs[0]).unwrap().count(), 1);
    }

    #[cfg(unix)]
    #[test]
    fn an_unusable_location_falls_through_and_errors_name_each() {
        let f = fixture();
        // The first "directory" is a file: create_dir_all fails.
        std::fs::create_dir_all(f.dirs[0].parent().unwrap()).unwrap();
        std::fs::write(&f.dirs[0], "").unwrap();
        assert_eq!(
            install(&f.dirs, &f.sidecar).unwrap(),
            f.dirs[1].join("itervox")
        );
        std::fs::remove_file(f.dirs[1].join("itervox")).unwrap();
        std::fs::write(f.dirs[1].join("itervox"), "mine").unwrap();
        let err = install(&f.dirs, &f.sidecar).unwrap_err();
        assert!(err.contains(&f.dirs[0].display().to_string()), "{err}");
        assert!(err.contains("not managed by Itervox"), "{err}");
    }

    #[test]
    fn a_translocated_app_does_not_install() {
        let p = Path::new(
            "/private/var/folders/x/AppTranslocation/ABC/d/Itervox.app/Contents/MacOS/itervox",
        );
        assert!(is_translocated(p));
        assert!(!is_translocated(Path::new("/Applications/Itervox.app")));
        let err = install(&[PathBuf::from("/nonexistent")], p).unwrap_err();
        assert!(err.contains("Applications folder"), "{err}");
    }

    #[cfg(unix)]
    #[test]
    fn bundle_sidecar_detection_and_path_lookup() {
        assert!(is_bundle_sidecar(Path::new(
            "/A/Itervox.app/Contents/MacOS/itervox"
        )));
        assert!(!is_bundle_sidecar(Path::new(
            "/A/Itervox/Contents/MacOS/itervox"
        )));
        assert!(!is_bundle_sidecar(Path::new("/opt/homebrew/bin/itervox")));
        assert_eq!(
            link_dirs(Some(Path::new("/Users/me"))),
            vec![
                PathBuf::from("/usr/local/bin"),
                PathBuf::from("/Users/me/.local/bin")
            ]
        );
        assert!(on_path(
            Path::new("/usr/local/bin"),
            "/usr/bin:/usr/local/bin"
        ));
        assert!(!on_path(Path::new("/Users/me/.local/bin"), "/usr/bin:/bin"));
    }

    /// #260: where the command-line tool goes on each platform.
    #[test]
    fn cli_install_path_per_os() {
        let home = Path::new("/home/me");
        let mac_sidecar = Path::new("/Applications/Itervox.app/Contents/MacOS/itervox");
        assert_eq!(
            plan(Os::Mac, Some(home), mac_sidecar, None),
            Some(CliPlan::Link {
                dirs: vec![
                    PathBuf::from("/usr/local/bin"),
                    PathBuf::from("/home/me/.local/bin")
                ],
                target: mac_sidecar.into(),
            })
        );
        // Linux, .deb: ~/.local/bin only, pointing at the installed daemon.
        let deb = Path::new("/usr/bin/itervox");
        assert_eq!(
            plan(Os::Linux, Some(home), deb, None),
            Some(CliPlan::Link {
                dirs: vec![PathBuf::from("/home/me/.local/bin")],
                target: deb.into(),
            })
        );
        // Linux, AppImage: the mount moves every launch; link the copy.
        let mount = Path::new("/tmp/.mount_ItervoAbC");
        let in_mount = mount.join("usr/bin/itervox");
        assert_eq!(
            plan(Os::Linux, Some(home), &in_mount, Some(mount)),
            Some(CliPlan::Link {
                dirs: vec![PathBuf::from("/home/me/.local/bin")],
                target: PathBuf::from("/home/me/.local/share/itervox/bin/itervox"),
            })
        );
        assert_eq!(plan(Os::Linux, None, deb, None), None);
        // Windows: the install directory goes on the user PATH.
        let exe = Path::new(r"C:\Users\me\AppData\Local\Itervox\itervox.exe");
        match plan(Os::Windows, Some(home), exe, None) {
            Some(CliPlan::UserPath { dir }) => assert_eq!(dir, exe.parent().unwrap()),
            other => panic!("{other:?}"),
        }
        assert_eq!(
            menu_item_for(Os::Windows, &CliStatus::NotInstalled).0,
            "Add Command-Line Tool to PATH…"
        );
        assert_eq!(
            menu_item_for(Os::Linux, &CliStatus::NotInstalled).0,
            "Install Command-Line Tool…"
        );
    }

    #[test]
    fn windows_user_path_gains_the_install_dir_once() {
        let dir = Path::new(r"C:\Users\me\AppData\Local\Itervox");
        assert_eq!(
            windows_path_with(r"C:\bin;%USERPROFILE%\go\bin", dir).as_deref(),
            Some(r"C:\bin;%USERPROFILE%\go\bin;C:\Users\me\AppData\Local\Itervox")
        );
        assert_eq!(
            windows_path_with("", dir).as_deref(),
            Some(r"C:\Users\me\AppData\Local\Itervox")
        );
        assert_eq!(
            windows_path_with(r"C:\bin;", dir).as_deref(),
            Some(r"C:\bin;C:\Users\me\AppData\Local\Itervox")
        );
        // Already there, in any case or with a trailing separator.
        assert_eq!(
            windows_path_with(r"c:\users\ME\appdata\local\itervox\;C:\bin", dir),
            None
        );
        assert_eq!(windows_status(r"C:\bin", dir), CliStatus::NotInstalled);
        assert_eq!(
            windows_status(r"C:\bin;C:\Users\me\AppData\Local\Itervox", dir),
            CliStatus::Installed(dir.into())
        );
    }

    #[cfg(unix)]
    #[test]
    fn linux_links_local_bin_and_says_when_it_is_not_on_path() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let sidecar = tmp.path().join("usr/bin/itervox");
        std::fs::create_dir_all(sidecar.parent().unwrap()).unwrap();
        std::fs::write(&sidecar, "#!/bin/sh\n").unwrap();
        let Some(CliPlan::Link { dirs, target }) = plan(Os::Linux, Some(&home), &sidecar, None)
        else {
            panic!("no link plan");
        };
        let link = install(&dirs, &target).unwrap();
        assert_eq!(link, home.join(".local/bin/itervox"));
        assert_eq!(std::fs::read_link(&link).unwrap(), sidecar);
        let msg = installed_message(Os::Linux, &link, &target, "/usr/bin:/bin");
        assert!(
            msg.contains(&format!(
                "{} is not on your PATH",
                home.join(".local/bin").display()
            )),
            "{msg}"
        );
        let on = format!("/usr/bin:{}", home.join(".local/bin").display());
        let msg = installed_message(Os::Linux, &link, &target, &on);
        assert!(!msg.contains("not on your PATH"), "{msg}");
    }

    #[cfg(unix)]
    #[test]
    fn appimage_install_links_a_copy_that_follows_a_newer_appimage() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let mount = tmp.path().join(".mount_ItervoX1");
        let sidecar = mount.join("usr/bin/itervox");
        std::fs::create_dir_all(sidecar.parent().unwrap()).unwrap();
        std::fs::write(&sidecar, "v1").unwrap();
        let Some(CliPlan::Link { dirs, target }) =
            plan(Os::Linux, Some(&home), &sidecar, Some(&mount))
        else {
            panic!("no link plan");
        };
        let link = install_with_copy(&dirs, &sidecar, &target).unwrap();
        assert_eq!(std::fs::read_link(&link).unwrap(), target);
        assert_eq!(std::fs::read_to_string(&link).unwrap(), "v1");
        assert_eq!(status(&dirs, &target), CliStatus::Installed(link.clone()));
        // The next AppImage carries a new daemon: the copy is refreshed.
        std::fs::write(&sidecar, "v2").unwrap();
        assert!(refresh_copy(&sidecar, &target).unwrap());
        assert!(!refresh_copy(&sidecar, &target).unwrap());
        assert_eq!(std::fs::read_to_string(&link).unwrap(), "v2");
        // A link straight into an AppImage mount is ours, and stale.
        let old = PathBuf::from("/tmp/.mount_ItervoZZ/usr/bin/itervox");
        std::fs::remove_file(&link).unwrap();
        std::os::unix::fs::symlink(&old, &link).unwrap();
        assert_eq!(inspect(&link, &target), LinkState::Stale(old));
        assert_eq!(install(&dirs, &target).unwrap(), link);
        assert_eq!(std::fs::read_link(&link).unwrap(), target);
    }

    /// An executable file with `body`, as a fake binary.
    #[cfg(unix)]
    fn exe(path: &Path, body: &[u8]) {
        use std::os::unix::fs::PermissionsExt;
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, body).unwrap();
        std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o755)).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn another_itervox_is_told_apart_from_other_files() {
        let tmp = tempfile::tempdir().unwrap();
        let built = tmp.path().join("built");
        exe(
            &built,
            b"\x7fELF...github.com/vnovick/itervox/cmd/itervox...",
        );
        assert_eq!(occupant(&built), Occupant::Itervox { homebrew: None });

        let cellar = tmp
            .path()
            .join("opt/homebrew/Cellar/itervox/0.2.1/bin/itervox");
        exe(&cellar, b"#!/bin/sh\n");
        let brew = tmp.path().join("brew-link");
        std::os::unix::fs::symlink(&cellar, &brew).unwrap();
        let o = occupant(&brew);
        assert_eq!(
            o,
            Occupant::Itervox {
                homebrew: Some("0.2.1".into())
            }
        );
        assert_eq!(o.describe(), "Homebrew's itervox 0.2.1");

        let script = tmp.path().join("script");
        exe(&script, b"#!/bin/sh\necho hi\n");
        assert_eq!(occupant(&script), Occupant::Other { points_to: None });
        let elsewhere = tmp.path().join("elsewhere");
        std::os::unix::fs::symlink(&script, &elsewhere).unwrap();
        assert_eq!(
            occupant(&elsewhere),
            Occupant::Other {
                points_to: Some(script.clone())
            }
        );
    }

    #[cfg(unix)]
    #[test]
    fn a_blocked_install_names_each_location_on_its_own_line() {
        use std::os::unix::fs::PermissionsExt;
        let f = fixture();
        // /usr/local/bin as most Macs have it: there, but not writable.
        std::fs::create_dir_all(&f.dirs[0]).unwrap();
        std::fs::set_permissions(&f.dirs[0], std::fs::Permissions::from_mode(0o555)).unwrap();
        let old = f.dirs[1].join("itervox");
        exe(&old, b"github.com/vnovick/itervox 0.2.1");

        let err = try_install(&f.dirs, &f.sidecar).unwrap_err();
        std::fs::set_permissions(&f.dirs[0], std::fs::Permissions::from_mode(0o755)).unwrap();
        let InstallError::Blocked(problems) = &err else {
            panic!("{err:?}")
        };
        assert_eq!(
            problems,
            &vec![
                Problem::NoPermission {
                    dir: f.dirs[0].clone()
                },
                Problem::Occupied {
                    link: old.clone(),
                    occupant: Occupant::Itervox { homebrew: None }
                },
            ]
        );
        let msg = err.message();
        assert_eq!(msg.lines().count(), 3, "{msg}");
        assert!(
            msg.contains("you do not have permission to write there"),
            "{msg}"
        );
        assert!(
            msg.contains("an itervox installed separately, not managed by Itervox"),
            "{msg}"
        );
        // The other itervox is what the dialog offers to replace.
        assert_eq!(
            replaceable(problems),
            Some((old, Occupant::Itervox { homebrew: None }))
        );
    }

    #[cfg(unix)]
    #[test]
    fn replace_moves_the_old_itervox_aside_and_links_the_app() {
        let f = fixture();
        let link = f.dirs[1].join("itervox");
        exe(&link, b"github.com/vnovick/itervox");
        let keep = f._tmp.path().join("Trash");
        let moved = replace(&link, &f.sidecar, &keep).unwrap();
        assert_eq!(std::fs::read_link(&link).unwrap(), f.sidecar);
        assert_eq!(
            std::fs::read(&moved).unwrap(),
            b"github.com/vnovick/itervox"
        );
        assert!(moved.starts_with(&keep));
        assert_eq!(
            status(&f.dirs, &f.sidecar),
            CliStatus::Installed(link.clone())
        );

        // A second replaced copy gets a name of its own.
        std::fs::remove_file(&link).unwrap();
        exe(&link, b"github.com/vnovick/itervox v2");
        let moved2 = replace(&link, &f.sidecar, &keep).unwrap();
        assert_ne!(moved, moved2);
        assert_eq!(
            std::fs::read(&moved).unwrap(),
            b"github.com/vnovick/itervox"
        );
    }

    #[cfg(unix)]
    #[test]
    fn replace_leaves_a_file_that_is_not_itervox_alone() {
        let f = fixture();
        let link = f.dirs[1].join("itervox");
        exe(&link, b"#!/bin/sh\necho mine\n");
        let keep = f._tmp.path().join("Trash");
        let err = replace(&link, &f.sidecar, &keep).unwrap_err();
        assert!(err.contains("nothing was replaced"), "{err}");
        assert_eq!(std::fs::read(&link).unwrap(), b"#!/bin/sh\necho mine\n");
        assert!(!keep.exists());
        assert_eq!(
            replaceable(&[Problem::Occupied {
                link,
                occupant: Occupant::Other { points_to: None },
            }]),
            None
        );
    }

    #[test]
    fn replaced_files_go_to_the_trash_on_the_mac() {
        let home = Path::new("/Users/me");
        assert_eq!(replaced_dir(Os::Mac, home), home.join(".Trash"));
        assert_eq!(
            replaced_dir(Os::Linux, home),
            home.join(".local/share/itervox/replaced")
        );
    }

    #[cfg(unix)]
    #[test]
    fn administrator_install_is_offered_only_for_a_free_system_dir() {
        let f = fixture();
        let system = f.dirs[0].clone();
        let denied = [Problem::NoPermission {
            dir: system.clone(),
        }];
        assert!(admin_can_install(&denied, &system, &f.sidecar));
        // Not when the person could write there anyway.
        assert!(!admin_can_install(&[], &system, &f.sidecar));
        // Not over someone else's itervox there.
        exe(&system.join("itervox"), b"github.com/vnovick/itervox");
        assert!(!admin_can_install(&denied, &system, &f.sidecar));
    }

    #[test]
    fn the_administrator_script_quotes_the_paths() {
        let s = admin_link_script(
            Path::new("/usr/local/bin"),
            Path::new("/Applications/It's \"Itervox\".app/Contents/MacOS/itervox"),
        );
        assert!(s.starts_with("do shell script \""), "{s}");
        assert!(s.ends_with("\" with administrator privileges"), "{s}");
        assert!(s.contains(r#"/bin/ln -sfn '/Applications/It'\\''s \"Itervox\".app/Contents/MacOS/itervox' '/usr/local/bin/itervox'"#), "{s}");
        assert!(admin_cancelled("execution error: User canceled. (-128)"));
        assert!(!admin_cancelled(
            "execution error: ln: Permission denied (1)"
        ));
    }

    #[cfg(unix)]
    #[test]
    fn an_itervox_earlier_on_path_is_named_after_installing() {
        let tmp = tempfile::tempdir().unwrap();
        let brew_bin = tmp.path().join("opt/homebrew/bin");
        let cellar = tmp
            .path()
            .join("opt/homebrew/Cellar/itervox/0.2.1/bin/itervox");
        exe(&cellar, b"#!/bin/sh\n");
        std::fs::create_dir_all(&brew_bin).unwrap();
        std::os::unix::fs::symlink(&cellar, brew_bin.join("itervox")).unwrap();
        let local = tmp.path().join("home/.local/bin");
        let link = local.join("itervox");
        exe(&link, b"#!/bin/sh\n");

        let first = std::env::join_paths([&brew_bin, &local]).unwrap();
        let other = shadowed_by(&link, &first).unwrap();
        assert_eq!(other, brew_bin.join("itervox"));
        let note = shadow_note(&link, &other);
        assert!(note.contains("brew uninstall itervox"), "{note}");
        assert!(note.contains(&local.display().to_string()), "{note}");

        let ours_first = std::env::join_paths([&local, &brew_bin]).unwrap();
        assert_eq!(shadowed_by(&link, &ours_first), None);
    }
}
