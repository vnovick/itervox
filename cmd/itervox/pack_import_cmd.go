package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/packs"
)

// packImport runs `itervox pack import` (docs/design/packs.md §9): convert a
// Claude Code plugin, Codex skills, Cursor rules or an OpenCode tree into a
// pack directory, print what was imported and dropped, and validate it.
// --dry-run validates in a temporary directory and writes nothing at --out.
func packImport(src, outDir string, opts packs.ImportOptions, dryRun bool, out, errOut io.Writer) int {
	if outDir == "" && !dryRun {
		_, _ = fmt.Fprintln(errOut, "itervox pack import: --out DIR is required (or --dry-run)")
		return 2
	}
	r, err := packs.Import(src, opts)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack import: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprint(out, renderImportReport(r))
	if dryRun {
		if err := r.Check(opts.DaemonVersion); err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox pack import: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(out, "\nDry run: %s@%s validates; nothing was written.\n", r.Name, r.Version)
		return 0
	}
	if _, err := r.WriteTo(outDir, opts.DaemonVersion); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack import: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(out, "\nWrote %s@%s to %s. Review it (the envelope is conservative on purpose), then:\n  itervox pack validate %s\n  itervox pack install %s\n",
		r.Name, r.Version, outDir, outDir, outDir)
	return 0
}

// renderImportReport is the import's report: the formats found, the files
// written, and what was imported, dropped or noted.
func renderImportReport(r *packs.Imported) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Imported %s@%s from: %s\n", r.Name, r.Version, strings.Join(r.Sources, ", "))
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s:\n", title)
		for _, l := range lines {
			fmt.Fprintf(&b, "  - %s\n", l)
		}
	}
	section("Imported", r.Imported)
	section("Dropped (not in the pack)", r.Dropped)
	section("Review", r.Notes)
	files := make([]string, 0, len(r.Files))
	for f := range r.Files {
		files = append(files, f)
	}
	slices.Sort(files)
	section("Files", files)
	return b.String()
}

// packUpdate runs `itervox pack update NAME`: re-install a newer version of
// an installed pack from the source its newest version was installed from,
// within the range the project enables it with. The old version stays
// installed (the range picks the newest); the lock is rewritten atomically.
func packUpdate(workflow, name string, yes bool, in io.Reader, out, errOut io.Writer) int {
	name, _, err := packs.SplitRef(name)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack update: %v\n", err)
		return 2
	}
	// Fail closed: without the packs entries the range guard cannot run,
	// and an update could move the project past the range it enables.
	entries, _, err := config.ReadPackEntries(workflow)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack update: cannot read the range %s is enabled with, so nothing was updated: %v\n", name, err)
		return 1
	}
	enabled := ""
	for _, e := range entries {
		if e.Name == name {
			enabled = e.Version
		}
	}
	s, from, err := packs.PrepareUpdate(workflow, name, enabled, packs.DaemonVersion())
	switch {
	case errors.Is(err, packs.ErrUpToDate):
		_, _ = fmt.Fprintf(out, "%s is up to date (%v).\n", name, strings.TrimPrefix(err.Error(), packs.ErrUpToDate.Error()+": "))
		return 0
	case err != nil:
		_, _ = fmt.Fprintf(errOut, "itervox pack update: %v\n", err)
		return 1
	}
	defer s.Cleanup()
	_, _ = fmt.Fprintf(out, "Update %s %s → %s (from %s)\n\n", name, from, s.Pack.Manifest.Version, s.Source)
	if code, ok := confirmPackInstall("update", workflow, s, yes, in, out, errOut); !ok {
		return code
	}
	e, err := s.Commit(workflow)
	if err != nil && !errors.Is(err, packs.ErrAlreadyInstalled) {
		_, _ = fmt.Fprintf(errOut, "itervox pack update: %v\n", err)
		return 1
	}
	msg := "the enabled range picks it on the next reload"
	if enabled == "" {
		msg = "enable it with `itervox pack enable " + name + "`"
	}
	_, _ = fmt.Fprintf(out, "Installed %s@%s (%s); %s. %s@%s stays installed: `itervox pack remove %s@%s` drops it.\n",
		e.Name, e.Version, e.Hash, msg, name, from, name, from)
	return 0
}
