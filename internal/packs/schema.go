package packs

import (
	"bytes"
	"encoding/json"
)

// Schema returns the JSON Schema of itervox-pack.jsonc, generated from
// manifestShape, the definition the parser checks manifests against.
func Schema() map[string]any {
	s := manifestShape.jsonSchema()
	s["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	s["$id"] = SchemaURL
	s["title"] = "Itervox pack manifest"
	s["description"] = "itervox-pack.jsonc: a pack's manifest (docs/design/packs.md). JSONC: comments and trailing commas are allowed. Paths are relative to the pack and stay inside it; secrets are $VAR references only; profiles reference SOUL.md and INSTRUCTIONS.md files, never inline prompts. Generated from the Itervox pack parser; do not edit by hand."
	return s
}

// SchemaJSON is Schema as indented JSON with a trailing newline, the bytes
// published at site/public/schema/pack.schema.json.
func SchemaJSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(Schema()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
