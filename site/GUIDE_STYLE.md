# How to write an Itervox guide

A guide answers one question a reader has: "How do I …?" Most readers skim:
they read the title, look at the first picture, and follow the numbered
steps. Write for that reader first, and keep the depth below for the reader
who needs it.

## The shape of a guide

```mdx
---
title: Review an agent's changes          # what you can do, in plain words
description: Comment on the diff, send the whole review back to the agent, and see what it changed in reply.
sidebar:
  label: Review changes                   # 2–4 words
  badge: { text: New, variant: tip }      # only for guides new since the last release
---

import { Aside, CardGrid, LinkCard, Steps, TabItem, Tabs } from '@astrojs/starlight/components';
import GuideShot from '../../../components/GuideShot.astro';
```

Then, in this order:

1. **Opening** (no heading, two or three short sentences). What it does for
   you, and when you would use it. Not its history.
2. **The picture.** One screenshot of the feature, right after the opening
   (`<GuideShot … eager />`). A reader should see what it looks like before
   reading how it works.
3. **In short** (`<Aside type="tip" title="In short">`): what you need
   first, where to find it, and the one thing to remember. Three bullets at
   most.
4. **Do it.** One `##` section per task, named as the task ("Send a review
   to the agent"). Steps go in `<Steps>`: one action per step, the exact
   names of buttons and menus in **bold**, a screenshot after the step it
   shows. When the same task can be done in several places (dashboard,
   desktop app, terminal, API), put them in `<Tabs>` so each reader sees
   only their way.
5. **How it works.** Plain words, a short list or a small flow. Say what
   happens and why it is safe; leave internals to the reference.
6. **Settings.** A table: setting, default, what it does. Link to the
   [configuration reference](/configuration/) for the rest.
7. **Troubleshooting.** `### <the symptom, as a reader would say it>`, then
   the fix.
8. **Related.** A `<CardGrid>` of two to four `<LinkCard>`s.

Long reference material (every option, every edge case) stays in the guide,
after "How it works", under headings that say what they cover. Nothing true
is cut to make a guide shorter; it moves down.

## Writing rules

- Short sentences, one idea each. Aim for about 15 words.
- Talk to the reader: "Click **Pause dispatch**", not "the user can pause".
- Name things as the product does. Buttons, tabs and menus in **bold**;
  commands, settings, files and API routes in `code`.
- Say what a new term means the first time: "a *profile* is a named agent
  setup: its model, prompt and permissions".
- Lead with the result, then the method.
- No internal issue numbers (`#213`), code names or ticket ids in the text.
  If the version matters, say it once at the end: "Available since 0.3.3."
- `<Aside type="caution">` for anything that can lose work, spend money or
  expose a secret; `<Aside type="note">` for good-to-know; nothing else in
  asides.
- Examples use sample data: `DEMO-12`, `example.com`, `acme/app`. Never a
  real person, company or token-shaped string.
- Every statement must match the product. Check button labels in `web/src`,
  commands and flags in `cmd/itervox`, settings in `internal/config`. When
  unsure, keep the original wording.
- Keep anchors other pages link to. Before you rename a heading, search for
  `guides/<slug>/#` across the repo.

## Screenshots

- A guide about something you can see has a picture in its first screen and
  one for each main task.
- Dashboard shots come from the capture pipeline (`web/e2e/guide-shots/`,
  see its README): route-mocked, in dark and light, at device scale 2.
- A capture that exists in one theme only (an editor in its own colour
  theme) uses `<GuideShot themes="dark" …>`.
- Alt text says what is in the picture. The caption says why it matters.
- Terminal guides show the command and its real output in a code block, or
  a recorded terminal video (`<GuideVideo>`).

## Before you finish

- [ ] The title says what you can do; the description is one sentence.
- [ ] The opening and the picture fit in the first screen.
- [ ] Steps are numbered and use the product's exact names.
- [ ] `pnpm -C site build` passes, and every link and anchor resolves.
- [ ] Every fact was checked against the code.
