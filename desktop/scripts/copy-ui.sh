#!/usr/bin/env bash
# Copies the @itervox/ui design tokens (web/packages/ui) into the desktop
# app's own pages (desktop/dist/ui/), which theme.css imports. Run by
# `make desktop-ui`, which `make desktop` and `make desktop-test` run first.
#
# The copy is committed, so a build that calls `cargo tauri build` directly
# (the Windows CI job, the release workflow, `cargo tauri dev`) still has it;
# `make ui-drift` (part of `make verify`) fails when it differs from the
# package, so it is never edited by hand. Edit web/packages/ui and run
# `make desktop-ui`.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SRC="$ROOT/web/packages/ui"
DEST="$ROOT/desktop/dist/ui"

# The pages draw their own surfaces (theme.css); they need the tokens only.
FILES=(tokens.css)

mkdir -p "$DEST"
for f in "${FILES[@]}"; do
	if ! cmp -s "$SRC/$f" "$DEST/$f"; then
		cp "$SRC/$f" "$DEST/$f"
		echo "desktop-ui: copied web/packages/ui/$f to desktop/dist/ui/$f"
	fi
done
echo "desktop-ui: desktop/dist/ui matches web/packages/ui"
