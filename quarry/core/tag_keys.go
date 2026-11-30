package core

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
)

// quarryTagKeys are the struct tag keys quarry reads on a walked field,
// beside the generator's field-name and column tags: the quarry tag, the
// keys readTags reads (textTags, boolTags) and the constraints
// readConstraints reads.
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
	return keys
}

// misspeltTagKey is a key on a walked field's tag that quarry does not read,
// so close to one it does that it most likely means that one.
type misspeltTagKey struct {
	declaring reflect.Type
	field     string
	written   string
	meant     string
}

func (m misspeltTagKey) err() error {
	err := fmt.Errorf("field %s of %s has tag key %q; did you mean %q? Name a key another library reads with core.WithForeignTagKeys", m.field, gowalker.TypeText(m.declaring), m.written, m.meant)
	return err
}

// misspeltTagKeys lists the misspelt keys of a walked field's tag. The
// field-name and column tags are not compared: other libraries' keys sit one
// character from them, bson beside json.
func misspeltTagKeys(d gowalker.Declaration, k fieldsKey) []misspeltTagKey {
	var found []misspeltTagKey
	known := quarryTagKeys()
	for key := range d.TagKeys() {
		if key == k.name || key == k.column {
			continue
		}
		meant, ok := gowalker.MisspeltTagKey(key, known)
		if ok {
			found = append(found, misspeltTagKey{declaring: d.DeclaringType, field: d.GoField.Name, written: key, meant: meant})
		}
	}
	return found
}
