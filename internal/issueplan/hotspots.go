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
// file's own row, or its folder's row.
type HotspotMatch struct {
	HotspotRow
	// Files are the step's files on this row, in the step's order.
	Files []string `json:"files"`
}

// MatchHotspots returns each step's hotspot matches, keyed by step ID. A
// step's file matches its own row in files, else its folder's row in dirs,
// never a folder further up: the directory rows hold every folder above a
// changed file, so walking up would reach broad rows such as internal/. An
// entry that names a directory matches only that directory's row. A file
// never matches two rows. Matches list file rows first, then directory
// rows, each in the order given (most problems first). Steps that match
// nothing are left out; nil when nothing matches. The rows are never
// changed.
func MatchHotspots(steps []Step, files, dirs []HotspotRow) map[string][]HotspotMatch {
	if len(files) == 0 && len(dirs) == 0 {
		return nil
	}
	fileRank, dirRank := rowRanks(files), rowRanks(dirs)
	var out map[string][]HotspotMatch
	for _, s := range steps {
		var refs []rowRef
		byRef := map[rowRef]*HotspotMatch{}
		for _, f := range s.Files {
			ref, ok := matchRow(f, fileRank, dirRank)
			if !ok {
				continue
			}
			if m := byRef[ref]; m != nil {
				m.Files = append(m.Files, f)
				continue
			}
			rows := files
			if ref.dir {
				rows = dirs
			}
			m := &HotspotMatch{HotspotRow: rows[ref.rank], Files: []string{f}}
			m.Issues = slices.Clone(m.Issues)
			byRef[ref] = m
			refs = append(refs, ref)
		}
		if len(refs) == 0 {
			continue
		}
		slices.SortFunc(refs, func(a, b rowRef) int {
			if a.dir != b.dir {
				if a.dir {
					return 1
				}
				return -1
			}
			return cmp.Compare(a.rank, b.rank)
		})
		ms := make([]HotspotMatch, len(refs))
		for i, ref := range refs {
			ms[i] = *byRef[ref]
		}
		if out == nil {
			out = map[string][]HotspotMatch{}
		}
		out[s.ID] = ms
	}
	return out
}

// rowRef names a hotspot row: a directory row or a file row, and its
// position in its list.
type rowRef struct {
	dir  bool
	rank int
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

// matchRow is the row a step's file falls on: its own row, else its
// folder's row, never a folder further up. An entry ending in "/" names a
// directory and matches only that directory's row.
func matchRow(f string, fileRank, dirRank map[string]int) (rowRef, bool) {
	if f == "" {
		return rowRef{}, false
	}
	if strings.HasSuffix(f, "/") {
		if i, ok := dirRank[f]; ok {
			return rowRef{dir: true, rank: i}, true
		}
		return rowRef{}, false
	}
	if i, ok := fileRank[f]; ok {
		return rowRef{rank: i}, true
	}
	// A step may name a directory without its trailing slash.
	if i, ok := dirRank[f+"/"]; ok {
		return rowRef{dir: true, rank: i}, true
	}
	if d := path.Dir(f); d != "." && d != "/" {
		if i, ok := dirRank[d+"/"]; ok {
			return rowRef{dir: true, rank: i}, true
		}
	}
	return rowRef{}, false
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
