package main

import (
	"cmp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/related"
)

// relatedAnswers is related work's answers source over the answers log
// (docs/design/manager.md §3.2): the questions people answered on other
// issues whose question and answer share words with this issue, best
// first, one per issue. An agent's answer is no precedent and is left out.
// Answered runs at dispatch on the event loop, so it reads only the log's
// in-memory copy (answers.Log.Recent, filled at startup and on each
// answer) and scores at most the newest relatedAnswersScanned answers.
type relatedAnswers struct {
	log func() *answers.Log
}

const (
	relatedAnswersScanned = 300
	relatedAnswersMax     = 5
	relatedQuestionBytes  = 200
)

// Answered implements related.AnswerSource.
func (a relatedAnswers) Answered(q related.Query) []related.Answer {
	if a.log == nil {
		return nil
	}
	query := strings.TrimSpace(q.Title + "\n" + q.Description)
	entries := a.log().Recent()
	if query == "" || len(entries) == 0 {
		return nil
	}
	cands := make([]answers.Entry, 0, min(len(entries), relatedAnswersScanned))
	for i := len(entries) - 1; i >= 0 && len(cands) < relatedAnswersScanned; i-- {
		if e := entries[i]; e.Via != answers.ViaAgent && e.Identifier != q.Identifier && e.Identifier != "" {
			cands = append(cands, e)
		}
	}
	docs := make([][]memory.WeightedText, len(cands))
	for i, e := range cands {
		docs[i] = []memory.WeightedText{{Text: e.Question, Weight: 2}, {Text: e.Answer, Weight: 1}}
	}
	scores := memory.ScoreTexts(query, docs)
	best := map[string]related.Answer{}
	for i, e := range cands {
		if scores[i] <= 0 {
			continue
		}
		if cur, ok := best[e.Identifier]; ok && cur.Score >= scores[i] {
			continue
		}
		best[e.Identifier] = related.Answer{Identifier: e.Identifier, Question: questionLine(e.Question), Score: scores[i], At: e.At}
	}
	out := make([]related.Answer, 0, len(best))
	for _, ans := range best {
		out = append(out, ans)
	}
	slices.SortFunc(out, func(x, y related.Answer) int {
		return cmp.Or(cmp.Compare(y.Score, x.Score), y.At.Compare(x.At), cmp.Compare(x.Identifier, y.Identifier))
	})
	return out[:min(len(out), relatedAnswersMax)]
}

// questionLine is a logged question's first non-empty line, bounded (the
// log already redacted it).
func questionLine(q string) string {
	for line := range strings.SplitSeq(q, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			if len(line) > relatedQuestionBytes {
				line = strings.ToValidUTF8(line[:relatedQuestionBytes], "") + "…"
			}
			return line
		}
	}
	return ""
}
