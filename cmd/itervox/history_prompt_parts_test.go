package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/orchestrator"
)

// TestHistoryPromptPartsCarriesEveryComponent: every per-component digest
// a run records (#186, including the packs §5.2 skills part) reaches the
// history API under the same JSON key.
func TestHistoryPromptPartsCarriesEveryComponent(t *testing.T) {
	var p orchestrator.PromptParts
	v := reflect.ValueOf(&p).Elem()
	for i := range v.NumField() {
		v.Field(i).SetString("d-" + v.Type().Field(i).Name)
	}
	want, err := json.Marshal(p)
	require.NoError(t, err)
	got, err := json.Marshal(historyPromptParts(p))
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
	assert.Contains(t, string(got), `"skills":"d-Skills"`)
}
