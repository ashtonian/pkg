package quarry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"sync/atomic"
)

// documentCache holds the schema document of one set of schemas, built,
// hashed and encoded once. A resource and its In views share one, since
// they share their schemas; a WithPaths view has its own (derive). Relate
// changes a resource's schemas in place, and a WithPaths view shares its
// base's patch schema, so changes, which a resource and every view derived
// from it count together, invalidates each of their documents.
type documentCache struct {
	changes *atomic.Uint64
	// mu serializes builds, so concurrent first requests build once.
	mu    sync.Mutex
	built atomic.Pointer[builtDocument]
}

// builtDocument is a schema document's revision, its entity tag and its
// JSON, as of changes.
type builtDocument struct {
	changes        uint64
	revision, etag string
	// json is the compact document, without the newline json.Encoder
	// writes after it; err is why the document did not encode.
	json []byte
	err  error
}

func newDocumentCache() *documentCache {
	c := &documentCache{changes: new(atomic.Uint64)}
	return c
}

// derive is the cache of a view's own schemas, invalidated with c's.
func (c *documentCache) derive() *documentCache {
	view := &documentCache{changes: c.changes}
	return view
}

// changed invalidates the documents of c's schemas and every view of them.
func (c *documentCache) changed() {
	c.changes.Add(1)
}

// get is the document build returns, built once per change of its schemas.
func (c *documentCache) get(build func() *SchemaResponse) *builtDocument {
	at := c.changes.Load()
	d := c.built.Load()
	if d != nil && d.changes == at {
		return d
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	at = c.changes.Load()
	d = c.built.Load()
	if d != nil && d.changes == at {
		return d
	}
	d = encodeDocument(build())
	d.changes = at
	c.built.Store(d)
	return d
}

// encodeDocument fills in doc's revision (SchemaResponse.Revision), the
// hash of its JSON with Revision empty, and encodes it. A document that
// does not encode has no revision.
func encodeDocument(doc *SchemaResponse) *builtDocument {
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
