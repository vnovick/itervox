package main

import (
	"context"

	"github.com/vnovick/itervox/internal/answers"
)

// logAnswers is research's answers source over the answers log
// (internal/answers, docs/design/manager.md §4.2): the questions people
// answered, newest first. An agent's answer is left out: research offers
// precedent ("this was answered on DEMO-9"), and only a person's answer is
// one. No log (no log directory) is no answers.
type logAnswers struct {
	log func() *answers.Log
}

// Answers implements answersSource.
func (a logAnswers) Answers(context.Context) ([]researchAnswer, error) {
	var l *answers.Log
	if a.log != nil {
		l = a.log()
	}
	entries, err := l.Read()
	if err != nil {
		return nil, err
	}
	out := make([]researchAnswer, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Via == answers.ViaAgent {
			continue
		}
		out = append(out, researchAnswer{
			ID: answers.EntryID(e), Identifier: e.Identifier, Question: e.Question, Answer: e.Answer,
			AnsweredBy: answeredBy(e), AnsweredAt: e.At,
		})
	}
	return out, nil
}

// answeredBy says who answered and how, and what became of a draft.
func answeredBy(e answers.Entry) string {
	by := "a person"
	if e.Via != "" {
		by += " (" + e.Via + ")"
	}
	switch e.Draft {
	case answers.DraftAsIs:
		by += ", sending the drafted answer as it was"
	case answers.DraftEdited:
		by += ", editing the drafted answer"
	case answers.DraftOwn:
		by += ", in their own words over a drafted answer"
	}
	return by
}
