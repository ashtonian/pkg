package core

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
)

// quarryTagKeys are the struct tag keys quarry reads on a walked field,
// beside the generator's field-name and column tags: the quarry tag, the
// keys readTags reads (textTags, boolTags), the constraints readConstraints
// reads and the rule tags readRowRules reads.
func quarryTagKeys() []string {
	var t Tags
	keys := []string{"quarry"}
	for _, b := range boolTags(&t) {
		keys = append(keys, b.key)
	}
	for _, s := range textTags(&t) {
		keys = append(keys, s.key)
	}
	keys = append(keys, constraintTagKeys()...)
	keys = append(keys, TagDefault, TagDefaultOn, TagRequired)
	return keys
}

// retiredTagKeys are the keys quarry read once and reads no more, each with
// what replaced it. Struct tags change only by adding, so a retired key is
// refused rather than ignored: a field that still carries one would
// otherwise lose its meaning without a word. A retired key is never reused.
func retiredTagKeys() map[string]string {
	const layoutHint = "nothing in quarry reads a layout hint; an application that lays out its fields reads a key of its own"
	retired := map[string]string{
		"immutable": `the schema document's writable lists the verbs that write a field; tag a field only a create sets quarry:"create"`,
		"group":     layoutHint,
		"order":     layoutHint,
	}
	return retired
}

// refusedTagKey is a key on a walked field's tag that quarry does not read:
// one so close to a key it does that it most likely means that one, or one
// it reads no more.
type refusedTagKey struct {
	declaring reflect.Type
	field     string
	written   string
	// meant is the key a misspelt key most likely means.
	meant string
	// replacement is what replaced a retired key.
	replacement string
}

func (m refusedTagKey) err() error {
	declaring := gowalker.TypeText(m.declaring)
	if m.replacement != "" {
		err := fmt.Errorf("field %s of %s has tag key %q, which quarry no longer reads: %s. Name a key another library reads with core.WithForeignTagKeys", m.field, declaring, m.written, m.replacement)
		return err
	}
	err := fmt.Errorf("field %s of %s has tag key %q; did you mean %q? Name a key another library reads with core.WithForeignTagKeys", m.field, declaring, m.written, m.meant)
	return err
}

// refusedTagKeys lists the misspelt and retired keys of a walked field's
// tag. The field-name and column tags are not compared: other libraries'
// keys sit one character from them, bson beside json.
func refusedTagKeys(d gowalker.Declaration, k fieldsKey) []refusedTagKey {
	var found []refusedTagKey
	known := quarryTagKeys()
	retired := retiredTagKeys()
	for key := range d.TagKeys() {
		if key == k.name || key == k.column {
			continue
		}
		replacement, isRetired := retired[key]
		if isRetired {
			found = append(found, refusedTagKey{declaring: d.DeclaringType, field: d.GoField.Name, written: key, replacement: replacement})
			continue
		}
		meant, ok := gowalker.MisspeltTagKey(key, known)
		if ok {
			found = append(found, refusedTagKey{declaring: d.DeclaringType, field: d.GoField.Name, written: key, meant: meant})
		}
	}
	return found
}
