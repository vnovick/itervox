package packs

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

// TestPackSchemaPublishedFileIsCurrent: site/public/schema/pack.schema.json
// is what Schema generates now. Regenerate with `make settings-schema`.
func TestPackSchemaPublishedFileIsCurrent(t *testing.T) {
	published, err := os.ReadFile(filepath.Join("..", "..", "site", "public", "schema", "pack.schema.json"))
	require.NoError(t, err, "run `make settings-schema`")
	want, err := SchemaJSON()
	require.NoError(t, err)
	assert.Equal(t, string(want), string(published), "site/public/schema/pack.schema.json is stale: run `make settings-schema`")
}

// TestPackSchemaMatchesManifestStruct: every key the shape (parser and
// schema) accepts is a field of the Go manifest types and every field is a
// key the shape accepts, recursively — the completeness proof that a
// manifest field is parsed, validated and published, or none of them.
func TestPackSchemaMatchesManifestStruct(t *testing.T) {
	compareShape(t, "", manifestShape, reflect.TypeOf(Manifest{}))
}

func compareShape(t *testing.T, at string, s *shape, typ reflect.Type) {
	t.Helper()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch s.typ {
	case "object":
		require.Equal(t, reflect.Struct, typ.Kind(), at)
		fields := map[string]reflect.Type{}
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields[name] = f.Type
		}
		var shapeKeys []string
		for k := range s.props {
			if k == "$schema" {
				continue // editor support only
			}
			shapeKeys = append(shapeKeys, k)
		}
		slices.Sort(shapeKeys)
		assert.Equal(t, sortedKeys(fields), shapeKeys, "keys at %q", at)
		for _, k := range shapeKeys {
			if ft, ok := fields[k]; ok {
				compareShape(t, joinAt(at, k), s.props[k], ft)
			}
		}
	case "map":
		require.Equal(t, reflect.Map, typ.Kind(), at)
		compareShape(t, at+".*", s.values, typ.Elem())
	case "array":
		require.Equal(t, reflect.Slice, typ.Kind(), at)
		compareShape(t, at+"[]", s.items, typ.Elem())
	case "string":
		assert.Equal(t, reflect.String, typ.Kind(), at)
	case "integer":
		assert.Equal(t, reflect.Int, typ.Kind(), at)
	case "boolean":
		assert.Equal(t, reflect.Bool, typ.Kind(), at)
	}
}

// TestPackSchemaShape: the schema is a closed object with the required
// keys, and the shared patterns.
func TestPackSchemaShape(t *testing.T) {
	s := Schema()
	assert.Equal(t, SchemaURL, s["$id"])
	assert.Equal(t, false, s["additionalProperties"])
	assert.Equal(t, []string{"schema", "name", "version", "license", "itervox", "backends"}, s["required"])
	props := s["properties"].(map[string]any)
	assert.Equal(t, namePattern, props["name"].(map[string]any)["pattern"])
	assert.Equal(t, 1, props["schema"].(map[string]any)["const"])
}

// TestPackEntriesSchemaInSettings: the packs settings section is in the
// settings schema as a list of objects.
func TestPackEntriesSchemaInSettings(t *testing.T) {
	f, ok := config.SettingFieldFor("packs")
	require.True(t, ok)
	assert.Equal(t, config.TypeArray, f.Type)
	assert.Contains(t, config.LayeredSections, "packs")
	assert.Contains(t, config.ListSections, "packs")
}
