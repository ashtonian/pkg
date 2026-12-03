package quarryclient

import "encoding/json"

// shape reports what a 2xx body lacks of the members a call reads, or ""
// when it has them; err is a body that is no JSON object. A member the
// answer type holds decodes to its zero value when it is missing, so a stray
// {} would read as an empty last page or a patch that matched no row: the
// shape tells those from the server's answer.
type shape func(data []byte) (lacks string, err error)

// kind is the first byte of a JSON value: '[' an array, '{' an object, '"'
// a string, 't' or 'f' a boolean, 'n' null; 0 for a missing member.
// Decoding into it reads no more of the value than the decoder scans.
type kind byte

// UnmarshalJSON records the value's first byte.
func (k *kind) UnmarshalJSON(data []byte) error {
	if len(data) > 0 {
		*k = kind(data[0])
	}
	return nil
}

func (k kind) isBool() bool {
	isBool := k == 't' || k == 'f'
	return isBool
}

// pageShape is a list's answer: an items array and a page_info whose
// has_next_page is a boolean and whose end_cursor, when set, a string.
func pageShape(data []byte) (string, error) {
	var page struct {
		Items    kind `json:"items"`
		PageInfo *struct {
			HasNextPage kind `json:"has_next_page"`
			EndCursor   kind `json:"end_cursor"`
		} `json:"page_info"`
	}
	err := json.Unmarshal(data, &page)
	switch {
	case err != nil:
		return "", err
	case page.Items != '[':
		return "the page has no items array", nil
	case page.PageInfo == nil || !page.PageInfo.HasNextPage.isBool():
		return "the page has no page_info with has_next_page", nil
	case page.PageInfo.EndCursor != 0 && page.PageInfo.EndCursor != '"':
		return "page_info.end_cursor is not a string", nil
	}
	return "", nil
}

// arrayAnswer is the shape of an answer whose member name is an array:
// lacks when it is not.
func arrayAnswer(data []byte, name, lacks string) (string, error) {
	var members map[string]kind
	err := json.Unmarshal(data, &members)
	if err != nil {
		return "", err
	}
	if members[name] != '[' {
		return lacks, nil
	}
	return "", nil
}

// patchShape is the answer of a patch, a replace or a restore: an updated
// array, which an answer that updated nothing holds empty.
func patchShape(data []byte) (string, error) {
	lacks, err := arrayAnswer(data, "updated", "the patch answer has no updated array")
	return lacks, err
}

// createShape is a create's answer: a created array.
func createShape(data []byte) (string, error) {
	lacks, err := arrayAnswer(data, "created", "the create answer has no created array")
	return lacks, err
}

// upsertShape is the answer of a create that names a conflict target:
// created, updated and existing arrays, and an indexes object of an
// array each.
func upsertShape(data []byte) (string, error) {
	var answer struct {
		Created  kind `json:"created"`
		Updated  kind `json:"updated"`
		Existing kind `json:"existing"`
		Indexes  *struct {
			Created  kind `json:"created"`
			Updated  kind `json:"updated"`
			Existing kind `json:"existing"`
		} `json:"indexes"`
	}
	err := json.Unmarshal(data, &answer)
	switch {
	case err != nil:
		return "", err
	case answer.Created != '[' || answer.Updated != '[' || answer.Existing != '[':
		return "the create answer has no created, updated and existing arrays", nil
	case answer.Indexes == nil || answer.Indexes.Created != '[' || answer.Indexes.Updated != '[' || answer.Indexes.Existing != '[':
		return "the create answer has no indexes of its rows", nil
	}
	return "", nil
}

// deleteShape is a delete's answer: a deleted array, which an answer that
// deleted nothing holds empty.
func deleteShape(data []byte) (string, error) {
	lacks, err := arrayAnswer(data, "deleted", "the delete answer has no deleted array")
	return lacks, err
}

// rowShape is a get's answer: a JSON object, the row.
func rowShape(data []byte) (string, error) {
	var members map[string]json.RawMessage
	err := json.Unmarshal(data, &members)
	if err != nil {
		return "", err
	}
	if members == nil {
		return "the answer is null, not a row", nil
	}
	return "", nil
}

// facetsShape is a list for no rows that asked for facets: a page whose
// facets is an object.
func facetsShape(data []byte) (string, error) {
	lacks, err := pageShape(data)
	if lacks != "" || err != nil {
		return lacks, err
	}
	var answer struct {
		Facets kind `json:"facets"`
	}
	err = json.Unmarshal(data, &answer)
	if err != nil {
		return "", err
	}
	if answer.Facets != '{' {
		return "the page has no facets object", nil
	}
	return "", nil
}

// schemaListShape is the schema list's answer: a schemas array.
func schemaListShape(data []byte) (string, error) {
	lacks, err := arrayAnswer(data, "schemas", "the schema list has no schemas array")
	return lacks, err
}
