package chat

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
)

// PropertyOrder is the key under which a schema object lists its properties in the order they are
// sent, so the model reads each tool's parameters in a sensible order (path before the optional
// ones) rather than sorted. The key itself is never sent.
const PropertyOrder = "propertyOrder"

// Schema is a tool's JSON Schema. It is sent with its keys sorted, so the prompt the API caches
// stays the same from run to run, except that each object's properties come in its PropertyOrder,
// then any it leaves out, sorted.
type Schema map[string]any

// MarshalJSONTo writes the schema with each object's properties in their PropertyOrder.
func (s Schema) MarshalJSONTo(enc *jsontext.Encoder) error {
	return writeSchemaValue(enc, map[string]any(s))
}

// UnmarshalJSONFrom reads a schema MarshalJSONTo wrote and sets each object's PropertyOrder to the
// order its properties come in, so the schema is written again exactly as it was read.
func (s *Schema) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	v, err := readSchemaValue(dec)
	if err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
		*s = nil
	case map[string]any:
		*s = v
	default:
		return errors.New("a tool's schema is not a JSON object")
	}
	return nil
}

// readSchemaValue reads the next value as any does: objects as map[string]any and arrays as []any.
func readSchemaValue(dec *jsontext.Decoder) (any, error) {
	v, _, err := readSchemaObject(dec)
	return v, err
}

// readSchemaObject reads the next value and, when it is an object, also returns its keys in the
// order they come in.
func readSchemaObject(dec *jsontext.Decoder) (value any, keys []string, err error) {
	switch dec.PeekKind() {
	case jsontext.KindBeginObject:
		if _, err := dec.ReadToken(); err != nil {
			return nil, nil, err
		}
		object := map[string]any{}
		for dec.PeekKind() != jsontext.KindEndObject {
			token, err := dec.ReadToken()
			if err != nil {
				return nil, nil, err
			}
			key := token.String()
			member, memberKeys, err := readSchemaObject(dec)
			if err != nil {
				return nil, nil, err
			}
			object[key] = member
			keys = append(keys, key)
			if key == "properties" && len(memberKeys) > 0 {
				object[PropertyOrder] = memberKeys
			}
		}
		_, err := dec.ReadToken()
		return object, keys, err
	case jsontext.KindBeginArray:
		if _, err := dec.ReadToken(); err != nil {
			return nil, nil, err
		}
		array := []any{}
		for dec.PeekKind() != jsontext.KindEndArray {
			element, err := readSchemaValue(dec)
			if err != nil {
				return nil, nil, err
			}
			array = append(array, element)
		}
		_, err := dec.ReadToken()
		return array, nil, err
	default:
		err := json.UnmarshalDecode(dec, &value)
		return value, nil, err
	}
}

func writeSchemaValue(enc *jsontext.Encoder, v any) error {
	switch v := v.(type) {
	case Schema:
		return writeSchemaValue(enc, map[string]any(v))
	case map[string]any:
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if k == PropertyOrder {
				continue
			}
			if err := enc.WriteToken(jsontext.String(k)); err != nil {
				return err
			}
			var err error
			if props, ok := v[k].(map[string]any); ok && k == "properties" {
				order, _ := v[PropertyOrder].([]string)
				err = writeProperties(enc, props, order)
			} else {
				err = writeSchemaValue(enc, v[k])
			}
			if err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	case []any:
		if err := enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
		for _, e := range v {
			if err := writeSchemaValue(enc, e); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndArray)
	default:
		return json.MarshalEncode(enc, v, json.Deterministic(true))
	}
}

// writeProperties writes a properties object with the names in order first, then the rest sorted.
func writeProperties(enc *jsontext.Encoder, props map[string]any, order []string) error {
	var names []string
	for _, name := range order {
		if _, ok := props[name]; ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(props)) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, name := range names {
		if err := enc.WriteToken(jsontext.String(name)); err != nil {
			return err
		}
		if err := writeSchemaValue(enc, props[name]); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}
