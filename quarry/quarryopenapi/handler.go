package quarryopenapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/exchange"
)

const mediaPrefix = "application/vnd.oai.openapi+json;version="

// DocumentMediaType is the media type of Build's default document.
const DocumentMediaType = mediaPrefix + version31

// etagBytes is how much of the document's SHA-256 its ETag carries:
// enough that two documents a server serves never share one.
const etagBytes = 16

// Handler serves doc, encoded once, to GET and HEAD. Its ETag is the
// encoding's digest, so a client's If-None-Match is answered 304 while the
// document is unchanged, and If-Match evaluated as quarry's routes
// evaluate it (exchange.Found). Changing doc after Handler returns changes
// nothing it serves.
func Handler(doc *Document) (http.Handler, error) {
	body, err := json.Marshal(doc)
	if err != nil {
		err = fmt.Errorf("quarryopenapi: encoding the document: %w", err)
		return nil, err
	}
	sum := sha256.Sum256(body)
	etag := `"` + base64.RawURLEncoding.EncodeToString(sum[:etagBytes]) + `"`
	media := DocumentMediaType
	if doc != nil && strings.HasPrefix(doc.OpenAPI, version32+".") {
		media = mediaPrefix + version32
	}
	h := &documentHandler{body: body, etag: etag, media: media}
	return h, nil
}

// documentHandler serves one encoded document.
type documentHandler struct {
	body  []byte
	etag  string
	media string
}

// ServeHTTP answers r with the document, 304, or a refused precondition's
// problem.
func (h *documentHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	req := exchange.Request{Method: r.Method, Header: r.Header}
	res := exchange.Found(req, nil, h.etag)
	header := w.Header()
	for name, value := range res.Header.All() {
		header.Add(name, value)
	}
	switch res.Status {
	case http.StatusOK:
		header.Set("Content-Type", h.media)
		header.Set("Content-Length", strconv.Itoa(len(h.body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(h.body) // a client that went away is no failure of the document's
	case http.StatusNotModified:
		w.WriteHeader(http.StatusNotModified)
	default:
		problem, err := json.Marshal(res.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		header.Set("Content-Type", mediaJSON)
		w.WriteHeader(res.Status)
		_, _ = w.Write(problem)
	}
}
