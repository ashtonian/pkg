package quarry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"sync/atomic"

	"github.com/ashtonian/pkg/quarry/client"
)

// documentCache holds the schema document of one set of schemas, built,
// hashed and encoded on first use. A resource and its In views share one,
// since they share their schemas; a WithPaths view has its own. Nothing
// changes a resource's schemas once it is bound, nor a model's once it is
// built, so a document is built once.
type documentCache struct {
	// mu serializes builds, so concurrent first requests build once.
	mu    sync.Mutex
	built atomic.Pointer[builtDocument]
}

// builtDocument is a schema document's revision, its entity tag and its
// JSON.
type builtDocument struct {
	revision, etag string
	// json is the compact document, without the newline json.Encoder
	// writes after it; err is why the document did not encode.
	json []byte
	err  error
}

func newDocumentCache() *documentCache {
	c := &documentCache{}
	return c
}

// get is the document build returns, built once.
func (c *documentCache) get(build func() *client.Schema) *builtDocument {
	d := c.built.Load()
	if d != nil {
		return d
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	d = c.built.Load()
	if d != nil {
		return d
	}
	d = encodeDocument(build())
	c.built.Store(d)
	return d
}

// encodeDocument fills in doc's revision (client.Schema.Revision), the
// hash of its JSON with Revision empty, and encodes it. A document that
// does not encode has no revision.
func encodeDocument(doc *client.Schema) *builtDocument {
	built := &builtDocument{}
	doc.Revision = ""
	unrevised, err := json.Marshal(doc)
	if err != nil {
		built.err = err
		return built
	}
	sum := sha256.Sum256(unrevised)
	doc.Revision = hex.EncodeToString(sum[:16])
	data, err := json.Marshal(doc)
	if err != nil {
		built.err = err
		return built
	}
	built.revision, built.etag, built.json = doc.Revision, `"`+doc.Revision+`"`, data
	return built
}
