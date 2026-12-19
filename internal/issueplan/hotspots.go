package issueplan

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vnovick/itervox/internal/logging"
)

// Failure hotspots before a run: the files and directories where earlier
// agent runs went wrong (#201, GET /api/v1/repo/hotspots) that a plan's
// steps will touch. The rows come from the hotspot job's latest result and
// are used as they are: a match is a fact about that row (its counts and
// its issues), never a forecast for the run the plan starts.

// HotspotRow is one failure-hotspot row: a file, or a directory (its path
// ends in "/"), the number of agent runs that went wrong on it per signal,
// and the issues of those runs.
type HotspotRow struct {
	Path           string `json:"path"`
	Failed         int    `json:"failed"`
	Stalled        int    `json:"stalled"`
	ChangeRequests int    `json:"changeRequests"`
	InputRequests  int    `json:"inputRequests"`
	Reverted       int    `json:"reverted"`
	// Total is the sum of the counts (a run with two signals counts twice).
	Total int `json:"total"`
	// Issues are the identifiers of the runs involved.
	Issues []string `json:"issues"`
}

// HotspotMatch is a hotspot row that some of a step's files fall on: the
// file's own row, or the directory row it is under.
type HotspotMatch struct {
	HotspotRow
	// Files are the step's files on this row, in the step's order.
	Files []string `json:"files"`
}

// MatchHotspots returns each step's hotspot matches, keyed by step ID. A
// step's file matches its own row (in files, or in dirs when the file is a
// directory), else the closest row in dirs above it, so a file never
// matches two rows. Matches list file rows first, then directory rows, each
// in the order given (most problems first). Steps that match nothing are
// left out; nil when nothing matches. The rows are never changed.
func MatchHotspots(steps []Step, files, dirs []HotspotRow) map[string][]HotspotMatch {
	if len(files) == 0 && len(dirs) == 0 {
		return nil
	}
	fileRank, dirRank := rowRanks(files), rowRanks(dirs)
	var out map[string][]HotspotMatch
	for _, s := range steps {
		var ms []HotspotMatch
		seen := map[string]int{} // row path → index in ms
		for _, f := range s.Files {
			row, ok := matchRow(f, files, fileRank, dirs, dirRank)
			if !ok {
				continue
			}
			if i, dup := seen[row.Path]; dup {
				ms[i].Files = append(ms[i].Files, f)
				continue
			}
			seen[row.Path] = len(ms)
			row.Issues = slices.Clone(row.Issues)
			ms = append(ms, HotspotMatch{HotspotRow: row, Files: []string{f}})
		}
		if len(ms) == 0 {
			continue
		}
		slices.SortStableFunc(ms, func(a, b HotspotMatch) int {
			ad, bd := strings.HasSuffix(a.Path, "/"), strings.HasSuffix(b.Path, "/")
			if ad != bd {
				if ad {
					return 1
				}
				return -1
			}
			if ad {
				return cmp.Compare(dirRank[a.Path], dirRank[b.Path])
			}
			return cmp.Compare(fileRank[a.Path], fileRank[b.Path])
		})
		if out == nil {
			out = map[string][]HotspotMatch{}
		}
		out[s.ID] = ms
	}
	return out
}

// rowRanks maps each row's path to its position (the first one wins).
func rowRanks(rows []HotspotRow) map[string]int {
	ranks := make(map[string]int, len(rows))
	for i, r := range rows {
		if _, dup := ranks[r.Path]; !dup && r.Path != "" {
			ranks[r.Path] = i
		}
	}
	return ranks
}

// matchRow is the row a step's file falls on: its own row, else the
// closest directory row above it.
func matchRow(f string, files []HotspotRow, fileRank map[string]int, dirs []HotspotRow, dirRank map[string]int) (HotspotRow, bool) {
	if f == "" {
		return HotspotRow{}, false
	}
	if strings.HasSuffix(f, "/") {
		if i, ok := dirRank[f]; ok {
			return dirs[i], true
		}
	} else {
		if i, ok := fileRank[f]; ok {
			return files[i], true
		}
		// A step may name a directory without its trailing slash.
		if i, ok := dirRank[f+"/"]; ok {
			return dirs[i], true
		}
	}
	for d := path.Dir(strings.TrimSuffix(f, "/")); d != "." && d != "/"; d = path.Dir(d) {
		if i, ok := dirRank[d+"/"]; ok {
			return dirs[i], true
		}
	}
	return HotspotRow{}, false
}

// Bounds of a step's hotspot note in the handoff.
const (
	maxNotePaths    = 3
	maxNoteIssues   = 5
	maxNoteIssueLen = 64
)

// writeHotspotNote writes a step's failure hotspots under the step in the
// handoff: each row's path, its counts and its issues, at most
// maxNotePaths rows. A step without matches gets nothing.
func writeHotspotNote(b *strings.Builder, ms []HotspotMatch) {
	if len(ms) == 0 {
		return
	}
	b.WriteString("   Earlier agent runs went wrong here. Before you change these files, look at what went wrong in those runs' issues:\n")
	for _, m := range ms[:min(len(ms), maxNotePaths)] {
		line := "   - `" + noteText(m.Path, maxPathBytes) + "`"
		if c := hotspotCounts(m.HotspotRow); c != "" {
			line += ": " + c
		}
		if ids := noteIssues(m.Issues); ids != "" {
			line += " (" + ids + ")"
		}
		b.WriteString(line + "\n")
	}
	if more := len(ms) - maxNotePaths; more > 0 {
		fmt.Fprintf(b, "   - and %d more\n", more)
	}
}

// hotspotCounts is a row's non-zero counts with the dashboard's labels, in
// its order: "2 failed, 1 PR reverted".
func hotspotCounts(r HotspotRow) string {
	var parts []string
	for _, c := range []struct {
		n     int
		label string
	}{
		{r.Failed, "failed"}, {r.Stalled, "stalled"}, {r.ChangeRequests, "change requested"},
		{r.InputRequests, "input requested"}, {r.Reverted, "PR reverted"},
	} {
		if c.n > 0 {
			parts = append(parts, strconv.Itoa(c.n)+" "+c.label)
		}
	}
	return strings.Join(parts, ", ")
}

// noteIssues lists at most maxNoteIssues identifiers, then how many more.
func noteIssues(ids []string) string {
	var out []string
	for _, id := range ids {
		if id = noteText(id, maxNoteIssueLen); id != "" {
			out = append(out, id)
		}
	}
	if len(out) <= maxNoteIssues {
		return strings.Join(out, ", ")
	}
	return strings.Join(out[:maxNoteIssues], ", ") + " and " + strconv.Itoa(len(out)-maxNoteIssues) + " more"
}

// noteText is s fit for one Markdown line inside backticks: control
// characters become spaces, backticks quotes, secrets are redacted and it
// is cut to limit bytes.
func noteText(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '`':
			return '\''
		case r < ' ' || r == 0x7f:
			return ' '
		}
		return r
	}, s)
	return Cut(strings.TrimSpace(logging.RedactString(s)), limit)
}
