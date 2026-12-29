# Settings only: one config format

Itervox began as an implementation of OpenAI's Symphony spec: one
`WORKFLOW.md` per project, YAML front matter for the settings and a Liquid
prompt as the body. It has grown well beyond that spec (the hub, Slack,
guardrails, plans you approve before work starts, local issues in git, packs,
the crew view), and its configuration grew with it: since #129 and #239 most
settings live in layered JSONC files (`~/.itervox/settings.jsonc` <
`WORKFLOW.md` < `.itervox/settings.jsonc` < `.itervox/settings.local.jsonc`).

This document plans the last step: **every setting in the settings files,
every prompt in a Markdown file, and `WORKFLOW.md` read when it is there but
never required.** It is done in three pull requests.

## Where things stand after PR A

| What | Where |
|---|---|
| Every section (`agent`, `automations`, `dependencies`, `guardrails`, `hooks`, `hub`, `knowledge`, `memory`, `needs_person`, `packs`, `polling`, `pr_events`, `pr_lanes`, `related`, `server`, `sessions`, `tracker`, `workspace`) | the settings files (a front-matter copy still applies and is reported as deprecated) |
| `agent.profiles`, `agent.available_models` | the settings files; the profile editor and `itervox models refresh` write them there |
| The task prompt | `WORKFLOW.md`'s body, or the Markdown file `agent.prompt_file` names |
| A profile's identity and instructions | `SOUL.md` and `INSTRUCTIONS.md` under `.itervox/agents/<name>/` (unchanged) |
| `itervox_schema_version: 2` | `WORKFLOW.md` (until PR B) |
| `agent.reviewer_prompt` | `WORKFLOW.md` (legacy; `itervox init --update --force` moves it into the reviewer profile's `INSTRUCTIONS.md`) |

## The three pull requests

**A — settings can hold everything (0.3.x, additive).** This PR.

- `guardrails`, `sessions` and `pr_events` join `config.LayeredSections`, with
  their keys in `config.SettingFields` (schema, Settings page).
- `agent.profiles` and `agent.available_models` leave
  `config.FrontMatterKeptKeys`: the profile save and delete
  (`adapter_profiles.go`), quickstart's `local` profile and
  `itervox models refresh` write the settings file through `persistSettings`,
  which takes the key out of `WORKFLOW.md` in the same save. The settings form
  of a profile is `workflow.ProfilesSetting`, with the key names the old YAML
  writer used (that writer, `MutateProfilesBlock`, is removed).
- `agent.prompt_file`: a Markdown file, relative to the project folder, whose
  content is the prompt in place of `WORKFLOW.md`'s body. It is watched like
  the settings files, in the policy fingerprint, protected in a sandbox like
  `WORKFLOW.md`, exported as the body by `itervox export --symphony`, and
  `itervox doctor` warns when a body is then unused.
- `guardrails`, `sessions.terminal_write` and `sessions.tmux_control` are
  refused in the user file (`config.checkProjectOnlyKeys`).

**B — `WORKFLOW.md` becomes optional (0.4.0).**

- The schema line moves to `.itervox/settings.jsonc`; a project with no
  `WORKFLOW.md` is recognised by that file.
- A built-in default prompt applies when there is neither a body nor
  `agent.prompt_file`.
- What keys off the `WORKFLOW.md` path today keys off the project folder: the
  `--workflow` flags, `HEARTBEAT.md`, the hub registry, the tmux session tags
  (`@itervox-project`), the config watcher, the policy fingerprint, and the
  desktop app and editor extensions' project discovery.
- `itervox init` and `quickstart` stop writing `WORKFLOW.md`.

**C — migration and the docs (0.4.0).**

- `itervox init --update` moves what is left: the body into
  `.itervox/prompt.md` with `agent.prompt_file` set, then removes
  `WORKFLOW.md` (after `WORKFLOW.md.bak`, with `--dry-run`, and refused if the
  config in effect would change).
- The guides, the site and the desktop app describe the settings-only layout.

## Decisions

1. **`WORKFLOW.md` stays readable.** It remains the lowest project layer (the
   project and local files win over it) and the import and export format, so
   a Symphony repository and every existing project keep working. That keeps
   B and C from being breaking changes.
2. **Prompts stay Markdown.** Settings point to prompt files
   (`agent.prompt_file`, `soul_file`, `instructions_file`) instead of holding
   long Liquid templates as escaped JSON strings.
3. **Some keys are each project's own.** The user file reaches every project
   its owner runs, so it may not set the guardrails or the two switches that
   let the dashboard type into a terminal. The project and local files (and
   the front matter) may.
4. **Versions.** A ships in a 0.3 release: nothing that worked stops working.
   B and C are 0.4.0, a minor bump as 0.2.0 (schema 2, breaking) and 0.3.0
   (#239, not breaking) were; with decision 1 they are not breaking either.

## Open questions for B

- The schema line's name and value in the settings file (`itervox_schema_version: 3`?).
- The default prompt's content, and whether `itervox init` writes it out for
  editing or relies on the built-in copy.
- How the hub registry and the desktop app name a project with no
  `WORKFLOW.md` (the folder, with a migration of existing registry records).
