package state

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strings"
)

// JSONDigest returns the lowercase hexadecimal SHA-256 of one JSON document
// in a normal form: object members sorted by name, no insignificant
// whitespace, strings re-escaped as encoding/json writes them (so "\u00e9"
// and "é" are one string, and <, > and & are escaped), and every number
// token kept exactly as written, so 1 and 1.0 differ and integers beyond
// float64 precision stay distinct. It is not an RFC 8785 canonical form.
//
// The document must be I-JSON (RFC 7493): duplicate member names, invalid
// UTF-8 and unpaired surrogate escapes are refused, since the normal form
// would conflate them with other documents and other parsers read them
// differently. Leading and trailing whitespace is ignored; a second document
// is refused.
func JSONDigest(data []byte) (string, error) {
	validator := jsontext.NewDecoder(bytes.NewReader(data))
	_, err := validator.ReadValue()
	if err != nil {
		err = fmt.Errorf("state digest requires one I-JSON document: %w", err)
		return "", err
	}
	_, err = validator.ReadToken()
	if !errors.Is(err, io.EOF) {
		err = errors.New("state digest requires exactly one JSON document")
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	err = decoder.Decode(&value)
	if err != nil {
		return "", err
	}
	var extra any
	err = decoder.Decode(&extra)
	if !errors.Is(err, io.EOF) {
		err = errors.New("state digest requires exactly one JSON document")
		return "", err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(canonical)
	jsonDigest := hex.EncodeToString(hash[:])
	return jsonDigest, nil
}

// ValidSHA256 accepts exactly one lowercase hexadecimal SHA-256 value.
func ValidSHA256(value string) bool {
	matched := len(value) != 64 || strings.ToLower(value) != value
	if matched {
		return false
	}
	_, err := hex.DecodeString(value)
	validSHA256 := err == nil
	return validSHA256
}
