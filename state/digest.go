package state

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// JSONDigest hashes one JSON document after normalizing object order/spacing while retaining exact numeric tokens.
func JSONDigest(data []byte) (string, error) {
	if !utf8.Valid(data) {
		err := errors.New("state digest requires UTF-8 JSON")
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	err := decoder.Decode(&value)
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
