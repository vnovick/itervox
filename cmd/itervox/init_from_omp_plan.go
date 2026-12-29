package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/playbook"
	builtinprofiles "github.com/vnovick/itervox/internal/profiles"
	"gopkg.in/yaml.v3"
)

// ompWorkerProfileName is the omp worker profile the import adds with
// --keep-default (the default agent is left as it is, so the import still
// needs a worker on omp), with omp's task (else default) model role.
// Without it the default agent itself becomes omp and no worker profile is
// added.
const ompWorkerProfileName = "omp-worker"

// ompDefaultAgentKeys are the settings that make up the default agent: the
// command and backend a run with no profile uses.
var ompDefaultAgentKeys = []string{"agent.command", "agent.backend"}

// ompTargetState is what the itervox project already has, as far as the
// import needs to know: the names it must not take and the settings it only
// fills in when unset.
type ompTargetState struct {
	// Profiles are taken profile names: WORKFLOW.md's profiles, the
	// .itervox/agents directories and the built-in profiles.
	Profiles map[string]bool
	// WorkflowProfiles are the profiles WORKFLOW.md declares.
	WorkflowProfiles map[string]bool
	ReviewerProfile  string
	PlaybooksDir     string
	Playbooks        map[string]bool
	// HumanLane is guardrails.lanes.human in effect; HumanLaneSet says
	// WORKFLOW.md writes it (else it is the built-in default list,
	// DefaultHumanLane: config.DefaultHumanLaneFor, the prompt file
	// included). HumanLaneLocal is the local settings file when it sets the
	// list: it wins over the project's, so the import adds nothing to it.
	HumanLane        []string
	HumanLaneSet     bool
	DefaultHumanLane []string
	HumanLaneLocal   string
	GuardrailsOff    bool
	// DefaultCommand / DefaultBackend are the default agent in effect
	// (agent.command / agent.backend over every layer); the *Set fields say
	// a layer sets them (else the built-in default, claude, is in effect).
	DefaultCommand    string
	DefaultBackend    string
	DefaultCommandSet bool
	DefaultBackendSet bool
	// WorkflowDefaultKeys are the default-agent keys WORKFLOW.md's front
	// matter writes; switching the default removes them there.
	WorkflowDefaultKeys []string
	// DefaultPermissionMode is agent.permission_mode in effect over every
	// layer; DefaultPermissionModeSet says a layer sets it.
	// WorkflowPermissionMode says WORKFLOW.md's front matter writes it
	// (writing it to a settings file removes it there).
	DefaultPermissionMode    string
	DefaultPermissionModeSet bool
	WorkflowPermissionMode   bool
	// ProfileModes are the configured profiles (agent.profiles over every
	// layer) and the permission_mode each sets ("" = none: it follows
	// agent.permission_mode).
	ProfileModes map[string]string
}

// ompPermissionPin is an existing profile that sets no valid permission_mode
// (none, or an unknown value that resolves like none) and would follow a new
// agent.permission_mode: the import writes its current effective mode on it,
// so the profile runs as before. Was is the value it had ("" for none).
type ompPermissionPin struct {
	Name, Mode, Was string
}

// ompDefaultAgentPlan is the change to the project's default agent: the
// command and backend a run with no profile uses (agent.command,
// agent.backend).
type ompDefaultAgentPlan struct {
	// Keep: --keep-default; nothing changes.
	Keep bool
	// Already: the default agent runs omp already; nothing changes.
	Already bool
	// Old is the default agent before the import, for the report.
	Old string
	// Command is the new agent.command (backend omp).
	Command string
	// PermissionMode is the agent.permission_mode the switch writes, from
	// omp's tools.approvalMode; empty writes none.
	PermissionMode string
	Notes          []string
	// Previous values, for the restore hint.
	OldCommand, OldBackend, OldPermissionMode          string
	OldCommandSet, OldBackendSet, OldPermissionModeSet bool
	// FromWorkflow are the keys the switch removes from WORKFLOW.md.
	FromWorkflow []string
	// SettingsFile is the settings file the switch writes, for the report
	// (set by initFromOmp; persistSettings picks the same file).
	SettingsFile string
}

// Changes reports whether the import rewrites the default agent.
func (d ompDefaultAgentPlan) Changes() bool { return !d.Keep && !d.Already }

// describeDefaultAgent renders a default agent for the report.
func describeDefaultAgent(command, backend string, commandSet, backendSet bool) string {
	if !commandSet && !backendSet {
		return "built-in default (claude)"
	}
	if !commandSet {
		command = "claude"
	}
	if backendSet && backend != "" && backend != config.BackendFromCommand(command) {
		return fmt.Sprintf("%s (backend %s)", command, backend)
	}
	return command
}

// defaultAgentIsOmp reports whether the default agent already runs omp.
func defaultAgentIsOmp(st ompTargetState) bool {
	if st.DefaultBackendSet && st.DefaultBackend != "" {
		return st.DefaultBackend == config.BackendOMP
	}
	return st.DefaultCommandSet && config.BackendFromCommand(st.DefaultCommand) == config.BackendOMP
}

// ompPlanProfile is one profile the import adds.
type ompPlanProfile struct {
	Name     string
	OmpName  string // the omp agent's name ("" for generated profiles)
	From     string // where it comes from, for the report
	Model    string
	Notes    []string
	Soul     string
	Instr    string
	ownModel bool // the omp agent file set its own model
	// Existing: an earlier import already wrote exactly this profile; it
	// is reported, not written again.
	Existing bool
}

// Command is the profile's command line.
func (p ompPlanProfile) Command() string {
	if p.Model == "" {
		return config.BackendOMP
	}
	return config.BackendOMP + " --model " + p.Model
}

// ompPlanPlaybook is one playbook the import adds.
type ompPlanPlaybook struct {
	Name    string
	From    string
	Content string
	Note    string
}

// ompRoleLine is one modelRoles entry and where it went.
type ompRoleLine struct {
	Role, Value, Target string
}

// ompImportPlan is everything `init --from-omp` would write, and the notes
// it prints.
type ompImportPlan struct {
	Profiles           []ompPlanProfile
	Roles              []ompRoleLine
	Playbooks          []ompPlanPlaybook
	PermissionMode     string
	ApprovalLine       string
	LaneAdd            []string
	LaneBase           []string // the human lane the additions join
	LaneNotes          []string
	SetReviewerProfile string
	Notes              []string // skipped/renamed/other notes
	Default            ompDefaultAgentPlan
	// Pins are the existing profiles that get an explicit permission_mode
	// because the import changes agent.permission_mode.
	Pins []ompPermissionPin
}

// changesWorkflow reports whether WORKFLOW.md's profiles or lanes are
// rewritten.
func (p ompImportPlan) changesWorkflow() bool {
	return slices.ContainsFunc(p.Profiles, func(pp ompPlanProfile) bool { return !pp.Existing }) || len(p.LaneAdd) > 0 || len(p.Pins) > 0
}

// touchesWorkflow reports whether WORKFLOW.md changes at all: its profiles
// or lanes, or a default-agent key removed from its front matter.
func (p ompImportPlan) touchesWorkflow() bool {
	return p.changesWorkflow() || (p.Default.Changes() && len(p.Default.FromWorkflow) > 0)
}

// ompSafeModel is what a --model value may hold in a profile command: the
// command runs through `bash -lc`, so no spaces, globs or shell
// metacharacters (config's Check 8 refuses most of them anyway).
var ompSafeModel = regexp.MustCompile(`^[A-Za-z0-9@._:/+=-]+$`)

// resolveOmpModel turns an omp model selector into the value a profile's
// --model gets: a concrete selector as written, an `@role` resolved through
// modelRoles (left as the role when unset or when it carries its own
// suffix — `omp --model @role` resolves it at run time), `*` as `@default`.
func resolveOmpModel(sel string, roles map[string]string) (model, note string) {
	sel = firstModelSelector(sel)
	seen := map[string]bool{}
	orig := sel
	for depth := 0; depth < 8; depth++ {
		if sel == "*" {
			sel = "@default"
		}
		role, ok := strings.CutPrefix(sel, "@")
		if !ok {
			break
		}
		if strings.Contains(role, ":") {
			note = fmt.Sprintf("kept %s: omp resolves a role with its own suffix at run time", sel)
			break
		}
		v, set := roles[role]
		if !set || seen[role] {
			note = fmt.Sprintf("kept %s: modelRoles.%s is not set, omp resolves it at run time", sel, role)
			break
		}
		seen[role] = true
		sel = firstModelSelector(v)
	}
	if sel == "" {
		return "", ""
	}
	if !ompSafeModel.MatchString(sel) {
		return "", fmt.Sprintf("model %q not imported: a profile command cannot carry it", orig)
	}
	if strings.Contains(roles[strings.TrimPrefix(orig, "@")], ",") {
		note = strings.TrimSpace(note + " first of a comma list (omp picks the first available)")
	}
	return sel, note
}

// ompItervoxName turns an omp name into an itervox profile or playbook name:
// lower case, [a-z0-9_-], at most 64 bytes.
func ompItervoxName(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	name := strings.Trim(b.String(), "-_")
	if len(name) > 56 {
		name = strings.Trim(name[:56], "-_")
	}
	return name
}

// claimName returns name, or the first free `name-omp`, `name-omp-2`, …
// when it is taken, and marks the result taken. already is true when a
// taken candidate already holds exactly this import (same(cand)), so a
// second run adds nothing.
func claimName(name string, taken map[string]bool, same func(cand string) bool) (cand string, already bool) {
	cand = name
	for i := 1; ; i++ {
		if !taken[cand] {
			taken[cand] = true
			return cand, false
		}
		if same != nil && same(cand) {
			return cand, true
		}
		if i == 1 {
			cand = name + "-omp"
		} else {
			cand = fmt.Sprintf("%s-omp-%d", name, i)
		}
	}
}

// fileHolds reports whether path exists with exactly content.
func fileHolds(path, content string) bool {
	data, err := os.ReadFile(path)
	return err == nil && string(data) == content
}

// ompArgsRe finds omp's command argument placeholders ($1, $ARGUMENTS, $@).
var ompArgsRe = regexp.MustCompile(`\$(ARGUMENTS|@|[1-9])`)

// planOmpImport decides what to write. home expands `~` in restricted
// folders; projectRoot is the directory holding WORKFLOW.md. Unless
// keepDefault (--keep-default), the default agent becomes omp; with it the
// default is left as it is and an omp-worker profile is added instead.
func planOmpImport(in ompInput, st ompTargetState, projectRoot, home string, keepDefault bool) ompImportPlan {
	var plan ompImportPlan
	roles := in.Settings.ModelRoles
	taken := map[string]bool{}
	for n := range st.Profiles {
		taken[n] = true
	}
	for _, n := range builtinprofiles.Names() {
		taken[n] = true
	}
	redact := func(what, s string) string {
		r := logging.RedactString(s)
		if r != s {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s: a value that looks like a secret was redacted", what))
		}
		return r
	}

	// Approval mode → permission_mode on every profile the import adds, and
	// agent.permission_mode when the default agent switches to omp.
	switch in.Settings.ApprovalMode {
	case "":
		plan.ApprovalLine = "tools.approvalMode not set (omp's default is yolo) → permission_mode left unset (bypass)"
	case "yolo":
		plan.PermissionMode = "bypass"
		plan.ApprovalLine = "tools.approvalMode yolo → permission_mode: bypass (omp runs with --approval-mode yolo)"
	case "write", "always-ask", "always-ask-cached":
		plan.PermissionMode = "sandbox"
		plan.ApprovalLine = fmt.Sprintf("tools.approvalMode %s → permission_mode: sandbox (omp runs with --approval-mode write; with nobody to ask, exec-tier calls such as bash are refused unless your omp tools.approval policy allows them)", in.Settings.ApprovalMode)
	default:
		plan.ApprovalLine = fmt.Sprintf("tools.approvalMode %q is not an omp mode → permission_mode left unset", in.Settings.ApprovalMode)
	}

	agentsDir := filepath.Join(projectRoot, ".itervox", "agents")
	sameInstr := func(instr func(name string) string) func(string) bool {
		return func(cand string) bool {
			return fileHolds(filepath.Join(agentsDir, cand, "INSTRUCTIONS.md"), instr(cand))
		}
	}

	// One profile per omp agent.
	for _, a := range in.Agents {
		from := displayOmpPath(a.Path, projectRoot)
		base := ompItervoxName(a.Name)
		if base == "" {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s: name %q has no usable characters, skipped", from, a.Name))
			continue
		}
		body := redact(from, a.Body)
		instr := func(name string) string { return ompInstructions(name, body, from) }
		name, already := claimName(base, taken, sameInstr(instr))
		// Files from an interrupted import are reused; only a profile
		// WORKFLOW.md already declares counts as imported.
		already = already && st.WorkflowProfiles[name]
		p := ompPlanProfile{Name: name, OmpName: a.Name, From: from, ownModel: a.Model != "", Existing: already}
		switch {
		case already:
			p.Notes = append(p.Notes, "already imported; left as it is")
		case name != base:
			p.Notes = append(p.Notes, fmt.Sprintf("%q is taken; imported as %q", base, name))
		}
		if a.Model != "" {
			model, note := resolveOmpModel(a.Model, roles)
			p.Model = model
			if note != "" {
				p.Notes = append(p.Notes, note)
			}
		}
		if len(a.Unmapped) > 0 {
			p.Notes = append(p.Notes, "not imported (omp-only): "+strings.Join(a.Unmapped, ", "))
		}
		p.Soul = ompSoul(name, redact(from, a.Description), from)
		p.Instr = instr(name)
		plan.Profiles = append(plan.Profiles, p)
	}
	findImported := func(ompNames ...string) int {
		return slices.IndexFunc(plan.Profiles, func(p ompPlanProfile) bool {
			return slices.Contains(ompNames, strings.ToLower(p.OmpName))
		})
	}

	// The omp model a run with no profile gets (task role, else default
	// role): the default agent's, or with --keep-default the omp-worker's.
	workerRole := ""
	for _, r := range []string{"task", "default"} {
		if roles[r] != "" {
			workerRole = r
			break
		}
	}
	workerModel, workerNote := "", ""
	if workerRole != "" {
		workerModel, workerNote = resolveOmpModel("@"+workerRole, roles)
	}
	roleTarget := "the default agent"
	if keepDefault {
		workerInstr := func(name string) string {
			return strings.Replace(initInstructionsContent("implementer", config.BackendOMP), "# implementer INSTRUCTIONS", "# "+name+" INSTRUCTIONS", 1)
		}
		workerName, workerExists := claimName(ompWorkerProfileName, taken, sameInstr(workerInstr))
		workerExists = workerExists && st.WorkflowProfiles[workerName]
		worker := ompPlanProfile{Name: workerName, From: "generated", Existing: workerExists, Model: workerModel}
		worker.Soul = strings.Replace(initSoulContent("implementer"), "# implementer SOUL", "# "+worker.Name+" SOUL", 1)
		worker.Instr = workerInstr(worker.Name)
		switch {
		case workerExists:
			worker.Notes = append(worker.Notes, "already imported; left as it is")
		case worker.Name != ompWorkerProfileName:
			worker.Notes = append(worker.Notes, fmt.Sprintf("%q is taken; added as %q", ompWorkerProfileName, worker.Name))
		}
		if workerNote != "" {
			worker.Notes = append(worker.Notes, workerNote)
		}
		plan.Profiles = append(plan.Profiles, worker)
		roleTarget = worker.Name
	}
	plan.Default = ompDefaultAgentPlan{
		Keep:          keepDefault,
		Already:       !keepDefault && defaultAgentIsOmp(st),
		Old:           describeDefaultAgent(st.DefaultCommand, st.DefaultBackend, st.DefaultCommandSet, st.DefaultBackendSet),
		OldCommand:    st.DefaultCommand,
		OldBackend:    st.DefaultBackend,
		OldCommandSet: st.DefaultCommandSet,
		OldBackendSet: st.DefaultBackendSet,
		FromWorkflow:  st.WorkflowDefaultKeys,

		OldPermissionMode:    st.DefaultPermissionMode,
		OldPermissionModeSet: st.DefaultPermissionModeSet,
	}
	if plan.Default.Changes() {
		plan.Default.Command = ompPlanProfile{Model: workerModel}.Command()
		if workerNote != "" {
			plan.Default.Notes = append(plan.Default.Notes, workerNote)
		}
		// The default agent runs omp in omp's approval mode, as the
		// imported profiles do: agent.permission_mode is the default for
		// runs without a profile (and profiles that set none).
		if plan.PermissionMode != "" {
			plan.Default.PermissionMode = plan.PermissionMode
			if st.WorkflowPermissionMode {
				plan.Default.FromWorkflow = append(slices.Clone(plan.Default.FromWorkflow), "agent.permission_mode")
			}
			plan.Pins = ompPermissionPins(st, plan.PermissionMode)
		}
	}

	addRole := func(role, target string) {
		plan.Roles = append(plan.Roles, ompRoleLine{Role: role, Value: roles[role], Target: target})
	}
	modelOf := func(role string) string {
		m, _ := resolveOmpModel("@"+role, roles)
		return m
	}
	workerTarget := roleTarget + " (--model " + workerModel + ")"
	if plan.Default.Already {
		workerTarget = "not used: the default agent already runs omp (left as it is)"
	}
	if roles["default"] != "" {
		switch {
		case workerRole == "default":
			addRole("default", workerTarget)
		case plan.Default.Already:
			addRole("default", workerTarget)
		default:
			addRole("default", "not used: the task role sets "+roleTarget)
		}
	}
	if roles["task"] != "" {
		addRole("task", workerTarget)
	}
	if roles["plan"] != "" {
		switch i := findImported("plan", "planner"); {
		case i < 0:
			addRole("plan", "not mapped: no planner profile is imported")
		case plan.Profiles[i].ownModel:
			addRole("plan", "not mapped: "+plan.Profiles[i].Name+" sets its own model")
		default:
			plan.Profiles[i].Model = modelOf("plan")
			addRole("plan", plan.Profiles[i].Name+" (--model "+plan.Profiles[i].Model+")")
		}
	}
	reviewer := findImported("reviewer")
	if roles["advisor"] != "" {
		switch {
		case reviewer >= 0 && plan.Profiles[reviewer].ownModel:
			addRole("advisor", "not mapped: "+plan.Profiles[reviewer].Name+" sets its own model")
		case reviewer >= 0:
			plan.Profiles[reviewer].Model = modelOf("advisor")
			addRole("advisor", plan.Profiles[reviewer].Name+" (--model "+plan.Profiles[reviewer].Model+")")
		case st.Profiles["reviewer"]:
			addRole("advisor", "not mapped: the project already has a reviewer profile (left unchanged; add --model "+modelOf("advisor")+" to an omp reviewer yourself)")
		default:
			name, _ := claimName("reviewer", taken, nil)
			rv := ompPlanProfile{Name: name, From: "generated", Model: modelOf("advisor")}
			rv.Soul = initSoulContent("reviewer")
			rv.Instr = initInstructionsContent("reviewer", config.BackendOMP)
			plan.Profiles = append(plan.Profiles, rv)
			reviewer = len(plan.Profiles) - 1
			addRole("advisor", rv.Name+" (new omp reviewer, --model "+rv.Model+")")
		}
	}
	if reviewer >= 0 && strings.TrimSpace(st.ReviewerProfile) == "" {
		plan.SetReviewerProfile = plan.Profiles[reviewer].Name
	}
	if roles["smol"] != "" {
		addRole("smol", "not mapped yet: it fits cheap jobs (a triage or input-responder profile, the dependency analyzer)")
	}
	var others []string
	for r := range roles {
		switch r {
		case "default", "task", "plan", "advisor", "smol":
		default:
			others = append(others, r)
		}
	}
	sort.Strings(others)
	for _, r := range others {
		addRole(r, "not mapped (omp resolves it when a command names @"+r+")")
	}
	for i := range plan.Profiles {
		if plan.PermissionMode != "" {
			plan.Profiles[i].Notes = append(plan.Profiles[i].Notes, "permission_mode: "+plan.PermissionMode)
		}
	}

	// Commands → playbooks.
	ptaken := map[string]bool{playbook.None: true}
	for n := range st.Playbooks {
		ptaken[n] = true
	}
	for _, c := range in.Commands {
		from := displayOmpPath(c.Path, projectRoot)
		base := ompItervoxName(c.Name)
		if base == "" || !playbook.ValidName(base) {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s: name %q cannot name a playbook, skipped", from, c.Name))
			continue
		}
		body := redact(from, c.Body)
		hasArgs := ompArgsRe.MatchString(body)
		if hasArgs {
			body = "<!-- Imported from omp: $ARGUMENTS / $1 are omp's slash-command arguments. Itervox fills nothing in; read them as \"the issue\". -->\n" + body
		}
		desc := redact(from, c.Description)
		name, already := claimName(base, ptaken, func(cand string) bool {
			content, err := ompPlaybookContent(desc, cand, body)
			return err == nil && fileHolds(filepath.Join(st.PlaybooksDir, cand+".md"), content)
		})
		if already {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s: already imported as playbook %s; left as it is", from, name))
			continue
		}
		pb := ompPlanPlaybook{Name: name, From: from}
		if name != base {
			pb.Note = fmt.Sprintf("%q is taken; imported as %q", base, name)
		}
		if hasArgs {
			pb.Note = strings.TrimSpace(pb.Note + " argument placeholders ($ARGUMENTS, $1, …) kept with a note")
		}
		content, err := ompPlaybookContent(desc, name, body)
		if err == nil {
			_, err = playbook.Parse(name, []byte(content))
		}
		switch {
		case err != nil:
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s: skipped (%v)", from, err))
			delete(ptaken, name)
			continue
		case len(content) > playbook.MaxFileBytes:
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s: skipped, larger than a playbook may be (%d bytes)", from, playbook.MaxFileBytes))
			delete(ptaken, name)
			continue
		}
		pb.Content = content
		plan.Playbooks = append(plan.Playbooks, pb)
	}

	// Restricted folders → guardrails.lanes.human.
	plan.LaneBase = st.HumanLane
	for _, f := range in.Settings.RestrictedFolders {
		glob, note := restrictedFolderGlob(f, projectRoot, home)
		if note != "" {
			plan.LaneNotes = append(plan.LaneNotes, note)
		}
		if glob != "" && !slices.Contains(st.HumanLane, glob) && !slices.Contains(plan.LaneAdd, glob) {
			plan.LaneAdd = append(plan.LaneAdd, glob)
		}
	}
	if len(plan.LaneAdd) > 0 {
		if err := config.ValidateGuardrailLanes(config.GuardrailLanesConfig{Human: plan.LaneAdd}); err != nil {
			plan.LaneNotes = append(plan.LaneNotes, fmt.Sprintf("not added: %v", err))
			plan.LaneAdd = nil
		}
	}
	if len(plan.LaneAdd) > 0 && st.HumanLaneLocal != "" {
		plan.LaneNotes = append(plan.LaneNotes, fmt.Sprintf("not added: %s sets guardrails.lanes.human, which wins over the project's list; add %s there to hold them for a person", st.HumanLaneLocal, strings.Join(plan.LaneAdd, ", ")))
		plan.LaneAdd = nil
	}
	if len(plan.LaneAdd) > 0 && st.GuardrailsOff {
		plan.LaneNotes = append(plan.LaneNotes, "guardrails.enabled is false: the lanes apply once guardrails are on")
	}
	return plan
}

// ompPermissionPins are the existing profiles a new agent.permission_mode
// (newDefault) would change: each resolves to the default (it sets no
// permission_mode, or one config.ResolvePermissionMode ignores), so it is
// pinned to the mode it resolves to before the import. None when the
// effective default does not change.
func ompPermissionPins(st ompTargetState, newDefault string) []ompPermissionPin {
	var pins []ompPermissionPin
	for name, mode := range st.ProfileModes {
		oldMode := config.ResolvePermissionMode(mode, st.DefaultPermissionMode)
		if config.ResolvePermissionMode(mode, newDefault) != oldMode {
			pins = append(pins, ompPermissionPin{Name: name, Mode: oldMode, Was: strings.TrimSpace(mode)})
		}
	}
	sort.Slice(pins, func(i, j int) bool { return pins[i].Name < pins[j].Name })
	return pins
}

// windowsAbsRe matches a Windows drive path, which omp accepts on Windows.
var windowsAbsRe = regexp.MustCompile(`^[A-Za-z]:[/\\]`)

// restrictedFolderGlob turns an omp restricted folder into a repo-relative
// lane glob: `~` expanded, a relative entry resolved against the project
// (omp resolves it against the session cwd), symlinks resolved when the
// path exists. A folder outside the repository gives "" and a note.
func restrictedFolderGlob(folder, projectRoot, home string) (glob, note string) {
	p := folder
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home == "" {
			return "", fmt.Sprintf("restricted folder %q skipped: no home directory to expand ~", folder)
		}
		p = filepath.Join(home, p[1:])
	}
	if windowsAbsRe.MatchString(p) && !filepath.IsAbs(p) {
		return "", fmt.Sprintf("restricted folder %q skipped: outside the repository", folder)
	}
	// Both sides absolute and symlink-resolved before filepath.Rel: a
	// relative projectRoot (the default --output is "WORKFLOW.md") or a
	// symlinked one (macOS /var → /private/var) must not make an inside
	// folder look outside.
	root := projectRoot
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	root = resolveExistingPrefix(root)
	p = resolveExistingPrefix(filepath.Clean(p))
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Sprintf("restricted folder %q skipped: outside the repository (lanes cover repository paths only)", folder)
	}
	if rel == "." {
		return "**", fmt.Sprintf("restricted folder %q is the whole repository: every push will wait for a human", folder)
	}
	return filepath.ToSlash(rel) + "/**", ""
}

// resolveExistingPrefix resolves symlinks in the longest existing ancestor
// of p and appends the rest unchanged, so a folder that does not exist yet
// resolves the same way as its existing parents.
func resolveExistingPrefix(p string) string {
	rest := ""
	for dir := p; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// displayOmpPath shows path relative to the project when it is inside it.
func displayOmpPath(path, projectRoot string) string {
	if rel, err := filepath.Rel(projectRoot, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return path
}

// ompSoul is the short SOUL.md of an imported omp agent.
func ompSoul(name, description, from string) string {
	return fmt.Sprintf(`# %s SOUL

## Identity
You are %s, an agent imported from Oh My Pi (omp) (%s).

## Purpose
%s
`, name, name, from, description)
}

// ompInstructions is the INSTRUCTIONS.md of an imported omp agent: its body
// as written, then itervox's handoff protocol.
func ompInstructions(name, body, from string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- Imported from %s by `itervox init --from-omp`. -->\n# %s INSTRUCTIONS\n\n", from, name)
	if body != "" {
		b.WriteString(body)
		b.WriteString("\n\n")
	}
	b.WriteString(handoffProtocolSection)
	return b.String()
}

// ompPlaybookContent renders a playbook file: description and keywords
// (the words of the name) as YAML frontmatter, then the body.
func ompPlaybookContent(description, name, body string) (string, error) {
	var keywords []string
	for w := range strings.FieldsFuncSeq(name, func(r rune) bool { return r == '-' || r == '_' }) {
		if len(w) > 1 && !slices.Contains(keywords, w) {
			keywords = append(keywords, w)
		}
	}
	front, err := yaml.Marshal(struct {
		Description string   `yaml:"description"`
		Keywords    []string `yaml:"keywords,flow"`
	}{description, keywords})
	if err != nil {
		return "", err
	}
	return "---\n" + string(front) + "---\n" + body + "\n", nil
}
