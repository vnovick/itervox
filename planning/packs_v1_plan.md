# Packs v1 — core pass (plan, implementation record and rounds log)

> Goal: build the core of itervox Packs v1 from `docs/design/packs.md`
> (branch `packs/v1`, stacked on `docs/pack-format`, PR #363): manifest parse
> and strict validation with a published JSON Schema; install from a
> directory or zip into `.itervox/packs/` with a SHA-256 lock the daemon
> enforces; a layered `packs` settings list that wires pack profiles,
> playbooks and rules into the existing loaders at the lowest precedence;
> the permissions envelope; run provenance; the `itervox pack` CLI and
> doctor checks. Not in this pass: per-backend skill and MCP delivery,
> `pack import`, `pack update`, signatures/registry (v2).
>
> Invariants that bound it (CLAUDE.md): one goroutine mutates `State`
> (provenance fields set only in `startRun` / `recordHistory` / the stall
> exit); the cfgMu allowlist does not grow (everything packs adds to `cfg` is
> load-time); the package dependency order holds (`config` never imports
> `packs`); layered settings go through `config.SetSettings`; no `os.Exit`
> in `cmd/itervox`; a run without a pack keeps its prompt digest.

## Inventory / grounding (Round 0)

Every integration point, located by command on the base `origin/docs/pack-format`
(`f784fef3`):

| Integration point | Command | Output (excerpt) |
|---|---|---|
| Layered sections | `git show origin/docs/pack-format:internal/config/layers.go \| grep -n "^var LayeredSections\|^var ListSections"` | `52:var LayeredSections = []string{"agent", "automations", "dependencies", "hooks", "hub", "polling", "server", "tracker", "workspace"}` / `56:var ListSections = []string{"automations"}` |
| config.Load / parser | `... config.go \| grep -n "^func Load\|^func fromWorkflow"` | `953:func Load(path string)`, `993:func fromWorkflow(wf *workflow.Workflow, workflowPath string)` |
| config.Load callers | `grep -rn "config\.Load(" cmd internal \| grep -v _test \| wc -l` | `20` (19 in cmd/itervox, 1 in internal/evals/live.go) |
| Explain (`config show`) | `grep -n "fromWorkflow(" internal/config/*.go` | explain.go:122 calls fromWorkflow, not Load → a pack hook must sit in fromWorkflow |
| Schema-2 soul/instructions | `... config.go \| grep -n "readProfileTemplateFile(workflowPath, soulFile)"` | `1540:` resolved relative to WORKFLOW.md (`resolveWorkflowRelativeFile`) |
| SettingFields / schema | `grep -n "// ── " internal/config/settings_fields.go`; Makefile `settings-schema: go generate ./cmd/itervox/` | sorted per section; `TestSettingsSchemaCoversEveryLayeredField` / `HasNoUnreadEntries` / `PublishedFileIsCurrent` gate it |
| Playbook loader | `... internal/playbook/playbook.go \| grep -n "^func Load\|^func Dir"` | `104:func Dir`, `125:func Load(dir string)`; names `^[a-z0-9][a-z0-9_-]{0,63}$` (no dot) |
| Playbook call sites | `grep -rn "playbook\.Load(playbook\.Dir" internal` | 4, all in internal/orchestrator/playbook.go |
| Rules loader | `... internal/rules/merge.go \| grep -n "^func Resolve"` | `176:func Resolve(workflowPath string, t Target)`; ids `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` |
| Run provenance | `... internal/orchestrator/run.go \| grep -n "PromptDigest, entry.PromptParts ="` | `175:` in startRun; digest fields written only when present (memory/playbook/task precedent) |
| init carve-outs | `... cmd/itervox/repo_readiness.go \| grep -n '"!.itervox/playbooks/",'` | `60:` in `agentsGitignoreCarveOuts`; `needed` list in `patchRootGitignoreForAgents` (init_migrate.go); `.itervox/.gitignore` has `/*.json` with `!/rules.json`, `!/memory.json` (init_agents.go:102) |
| doctor | `... cmd/itervox/doctor.go \| grep -n "^func collectDoctorReport"` | `317:`; sections render in `renderDoctorReport`, exit in `doctorExitCode` |
| `config show` | `... cmd/itervox/config_cmd.go \| grep -n "^func configCmd"` | `42:` → `config.Explain` |
| Secrets helpers | `git grep -n "func ValidateSettingValue\|func IsSecretKey\|func IsEnvReference\|func ParseJSONC" origin/docs/pack-format -- internal/config/` | settings_schema.go:186, frontmatter_report.go:147/151, layers.go:280 |
| Backends on base | `... backend_command.go \| grep -n "^var SupportedBackends"` | `claude, codex, opencode, cursor, custom` — **no omp runner** |
| Egress (#349) | `git grep -c "egress" origin/docs/pack-format -- internal/config/*.go` | 1 hit, `playbooks.go:20: "regression"` — a substring false positive: **no egress config on base** (on `origin/guardrails/egress`: `agent.egress` off\|allowlist, `egress_allow`, `egress_defaults`) |
| permission_mode project default (#361) | `git grep -c '"agent.permission_mode"' origin/docs/pack-format -- internal/config/settings_fields.go` | exit 1 (none); profile-level `PermissionMode` exists (config.go:1608) |
| Skills inventory | `ls internal/skills` | the skill/plugin/MCP/hook scanners (scan_skills.go, scan_mcp.go, scan_hooks.go, …) — the seam for pass 2's delivery and `pack import` |
| Profile editor writes | `grep -n "profilesToEntries(" cmd/itervox/*.go` | adapter_profiles.go:157 and :269 write **every** `ProfilesCfg()` entry into WORKFLOW.md → pack profiles must be filtered (G1) |

## Design decisions (read first)

1. **Where `internal/packs` sits.** It needs `config` (ParseJSONC, VerifyCheck,
   AgentProfile), `playbook.Parse` and `rules.Parse` to validate; those import
   `config`, so `config` cannot call `packs`. `config` owns the settings shape
   (`PackEntry`, `ResolvedPack`, `PackPermissions`) and a resolver seam
   (`RegisterPackResolver`); `packs` registers itself from `init`;
   `fromWorkflow` calls it last (so Explain and Load both resolve). A binary
   without the resolver fails a load that enables packs (`ErrNoPackSupport`),
   never runs without the envelope. `go list -deps ./internal/packs` →
   atomicfs, config (+ its deps), logging, playbook, rules.
2. **Local-only keys.** `packs` is a list section (set whole by one layer), so
   "honoured only in the local layer" is decided by the layer that set the
   list (`packsLayer`); a true value in any other layer is a load error.
3. **Lowest precedence.** Pack profiles are added only where no project
   profile has the full name; pack rules are a layer below `user`; pack
   playbooks are added only where the name is free.
4. **Envelope.** Defaults fill a pack profile's (and a shadowing project
   profile's) unset isolation / push / permission_mode / allowed_actions;
   `Looseners` lists isolation, push, permission_mode, allowed_actions,
   lane exclusions (`!path`) and `guardrails.enabled: false`; lanes are
   project-wide, so pack lane paths join `guardrails.lanes` (stricter for
   every run — documented).
5. **Lock as the source of truth at run time.** Runs use the bytes the load
   read and checked against the lock (G2).

## Implementation map (scope item → code → tests)

| # | Scope item | Code | Tests |
|---|---|---|---|
| 1 | Manifest parse + strict validation, published schema | internal/packs/{shape,manifest,semver,files,validate,schema}.go; site/public/schema/pack.schema.json (`go generate` via `itervox pack schema`) | TestParseManifestDesignExample, TestParseManifestRejects (40 cases), TestParseManifestSecretKeyNeedsEnvReference, TestParseManifestDevDaemonSkipsVersionCheck, TestValidateLicense, TestSemverRanges, TestCleanRel, TestValidateDirDesignPack, TestValidateDirRejectsBadFiles (17), TestValidateDirPackSizeCap, TestValidateDirSymlinks, TestPackSchemaPublishedFileIsCurrent, TestPackSchemaMatchesManifestStruct, TestPackSchemaShape |
| 2 | Install dir/zip, lock, refusal, carve-outs | internal/packs/{install,lock}.go; cmd/itervox/init_agents.go, init_migrate.go | TestInstallFromDirWritesLock, TestVerifyInstalledDetectsTampering, TestInstallFromZip, TestInstallZipRefusesUnsafeEntries, TestExtractEntryIsBounded, TestLoadRefusesLockMismatch, TestInitGitignoreCarvesOutPacks, TestUpgradeFromV021 |
| 3 | `packs` layered list, namespacing, loaders, config show | internal/config/{packs,layers,config,explain,settings_fields,settings_schema}.go; internal/packs/resolve.go; internal/rules/packs.go; internal/playbook/packs.go; orchestrator rules.go/playbook.go | TestPacksIsALayeredListSection, TestPacksWithoutResolverFailClosed, TestParsePackEntriesRejects, TestPackEntriesSchemaInSettings, TestLoadAddsPackProfilesPlaybooksAndRules, TestPackContentHasLowestPrecedence, TestLoadPicksHighestMatchingVersion, TestPackEntriesSubsetAndErrors, TestExplainNamesThePack, TestPackRulesLayerIsLowestAndNamespaced, TestLoadForAddsPackPlaybooks, TestPacksSharingANamespaceAreRefused |
| 4 | Permissions envelope | internal/packs/envelope.go | TestLoadRefusesLooseningEnvelope (5), TestLoadRefusesGuardrailsOffUnderPushDaemon, TestOverridePermissionsOnlyInLocalLayer, TestSecondOpinionLaneJoinsAndIsACeiling, TestCreateIssueActionNeedsAProjectProfile |
| 5 | Provenance | orchestrator state.go, run.go, run_provenance.go, event_loop.go, reconcile.go; server.go; snapshot_build.go; web schemas.ts | TestNoPackDigestIsByteIdenticalToBeforePacks, TestRunRecordsPackProvenance, TestStalledPackRunKeepsProvenance, TestCompletedRunWithoutPackWritesNoPackKeys |
| 6 | CLI + doctor | cmd/itervox/{pack_cmd,doctor_packs,doctor,usage,main}.go; internal/packs/check.go | TestPackCLILifecycle, TestPackEnableIsUndoneWhenTheWorkflowDoesNotLoad, TestPackEnableLocalStartsFromTheProjectList, TestPackInstallReviewShowsWhatThePackAsksFor, TestDoctorReportsPackLockMismatch, TestDoctorShowsOverrideAndMissingTools, TestCheckReportsIncompatibleDaemonAndUninstalled, TestCheckReportsToolsEnvTrackerAndNotes, TestPackProfilesStayOutOfWorkflow |

## Seams left for pass 2

- **Skills delivery** — `ResolvedPack.Skills` (paths) and the manifest's
  per-profile `skills`; `deliveryTable` in validate.go records each backend's
  route (all native per design §5). Worker-side materialisation into
  `.agents/skills` / `.claude/skills` (+ `info/exclude`) and the `inlined`
  `## Skills` block (a new digest component) are not built.
- **MCP delivery** — `ResolvedPack.MCPFile`, `Pack.MCPServers` (parsed,
  validated, printed at install), `CursorApproveRepoMCPs` (local-only, parsed
  and shown by doctor). No runner flags/env yet.
- **Automations, evals** — `AutomationsFile` / `EvalsDir` recorded and
  validated (automations with the `automations` setting's type rules); not
  merged into `cfg.Automations` or `itervox evals`.
- **Models/args on fallback** — `ComposeCommand` builds the default
  backend's command; per-backend models/args for `backend_fallback` switches
  are not yet applied.
- **`pack import`, `pack update`** — not built. `internal/skills` scanners are
  the import seam.
- **Egress enforcement** — waits for #349; `ResolvedPack.EgressEnforced`
  stays false and doctor says so.
- **omp** — accepted in manifests; a profile on omp falls back to the next
  listed runnable backend (`TestPackProfileFallsBackFromUnrunnableBackend`)
  until a runner exists.
- **Reload on install** — the config watcher does not watch the lock or
  `.itervox/packs/`; a new install inside an enabled range is picked up on
  the next reload (`pack enable` writes the settings file, which reloads).
- **Merge-by-name for `packs`** — design §13's open question; v1 keeps list
  semantics (a local list replaces the project's; `enable --local` seeds it).

---

# Rounds — review log

> Each round critiques the deliverable above, lists gaps (stable labels),
> applies fixes, and decides whether another round is needed. Done only on a
> round that finds nothing.

## Round 1 — initial implementation, then attack it

Built items 1–6 (commits `745e9667` … `891e72a8`). Then attacked the result.

- **G1 (high) — pack profiles would be written into WORKFLOW.md.** Grounding
  row "Profile editor writes": both `profilesToEntries` call sites write all
  of `ProfilesCfg()`. Fix: skip `AgentProfile.Pack != ""` (returns nil when
  nothing is left, as before for an empty map); `refusePackProfileEdit`
  refuses a dashboard save, rename or delete of a pack profile. Test
  `TestPackProfilesStayOutOfWorkflow` → `--- PASS`.
- **G2 (critical) — the lock was bypassed at run time.** Rules and playbooks
  were re-read from the pack directory on every run, after the load's lock
  check. Falsified by breaking it: with `PackLayers` re-reading the file,
  `TestPackFilesChangedAfterLoadReachNoRun` fails with
  `expected: "Never downgrade a dependency." actual: "TAMPERED"`. Fix: keep
  the bytes the load read and checked (`readVerified` compares each read
  with the scan's SHA-256) in `RulesData` / `PackPlaybook.Data`; runs parse
  those. Restored code → `ok`.
- **G42 (medium) — a test passing for the wrong reason.** The zip header-lie
  test logged `header-lie error: zip: not a valid zip file`: archive/zip
  refused it, our bound was never reached. Fix: `extractEntry` takes an
  opener; `TestExtractEntryIsBounded` feeds an over-cap stream. Breaking the
  bound (`if false && n > MaxFileBytes`) → `--- FAIL ... An error is expected
  but got nil.`; restored → PASS.
- **G70 (medium) — a pack with `create_issue` broke dispatch validation**
  (`ValidateAgentProfiles` requires `create_issue_state`, which a manifest
  cannot set). Fix: pack profiles get the other actions; the ceiling still
  allows `create_issue` for a shadowing project profile.
  `TestCreateIssueActionNeedsAProjectProfile` → PASS.
- **G48 (low) — doctor's incompatible-daemon message repeated itself**
  ("incompatible daemon version: packs: … incompatible daemon version").
  Fixed; `TestCheckReportsIncompatibleDaemonAndUninstalled` asserts the exact
  line `packs: itervox-pack.jsonc: incompatible daemon version: the pack
  needs itervox >=0.3.5, this is 0.3.0`.
- **G51 (low) — `requires.tracker` was validated but never checked.** Doctor
  now warns when the project's tracker is not listed
  (`TestCheckReportsToolsEnvTrackerAndNotes`).
- **G59, G-lanes2, G-hooks, G-autosecret, G-review (coverage)** — tests
  added for a namespace clash, the `second_opinion` lane, a `hooks` key, an
  inline secret in automations.jsonc, and the install review's verify / MCP /
  tool lines. All PASS.
- **Envelope tests really test.** Disabling the permission_mode and lane
  checks in envelope.go →
  `--- FAIL: TestLoadRefusesLooseningEnvelope/permission_bypass`,
  `--- FAIL: TestLoadRefusesLooseningEnvelope/human_lane_removed`.

Falsification trail (candidates ruled out):

- *G7 — automations / reviewer / backend_fallback name a pack profile before
  the resolver adds it.* `grep -rn "ValidateBackendFallback(\|ValidateReviewerProfile(\|ValidateAutomationsWithDefaults(\|ValidateAgentProfiles("`
  → every config-side call is in `ValidateDispatch` (validate.go:250–263),
  after `Load`; refuted.
- *G29 — a profile-name pattern refuses dotted names.* `grep -rn "profileNameRe\|validProfileName\|ProfileNamePattern" internal/server internal/config cmd/itervox`
  → no hits; refuted.
- *Cross-profile load checks skipped for pack profiles* (push daemon without
  guardrails, process isolation with SSH hosts): confirmed by reading
  fromWorkflow — `ValidatePushDaemon` ran before the hook. Fixed by
  re-running `ValidateIsolationHosts` / `ValidatePushDaemon` after it.

Material changes → Round 2 required.

## Round 2 — review of Round 1

- **G73 (low) — CLAUDE.md described the old read path** ("records playbooks
  and the rules file … read by LoadFor"). Fixed to the lock-checked bytes.
- **G74 (high) — `pack enable --local` silently disabled the project's
  packs.** `packs` is a list section: a local file that sets it replaces the
  project's list whole, and enable/disable on a local file with no list
  started from `[]`. Falsified by breaking the fix (`return nil, nil`) →
  `--- FAIL: TestPackEnableLocalStartsFromTheProjectList ... the project's
  pack stays enabled`. Fix: the first local list starts from the project's
  and the command says so; restored → `ok`.
- **G67 (accepted) — envelope defaults on a shadowing project profile are
  written back by a later dashboard save** (`UpsertProfile` carries
  Isolation/Push/PermissionMode over). The values are stricter than the
  project's unset ones; recorded, not changed.
- **G82 (accepted) — pack lanes are project-wide** (guardrails lanes have no
  per-profile scope): stricter for every run; documented in
  configuration.mdx.
- Checked, no gap: Zod/Go parity of the new history fields
  (`grep -n "packLockHash" web/src/types/schemas.ts internal/server/server.go`
  → both); egress gap is logged, not invented (no `Egress` field added to
  config); `permission_mode` uses the profile-level field.

Material changes (G73, G74) → Round 3 required.

## Round 3 — completeness proofs

Completeness proof 1 — **every manifest field is parsed, validated and
published, or none of them**: `TestPackSchemaMatchesManifestStruct` walks the
shape (the parser's and the schema's single definition) against the Go types
recursively. Leaf inventory from the published schema (a script walking
`site/public/schema/pack.schema.json`): 41 field paths = 40 Go struct fields
(compared by that test) + the `$schema` editor key (accepted, not stored).
Of the 40, `TestParseManifestDesignExample` asserts the parsed value of 39
(the design example sets no `lanes.second_opinion`); the 40th is asserted by
`TestSecondOpinionLaneJoinsAndIsACeiling`.

- **G75 (low, test-only) — `TestParseManifestDesignExample` did not assert
  `description`.** Found while proving the field claim above; assertion
  added (`--- PASS: TestParseManifestDesignExample`).
- **G76 (low, plan-only) — the rule count was wrong.** The plan said 51
  rules; `awk '/^Completeness proof 2/{f=1} /^Partition check/{f=0} f && /^\| [0-9]/' planning/packs_v1_plan.md | wc -l`
  → `52`. Corrected below.

Completeness proof 2 — **every design rule of §3/§4/§7/§8/§10/§11 ↔ code ↔
test** (52 rules; each row's tests were run by name in Round 4):

| § | Rule | Code | Test(s) |
|---|---|---|---|
| 2 | manifest at the root | validate.go ValidateDir | TestValidateDirRejectsBadFiles/no_manifest |
| 3 | schema 1 | shape `schema` const | TestParseManifestRejects/schema_2, schema_missing, float_schema |
| 3 | publisher/name lowercase | namePattern | …/name_without_publisher, uppercase_name |
| 3 | semver version | ParseVersion | …/version_not_semver; TestSemverRanges |
| 3 | SPDX license | validateLicense | TestValidateLicense; …/license_not_SPDX, license_missing |
| 3 | itervox range vs daemon | checkDaemonVersion | …/daemon_too_old; TestDaemonVersionGatesLoad; TestParseManifestDevDaemonSkipsVersionCheck |
| 3 | backends map + levels | shape | …/unknown_backend, bad_support_level, no_backends |
| 3 | profile soul/instructions files | shape + ValidateDir | …/profile_without_soul; …BadFiles/missing_soul, empty_instructions |
| 3 | profile backend listed | validate | …/profile_backend_unlisted |
| 3 | models/args per listed backend | validate | …/models_backend_unlisted, args_backend_unlisted |
| 3 | verify = VerifyCheck shape | config.ParseVerifyChecks | …/verify_ci_reserved, verify_no_run, verify_timeout_zero; TestVerifyChecksMessagesUnchanged |
| 3 | require_evidence names | shape + ValidEvidenceCheckName | …/require_evidence_bad |
| 3 | profile skills ⊂ provides.skills | validate | …/skills_not_provided |
| 3 | reviewer_chain ⊂ profiles | validate; resolve | …/reviewer_chain_unknown; TestLoadAddsPackProfilesPlaybooksAndRules |
| 2 | playbook front matter | loadPlaybook | …BadFiles/playbook_bad_name, playbook_bad_front_matter |
| 2 | rules.json schema | rules.PackLayer | …BadFiles/rules_invalid, rule_id_too_long_with_prefix |
| 2 | skills/<s>/SKILL.md | ValidateDir | …BadFiles/skill_without_SKILL.md |
| 5.3 | mcp env names only, command | readMCP | …BadFiles/mcp_env_value, mcp_no_command |
| 2 | automations format | checkAutomations | …BadFiles/automations_wrong_type |
| 2 | evals dir | ValidateDir | …BadFiles/evals_not_a_dir |
| 3 | requires.env names, `?` | shape; Check | …/env_value; TestCheckReportsToolsEnvTrackerAndNotes |
| 3 | requires.tracker | shape; Check | …/tracker_unknown; TestCheckReportsToolsEnvTrackerAndNotes |
| 3 | permissions enums | shape | …/isolation_unknown, push_unknown, permission_mode_unknown |
| 3 | egress_allow hosts | hostRe | …/egress_host_bad, egress_allow_without_allowlist |
| 3 | lanes add paths only | validate | …/lane_exclusion |
| 3 | allowed_actions supported | InvalidAgentActions | …/unknown_action |
| 4 | envelope = defaults | withEnvelopeDefaults | TestLoadAddsPackProfilesPlaybooksAndRules; TestPackContentHasLowestPrecedence |
| 4 | loosening fails naming pack + key | Looseners/applyEnvelope | TestLoadRefusesLooseningEnvelope (isolation, push, permission_mode, allowed_actions, lanes.human); TestLoadRefusesGuardrailsOffUnderPushDaemon; TestSecondOpinionLaneJoinsAndIsACeiling |
| 4 | host outside egress_allow | — (no egress config on base) | **logged gap G-EGRESS**; recorded (EgressEnforced=false), doctor info line tested in TestCheckReportsToolsEnvTrackerAndNotes |
| 4 | override_permissions local only | parsePackEntries | TestOverridePermissionsOnlyInLocalLayer; TestParsePackEntriesRejects |
| 4 | override shown by doctor + provenance | Check; startRun | TestDoctorShowsOverrideAndMissingTools; TestRunRecordsPackProvenance |
| 4 | install review + `--yes` without TTY | renderPackReview, packInstall | TestPackInstallReviewShowsWhatThePackAsksFor; TestPackCLILifecycle |
| 4 | no hooks | shape (no key) | TestParseManifestRejects/hooks_refused |
| 5.1 | validate claims vs delivery table | deliveryTable | TestValidateDirDesignPack (omp note) |
| 7 | install location | InstallDir/Commit | TestInstallFromDirWritesLock |
| 7 | `!.itervox/packs/` carve-out (+ lock) | init_migrate.go, init_agents.go | TestInitGitignoreCarvesOutPacks; TestUpgradeFromV021 |
| 7 | lock: source + SHA-256 per file | lockEntryFor | TestInstallFromDirWritesLock |
| 7 | daemon refuses mismatch | selectInstalled/compareLock | TestLoadRefusesLockMismatch; TestVerifyInstalledDetectsTampering; TestPackFilesChangedAfterLoadReachNoRun |
| 7 | layered `packs` list section | LayeredSections/ListSections/SettingFields | TestPacksIsALayeredListSection; TestPackEntriesSchemaInSettings; settings schema tests |
| 7 | lowest precedence, project wins | addPack; rules/playbook | TestPackContentHasLowestPrecedence; TestPackRulesLayerIsLowestAndNamespaced |
| 7 | config show names the pack | packSettings | TestExplainNamesThePack |
| 7 | namespacing profiles/playbooks/rules | addPack; LoadFor; PackLayer | TestLoadAddsPackProfilesPlaybooksAndRules; TestLoadForAddsPackPlaybooks |
| 8 | pack@version + lock hash on runs | startRun/recordHistory/stall | TestRunRecordsPackProvenance; TestStalledPackRunKeepsProvenance |
| 8 | digest component only when present | digest() | TestNoPackDigestIsByteIdenticalToBeforePacks (golden computed on the previous run_provenance.go) |
| 10 | parses against the published schema | shape ↔ schema | TestPackSchemaMatchesManifestStruct; TestPackSchemaPublishedFileIsCurrent |
| 10 | relative, inside, no `..`, no symlink out | CleanRel/resolveIn/ScanDir | TestCleanRel; …BadFiles/path_escapes, absolute_path; TestValidateDirSymlinks |
| 10 | unzip refuses traversal/symlinks | extractZip | TestInstallZipRefusesUnsafeEntries |
| 10 | size caps 10 MB / 1 MB | ScanDir/extractEntry | TestValidateDirPackSizeCap; …BadFiles/file_too_large; TestExtractEntryIsBounded |
| 10 | secrets `$VAR` only (manifest, mcp, automations) | checkSecrets (IsSecretKey/IsEnvReference); ValidateSettingValue("automations") | TestParseManifestSecretKeyNeedsEnvReference; …/credential_in_a_string; …BadFiles/mcp_inline_secret, automations_inline_secret |
| 10 | inline prompts rejected | rejectInlinePrompts | …/inline_prompt, inline_soul |
| 11 | new/validate/install/list/enable/disable/remove | pack_cmd.go | TestPackCLILifecycle; TestPackEnableIsUndoneWhenTheWorkflowDoesNotLoad; TestPackEnableLocalStartsFromTheProjectList |
| 11 | doctor: tools, lock, loosened, backend, daemon version | check.go, doctor_packs.go | TestDoctorReportsPackLockMismatch; TestDoctorShowsOverrideAndMissingTools; TestCheckReportsIncompatibleDaemonAndUninstalled |

Partition check: 52 rows = 51 with code and test + 1 logged gap (G-EGRESS)
(`grep -c "logged gap"` over the rows → `1`; duplicate rule names → none);
no rule appears twice; §9 (import) and §5.2/5.3 delivery are pass 2.

Runtime evidence (built binary, `-X main.version=0.3.5`, temp project):

```
== pack install (no tty, no --yes)
itervox pack install: --yes is required without a terminal (review the pack above first)
exit=2
== pack enable
Enabled acme/starter (^0.1.0) in .itervox/settings.jsonc.
== config show (pack rows)
agent.profiles.starter.worker            "pack profile"   pack (acme/starter@0.1.0 (.itervox/packs/acme/starter/0.1.0))
agent.profiles.starter.worker.isolation  "process"        pack (acme/starter@0.1.0 (...))
packs  [{"name":"acme/starter","version":"^0.1.0"}]       project (.itervox/settings.jsonc)
== tamper → doctor exit=1
  ERROR: acme/starter: lock mismatch: packs: acme/starter@0.1.0: the installed files no longer match packs.lock.json (changed: profiles/worker/SOUL.md); ...
```

Gates on the head (command → result):

- `gofmt -l cmd internal` → empty; `go vet ./cmd/... ./internal/...` → exit 0;
  `GOOS=windows go vet ./cmd/... ./internal/...` → exit 0.
- `golangci-lint run --build-tags dev ./cmd/... ./internal/...` → `0 issues.`
- `make deadcode` → exit 0 `check-deadcode: clean (19 allowlisted)`;
  `make no-os-exit` → exit 0 `clean (no os.Exit outside exit.go)`.
- `make settings-schema` → no diff in `site/public/schema/`; settings schema
  tests and `TestPackSchemaPublishedFileIsCurrent` PASS.
- `go test -race` over `./internal/...` and `./cmd/...`: only the known
  container-only failures (TestEnqueue_RollsBackOnPersistFailure,
  TestOrchestratorAdapterUpsertProfile_RenameAtomicityOnWriteFailure,
  TestQuestion{EnqueueFailureClearsKey,EnqueueFailureDoesNotConsumeOldReply,FallbackAtShutdownCorrectsLedger},
  TestSettingsSaveWriteFailureLeavesMemoryUntouched,
  TestWriteFile_NoPartialOnTempFailure, the en_US.UTF-8 cases of
  TestRemotePromptRedirectIsByteExact).
- `npx vitest run` (web) → `279 passed`, `2333 passed`;
  `pnpm exec tsc --noEmit -p tsconfig.app.json` → no output.

Round 3 changed a test and the plan (G75, G76) → Round 4 required.

## Round 4 — terminal confirmation

Nothing edited in this round; every check re-run on the head:

- All tests the plan names, run by anchored name over the six packages
  (a script extracting every `Test…` name from this file, then
  `go test -race -count=1 -v -run '^(…)$' ./internal/{packs,config,rules,playbook,orchestrator}/ ./cmd/itervox/`)
  → `57 named tests in the plan; 57 PASS; 0 FAIL`.
- Subtest counts re-derived by `go test -v … | uniq -c`: 40
  (TestParseManifestRejects), 17 (TestValidateDirRejectsBadFiles), 5
  (TestLoadRefusesLooseningEnvelope) — as the tables say.
- Rule table: 52 rows, 1 logged gap, no duplicates (commands above).
- Gates repeated after Round 2/3: gofmt empty; vet and Windows vet exit 0;
  golangci-lint `0 issues.`; `make deadcode` exit 0; `make no-os-exit`
  exit 0; `make settings-schema` leaves `site/public/schema/` unchanged;
  `go test -race ./cmd/itervox/ ./internal/packs/ ./internal/config/` →
  only the two known container-only cmd failures.

**No new gaps. Goal met for this pass.**

### Round summary

| Round | Outcome | Gaps found |
|---|---|---|
| 0 | integration points grounded by command output | — |
| 1 | items 1–6 built; attacked; fixed | G1, G2, G42, G70, G48, G51, G59 + coverage gaps (G7, G29 refuted) |
| 2 | review of Round 1; fixed | G73, G74 (G67, G82 accepted) |
| 3 | completeness proofs (41 field paths, 52 rules), gates, runtime run | G75, G76 (test/plan only) |
| 4 | terminal re-run of every named test, count and gate; no edits | none → done |
