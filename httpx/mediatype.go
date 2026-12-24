package httpx

import (
	"fmt"
	"mime"
	"strings"
)

// mediaTypeKey returns a media type's type/subtype, lowercase and without
// parameters, the form HTTP compares case-insensitively (RFC 9110 §8.3.1).
// A value mime.ParseMediaType rejects, malformed parameters included, or
// one without a subtype has no key: a header two parsers could read
// differently never selects a decoder.
func mediaTypeKey(value string) (string, error) {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "", err
	}
	_, subtype, ok := strings.Cut(mediaType, "/")
	if !ok || subtype == "" {
		err = fmt.Errorf("media type %q has no subtype", value)
		return "", err
	}
	return mediaType, nil
}

// formatKey returns the key of the general format a media type's documents are
// written in, which any parser of that format can read: JSON for a +json
// structured syntax suffix (RFC 6838 §4.2.8) and for text/json, XML for +xml
// and text/xml.
func formatKey(key string) (string, bool) {
	switch {
	case key == "text/json", strings.HasSuffix(key, "+json"):
		return ContentTypeJSON, true
	case key == "text/xml", strings.HasSuffix(key, "+xml"):
		return ContentTypeXML, true
	default:
		return "", false
	}
}

// codecKey returns the media type a codec decodes: a concrete type/subtype,
// so it can be named in Accept and matched against a response Content-Type.
func codecKey(c Codec) (string, error) {
	contentType := c.ContentType()
	key, err := mediaTypeKey(contentType)
	switch {
	case err != nil:
		err = fmt.Errorf("codec content type %q: %w", contentType, err)
		return "", err
	case strings.Contains(key, "*"):
		err = fmt.Errorf("codec content type %q is a media range, not a media type", contentType)
		return "", err
	}
	return key, nil
}
