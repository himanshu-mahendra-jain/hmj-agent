package chat_test

import (
	"encoding/json/v2"
	"reflect"
	"testing"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/tools"
)

// TestToolDefinitionsReadBackEncodeTheSame checks that the agent's tool definitions, saved as JSON
// and read back, encode to the same bytes, with each schema's properties in the same order, and
// keep the flag that streams a tool's arguments. A conversation saves its tools this way, and
// Claude rejects its earlier reasoning when they differ from the ones it was given.
func TestToolDefinitionsReadBackEncodeTheSame(t *testing.T) {
	streamed := 0
	for _, tl := range tools.DefaultTools() {
		def := tl.Definition()
		saved, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		var read chat.ToolDefinition
		if err := json.Unmarshal(saved, &read); err != nil {
			t.Fatal(err)
		}
		again, err := json.Marshal(read)
		if err != nil {
			t.Fatal(err)
		}
		if string(again) != string(saved) {
			t.Errorf("%s: saved as\n%s\nread back and encoded as\n%s", tl.Name(), saved, again)
		}
		if want := def.Function.Parameters[chat.PropertyOrder]; !reflect.DeepEqual(read.Function.Parameters[chat.PropertyOrder], want) {
			t.Errorf("%s: property order read back as %v, want %v", tl.Name(), read.Function.Parameters[chat.PropertyOrder], want)
		}
		if read.StreamArguments != def.StreamArguments {
			t.Errorf("%s: StreamArguments read back as %v", tl.Name(), read.StreamArguments)
		}
		if def.StreamArguments {
			streamed++
		}
	}
	if streamed == 0 {
		t.Error("no tool streams its arguments, so the flag was not tested")
	}
}

// TestSchemaRejectsAnythingButAnObject checks that a schema that is not a JSON object is an error,
// that null reads as no schema, and that a schema cut short is an error rather than a partial one.
func TestSchemaRejectsAnythingButAnObject(t *testing.T) {
	for _, bad := range []string{`"text"`, `[1]`, `{"properties":{"a":`, `{"required":["a"`} {
		var s chat.Schema
		if err := json.Unmarshal([]byte(bad), &s); err == nil {
			t.Errorf("%s was read as %v", bad, s)
		}
	}
	s := chat.Schema{"type": "object"}
	if err := json.Unmarshal([]byte(`null`), &s); err != nil || s != nil {
		t.Errorf("null read as %v, %v", s, err)
	}
}
