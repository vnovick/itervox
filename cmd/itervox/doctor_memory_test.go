package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/vnovick/itervox/internal/config"
)

// TestDoctorReportsUnsetEmbeddingsKey: itervox doctor prints the warning
// for a hybrid-search embeddings api_key naming an unset variable, and
// nothing when the key resolved.
func TestDoctorReportsUnsetEmbeddingsKey(t *testing.T) {
	mc := config.MemoryConfig{Enabled: true, Search: config.MemorySearchHybrid, Embeddings: config.MemoryEmbeddingsConfig{
		Endpoint: "http://127.0.0.1:1/v1/embeddings", APIKeyUnsetVar: "EMBED_KEY",
	}}
	out := renderDoctorReport(DoctorReport{Workflow: "WORKFLOW.md", MemoryEmbeddingsWarning: mc.EmbeddingsKeyWarning()})
	assert.Contains(t, out, "WARNING: memory.embeddings.api_key names $EMBED_KEY, which is not set")

	mc.Embeddings.APIKeyUnsetVar = ""
	out = renderDoctorReport(DoctorReport{Workflow: "WORKFLOW.md", MemoryEmbeddingsWarning: mc.EmbeddingsKeyWarning()})
	assert.NotContains(t, out, "memory.embeddings.api_key")
}
