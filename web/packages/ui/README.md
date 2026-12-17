# @itervox/ui

The Itervox look, as CSS: one copy for the dashboard (`web/`), the site and
docs (`site/`) and the desktop app's own pages (`desktop/dist/`).

| File | What it holds |
| --- | --- |
| `tokens.css` | The design tokens: colours, translucent "glass" surfaces and their opaque twins, radii, shadows and fonts, light and dark, with the fallbacks for no backdrop blur and reduced transparency. |
| `surfaces.css` | The shared surface classes over the tokens: `.glass-panel`, `.glass-shell`, `.glass-card`, `.glass-chip`, `.glass-sheet`, `.pill` (tones `.pill-ok`, `-warn`, `-danger`, `-accent`, `-neutral`), `.segmented` (and `.segmented-plain`), `.status-dot` (tones `.dot-ok`, `-warn`, `-danger`, `-idle`). |
| `adapters/tailwind.css` | A Tailwind v4 theme over the tokens: `text-theme-*`, `bg-theme-*`, `border-theme-*`, `shadow-theme-glow`, `rounded-sm`/`md`/`lg`/`full`, `font-sans`, `font-mono`. It defines no value of its own. |
| `adapters/starlight.css` | Starlight's `--sl-*` colours and fonts over the tokens. |
| `brand/mark.svg` | The Visor Hex mark (the favicon and the dashboard's logo tile). |
| `brand/app-icon.svg` | The app icon. |

Version 1 is CSS only: no components, no build step.

## Theme

Dark is the default. `data-theme="light"` or `data-theme="dark"` on `<html>`
picks a theme; on any other element it scopes that theme to the subtree (the
dashboard's console is dark in both themes). A page that sets no `data-theme`
anywhere follows the system setting.

## Use it

The apps reach the package by path (there is no workspace install yet).

```css
/* Dashboard (web/src/index.css), after @import 'tailwindcss' */
@import '../packages/ui/tokens.css';
@import '../packages/ui/surfaces.css' layer(components);
@import '../packages/ui/adapters/tailwind.css';

/* Site (site/src/styles/): glass.css, surfaces.css, and the docs' custom.css */
@import '../../../web/packages/ui/tokens.css';
@import '../../../web/packages/ui/surfaces.css';
@import '../../../web/packages/ui/adapters/starlight.css';
```

The desktop app's pages load `desktop/dist/theme.css`, which imports
`desktop/dist/ui/tokens.css`: a copy of `tokens.css` that `make desktop-ui`
refreshes (`make desktop` and `make desktop-test` run it first). The copy is
committed so that builds which call `cargo tauri build` directly still have
it. The desktop's own translucency needs (its glow field sits under a veil)
are the only overrides, in `desktop/dist/theme-overrides.css`, each with its
reason.

## Rules

- A surface never defines a token the package owns. Change the value here.
  `make ui-drift` (part of `make verify`) fails on a redefinition in
  `web/src`, `site/src` or `desktop/dist`, on a stale desktop copy, and when
  the favicons or the app icon in `web/public` and `site/public` differ from
  `brand/`.
- `tokens.css` repeats the light block for pages that follow the system
  setting; the two must stay identical (`make ui-drift` and
  `web/src/__tests__/tokens.contrast.test.ts` check it).
- Contrast is tested: `web/src/__tests__/tokens.contrast.test.ts` measures
  every text token on every surface, composited over the page, in both
  themes.
- Only put a class here when more than one surface uses it (or should).
  Dashboard-only recipes and Tailwind utilities stay in `web/src/index.css`.
