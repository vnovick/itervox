package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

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
			ID: answerID(e), Identifier: e.Identifier, Question: e.Question, Answer: e.Answer,
			AnsweredBy: answeredBy(e), AnsweredAt: e.At,
		})
	}
	return out, nil
}

// answerID names an answer for read-work (answer:<id>): stable while the
// entry is in the log, since entries are only appended or pruned.
func answerID(e answers.Entry) string {
	sum := sha256.Sum256([]byte(e.At.UTC().Format(time.RFC3339Nano) + "\x00" + e.Identifier + "\x00" + e.Answer))
	return hex.EncodeToString(sum[:6])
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
