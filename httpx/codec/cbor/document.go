package cbor

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
	"time"

	wire "github.com/fxamacker/cbor/v2"
)

type jsonToCBOR struct{}

func (jsonToCBOR) Transcode(w io.Writer, r io.Reader) error {
	text, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	data, err := fromJSON(text)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

type cborToJSON struct{ document wire.DecMode }

func (t cborToJSON) Transcode(w io.Writer, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	text, err := toJSON(t.document, data)
	if err != nil {
		return err
	}
	_, err = w.Write(text)
	return err
}

func (c *Codec) decodeDocument(data []byte, v any) error {
	text, err := toJSON(c.document, data)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	if c.settings.unknownFields {
		decoder.DisallowUnknownFields()
	}
	err = decoder.Decode(v)
	return err
}

func fromJSON(text []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var value any
	err := decoder.Decode(&value)
	if err != nil {
		return nil, err
	}
	value, err = withNumbers(value)
	if err != nil {
		return nil, err
	}
	data, err := wire.Marshal(value)
	return data, err
}

// withNumbers replaces each json.Number, which the library writes as text.
func withNumbers(value any) (any, error) {
	var err error
	switch v := value.(type) {
	case json.Number:
		number, err := parseNumber(string(v))
		return number, err
	case []any:
		for i := range v {
			v[i], err = withNumbers(v[i])
			if err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for key := range v {
			v[key], err = withNumbers(v[key])
			if err != nil {
				return nil, err
			}
		}
	}
	return value, nil
}

func parseNumber(text string) (any, error) {
	if text != "-0" && !strings.ContainsAny(text, ".eE") {
		integer, ok := new(big.Int).SetString(text, 10)
		if !ok {
			err := fmt.Errorf("reading the number %q", text)
			return nil, err
		}
		return integer, nil
	}
	number, err := strconv.ParseFloat(text, 64)
	return number, err
}

func toJSON(document wire.DecMode, data []byte) ([]byte, error) {
	var value any
	err := document.Unmarshal(data, &value)
	if err != nil {
		return nil, err
	}
	value, err = withJSONForms(value)
	if err != nil {
		return nil, err
	}
	text, err := json.Marshal(value)
	return text, err
}

func withJSONForms(value any) (any, error) {
	var err error
	switch v := value.(type) {
	case time.Time:
		rounded := roundTime(v)
		return rounded, nil
	case wire.Tag:
		form, err := tagJSONForm(v)
		return form, err
	case wire.SimpleValue:
		err = fmt.Errorf("simple value %d has no JSON form", v)
		return nil, err
	case []any:
		for i := range v {
			v[i], err = withJSONForms(v[i])
			if err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for key := range v {
			v[key], err = withJSONForms(v[key])
			if err != nil {
				return nil, err
			}
		}
	}
	return value, nil
}

func tagJSONForm(tag wire.Tag) (any, error) {
	id, isBytes := tag.Content.([]byte)
	if tag.Number != uuidTag || !isBytes {
		form, err := withJSONForms(tag.Content)
		return form, err
	}
	if len(id) != 16 {
		err := errors.New("a UUID under tag 37 must have 16 bytes")
		return nil, err
	}
	digits := hex.EncodeToString(id)
	text := strings.Join([]string{digits[:8], digits[8:12], digits[12:16], digits[16:20], digits[20:]}, "-")
	return text, nil
}
