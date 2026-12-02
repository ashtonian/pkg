//go:build unit

package jsonkeys

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// The implementation Validate replaced, kept as the reference
// TestValidate_InvalidUTF8MemberNames holds its rewrite to.

func referenceValidate(raw []byte, decoded any) error {
	if !json.Valid(raw) {
		err := fmt.Errorf("invalid JSON document")
		return err
	}
	err := referenceKeys(raw, reflect.ValueOf(decoded).Elem(), "")
	return err
}

func referenceMapKeyName(key reflect.Value) (string, error) {
	probe := reflect.MakeMapWithSize(reflect.MapOf(key.Type(), reflect.TypeFor[json.RawMessage]()), 1)
	probe.SetMapIndex(key, reflect.Zero(reflect.TypeFor[json.RawMessage]()))
	raw, err := json.Marshal(probe.Interface())
	if err != nil {
		return "", err
	}
	var encoded map[string]json.RawMessage
	err = json.Unmarshal(raw, &encoded)
	if err != nil {
		return "", err
	}
	for name := range encoded {
		return name, nil
	}
	err = fmt.Errorf("JSON key %s encodes no member", key.Type())
	return "", err
}

func referenceKeys(raw []byte, value reflect.Value, path string) error {
	matched := !value.IsValid() || value.Kind() == reflect.Interface
	if matched {
		return nil
	}
	t := value.Type()
	matched = t.Implements(reflect.TypeFor[json.Marshaler]()) || reflect.PointerTo(t).Implements(reflect.TypeFor[json.Marshaler]()) ||
		t.Implements(reflect.TypeFor[json.Unmarshaler]()) || reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]())
	if matched {
		return nil
	}
	kind := value.Kind()
	if kind == reflect.Pointer {
		if value.IsNil() {
			return nil
		}
		err := referenceKeys(raw, value.Elem(), path)
		return err
	}
	kind = value.Kind()
	switch kind {
	case reflect.Map:
		err := referenceMapKeys(raw, value, path)
		return err
	case reflect.Struct:
		err := referenceStructKeys(raw, value, path)
		return err
	case reflect.Array, reflect.Slice:
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '[' {
			return nil
		}
		var elements []json.RawMessage
		err := json.Unmarshal(raw, &elements)
		if err != nil {
			return err
		}
		for i := range min(len(elements), value.Len()) {
			err = referenceKeys(elements[i], value.Index(i), fmt.Sprintf("%s/%d", path, i))
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func referenceMapKeys(raw []byte, value reflect.Value, path string) error {
	members, err := referenceObjectMembers(raw)
	if err != nil {
		return err
	}
	keys := make(map[string]reflect.Value, value.Len())
	for key := range value.Seq2() {
		name, err := referenceMapKeyName(key)
		if err != nil {
			err = fmt.Errorf("JSON map at %q (%s): %w", path, value.Type(), err)
			return err
		}
		_, duplicate := keys[name]
		if duplicate {
			err = fmt.Errorf("JSON map at %q (%s) has keys that both encode as %q", path, value.Type(), name)
			return err
		}
		keys[name] = key
	}
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		memberPath := referenceMemberPath(path, member.name)
		if seen[member.name] {
			duplicateErr := fmt.Errorf("duplicate JSON map member %q in %s", memberPath, value.Type())
			return duplicateErr
		}
		seen[member.name] = true
		key, ok := keys[member.name]
		if !ok {
			jsonMapMemberErr := fmt.Errorf("JSON map member %q does not preserve its decoded key spelling in %s; use canonical JSON member names", memberPath, value.Type())
			return jsonMapMemberErr
		}
		referenceKeysErr := referenceKeys(member.raw, value.MapIndex(key), memberPath)
		if referenceKeysErr != nil {
			return referenceKeysErr
		}
	}
	return nil
}

func referenceStructKeys(raw []byte, value reflect.Value, path string) error {
	members, err := referenceObjectMembers(raw)
	if err != nil || len(members) == 0 {
		return err
	}
	fields, err := core.StructFieldsOf(value.Type(), core.JSONTagKey, core.DefaultColumnTagKey)
	if err != nil {
		err = fmt.Errorf("JSON object at %q: %w", path, err)
		return err
	}
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		field, ok := fields.External(member.name)
		if !ok {
			// Decoding matches by case breadth first: the shallowest
			// candidate, then the first declared.
			for candidate := range fields.Fields() {
				matched := !candidate.Hidden() && strings.EqualFold(candidate.External(), member.name) && (!ok || len(candidate.Route()) < len(field.Route()))
				if matched {
					field, ok = candidate, true
				}
			}
		}
		if !ok {
			continue
		}
		memberPath := referenceMemberPath(path, member.name)
		external := field.External()
		if member.name != external {
			err = fmt.Errorf("JSON member %q is noncanonical for %s; use %q", memberPath, value.Type(), field.External())
			return err
		}
		if seen[member.name] {
			err = fmt.Errorf("duplicate JSON member %q in %s", memberPath, value.Type())
			return err
		}
		seen[member.name] = true
		fv, err := field.Value(value)
		if err != nil {
			err = fmt.Errorf("JSON member %q: %w", memberPath, err)
			return err
		}
		err = referenceKeys(member.raw, fv, memberPath)
		if err != nil {
			return err
		}
	}
	return nil
}

type referenceObjectMember struct {
	name string
	raw  json.RawMessage
}

// Decode each raw member separately so duplicate names survive validation.
func referenceObjectMembers(raw []byte) ([]referenceObjectMember, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	_, tokenErr := decoder.Token()
	if tokenErr != nil {
		return nil, tokenErr
	}
	var members []referenceObjectMember
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			err = fmt.Errorf("JSON object member has non-string name")
			return nil, err
		}
		var member json.RawMessage
		err = decoder.Decode(&member)
		if err != nil {
			return nil, err
		}
		members = append(members, referenceObjectMember{name: name, raw: member})
	}
	_, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	return members, nil
}

func referenceMemberPath(path, name string) string {
	memberPath := path + "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
	return memberPath
}
