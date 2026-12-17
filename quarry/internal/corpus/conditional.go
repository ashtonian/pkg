//go:build integration

package corpus

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/exchange/rowtag"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// conditionalWritesSerialize: writers that all read one state of a row and
// write it at once, each under If-Match naming that state's tag
// (exchange.Conditional), are held to it one at a time: exactly one
// writes, and every other is refused E2094 having written nothing, on
// every engine and with either tagger. The row holds the one write.
func conditionalWritesSerialize(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := gadgetsOf(t, b, quarry.VersionColumn("version"))
		version, err := rowtag.Version(r)
		require.NoError(t, err)
		digest, err := rowtag.Digest(r)
		require.NoError(t, err)
		for _, tt := range []struct {
			name   string
			tagger exchange.Tagger[quarrytest.Gadget]
		}{
			{"version", version},
			{"digest", digest},
		} {
			t.Run(tt.name, func(t *testing.T) {
				conditionalWritersRace(t, r, tt.tagger)
			})
		}
	})
}

// conditionalWritersRace starts writers of g1 at once, each under If-Match
// naming the tag of the state they all read, and holds the outcome to one
// write.
func conditionalWritersRace(t *testing.T, r *quarry.Resource[quarrytest.Gadget], tagger exchange.Tagger[quarrytest.Gadget]) {
	t.Helper()
	const writers = 8
	ctx := t.Context()
	t1 := quarry.Scope{Tenant: "t1"}
	before := gadget(t, r, "g1")
	read, err := exchange.Tag(ctx, r, t1, tagger, before)
	require.NoError(t, err)
	require.NotEmpty(t, read)
	req := ifMatch(read)
	writes := make([]func(context.Context, *quarry.Resource[quarrytest.Gadget]) (quarry.UpdateResult[quarrytest.Gadget], error), writers)
	for i := range writers {
		writes[i] = renaming(t, r, "g1", "writer "+strconv.Itoa(i))
	}

	start := make(chan struct{})
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			<-start
			_, errs[i] = exchange.Conditional(ctx, r, quarry.Key{"g1"}, t1, req, tagger, writes[i])
		})
	}
	close(start)
	wg.Wait()

	wrote := -1
	for i, err := range errs {
		if err == nil {
			assert.Equal(t, -1, wrote, "writers %d and %d both wrote under one If-Match", wrote, i)
			wrote = i
			continue
		}
		require.ErrorIs(t, err, exchange.ErrPrecondition, "writer %d", i)
	}
	require.NotEqual(t, -1, wrote, "no writer wrote")
	after := gadget(t, r, "g1")
	assert.Equal(t, "writer "+strconv.Itoa(wrote), after.Name)
	assert.Equal(t, before.Version+1, after.Version, "the row holds one write")
}

// rowTagsNameTheState: Version tags a row by its version column in decimal,
// and Digest by its columns and the keys of each Writable relation, so a
// write of either, a membership change alone included, gives another tag
// and a read of one state the same. A row relating more keys than Digest
// reads has no tag; Version is refused without a version column, and
// Digest a cap below 1.
func rowTagsNameTheState(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := gadgetsOf(t, b, quarry.VersionColumn("version"))
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		version, err := rowtag.Version(r)
		require.NoError(t, err)
		digest, err := rowtag.Digest(r)
		require.NoError(t, err)
		tags := func() (string, string) {
			byVersion, byDigest := g1Tags(t, r, version, digest)
			return byVersion, byDigest
		}

		v1, d1 := tags()
		assert.Equal(t, `"`+strconv.FormatInt(gadget(t, r, "g1").Version, 10)+`"`, v1, "the version in decimal, as an entity-tag")
		assert.Equal(t, g1Digest, d1, "one stored state digests alike on every engine")
		again, digestAgain := tags()
		assert.Equal(t, v1, again, "a read of one state")
		assert.Equal(t, d1, digestAgain, "a read of one state")
		for _, write := range []string{`{"name":"renamed"}`, `{"tags":["red","blue"]}`} {
			_, err = r.Update(ctx, gadgetPatch(t, r, write), quarry.ByID("g1"), t1)
			require.NoError(t, err)
			v2, d2 := tags()
			assert.NotEqual(t, v1, v2, "%s moves the version", write)
			assert.NotEqual(t, d1, d2, "%s changes the digest", write)
			v1, d1 = v2, d2
		}

		capped, err := rowtag.Digest(r, rowtag.WithMaxKeys(1))
		require.NoError(t, err)
		etag, err := exchange.Tag(ctx, r, t1, capped, gadget(t, r, "g1"))
		require.NoError(t, err)
		assert.Empty(t, etag, "g1 relates two tags, more than the tagger reads")
		row, err := r.Get(ctx, nil, quarry.Key{"g1"}, t1, capped.Reads()...)
		require.NoError(t, err)
		_, err = capped.Tag(row)
		require.ErrorIs(t, err, exchange.ErrNoTag)

		_, err = rowtag.Digest(r, rowtag.WithMaxKeys(0))
		require.Error(t, err)
		plain, _ := gadgetsOf(t, b)
		_, err = rowtag.Version(plain)
		assert.Error(t, err, "a resource without a version column")
	})
}

// serverNotedItem is a row of rt_items: a name a patch writes, a note only
// the server writes, and an internal column no get answers.
type serverNotedItem struct {
	ID       string `json:"id"   db:"id"       quarry:"filter,sort"`
	Name     string `json:"name" db:"name"     quarry:"patch"`
	Note     string `json:"note" db:"note"     quarry:"server"`
	Internal string `json:"-"    db:"internal"`
}

// rowTagsExcludeServerFields: Digest covers a quarry:"server" field by
// default, so a change confined to it gives another tag, and a client
// revalidating behind exchange's routes gets the new body. With
// ExcludeServerFields the tag stays and the same revalidation is 304, as
// the option documents. A change to a field a patch writes moves both.
func rowTagsExcludeServerFields(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		table := sqlTable{name: "rt_items", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id"), column[string]("name"), column[string]("note"), column[string]("internal"),
		}}
		b.load(t, db, table, [][]any{{"r1", "first", "n0", "i0"}})
		r, err := quarry.New[serverNotedItem](p, "rt_items")
		require.NoError(t, err)
		ctx := t.Context()
		scope := quarry.Scope{}
		withServer, err := rowtag.Digest(r)
		require.NoError(t, err)
		withoutServer, err := rowtag.Digest(r, rowtag.ExcludeServerFields())
		require.NoError(t, err)
		current := func() serverNotedItem {
			t.Helper()
			row, getErr := r.Get(ctx, nil, quarry.Key{"r1"}, scope)
			require.NoError(t, getErr)
			return row.Item
		}
		tags := func() (string, string) {
			t.Helper()
			item := current()
			byDefault, tagErr := exchange.Tag(ctx, r, scope, withServer, item)
			require.NoError(t, tagErr)
			byOption, tagErr := exchange.Tag(ctx, r, scope, withoutServer, item)
			require.NoError(t, tagErr)
			return byDefault, byOption
		}
		scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
			return scope, nil
		}
		routesOf := func(tagger exchange.Tagger[serverNotedItem]) []exchange.Route {
			t.Helper()
			routes, routesErr := exchange.Routes(r, scopeOf, exchange.WithTagger(tagger))
			require.NoError(t, routesErr)
			return routes
		}
		defaultRoutes := routesOf(withServer)
		optionRoutes := routesOf(withoutServer)
		revalidate := func(routes []exchange.Route, etag string) exchange.Response {
			t.Helper()
			req := exchange.Request{Method: http.MethodGet, Params: []string{"r1"}, Header: textproto.MIMEHeader{"If-None-Match": {etag}}}
			res := serveRoute(t, routes, "{id}", req)
			return res
		}

		default0, option0 := tags()
		assert.NotEqual(t, default0, option0, "the note is in one digest and not the other")
		assert.Equal(t, http.StatusNotModified, revalidate(defaultRoutes, default0).Status, "an unchanged row")
		assert.Equal(t, http.StatusNotModified, revalidate(optionRoutes, option0).Status, "an unchanged row")

		noted := current()
		noted.Note = "n1"
		replaceReq, err := r.ServerReplace(noted)
		require.NoError(t, err)
		_, err = r.Replace(ctx, replaceReq, quarry.Key{"r1"}, scope)
		require.NoError(t, err)
		require.Equal(t, "n1", current().Note)
		default1, option1 := tags()
		assert.NotEqual(t, default0, default1, "a note change moves the default digest")
		assert.Equal(t, option0, option1, "ExcludeServerFields keeps the tag over a note change")
		res := revalidate(defaultRoutes, default0)
		assert.Equal(t, http.StatusOK, res.Status, "the default tag sends the changed body")
		assert.Equal(t, default1, res.Header.ETag)
		assert.Equal(t, http.StatusNotModified, revalidate(optionRoutes, option0).Status, "the option answers 304 although the body's note changed")

		renamed, err := r.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		_, err = r.Update(ctx, renamed, quarry.ByID("r1"), scope)
		require.NoError(t, err)
		default2, option2 := tags()
		assert.NotEqual(t, default1, default2, "a name change moves the default digest")
		assert.NotEqual(t, option1, option2, "a name change moves the digest without server fields")
	})
}

// g1Digest is Digest's tag of g1 as loadGadgets stores it, version 1 and
// tagged red, which every engine reads alike.
const g1Digest = `"wOtyNxK1TZFKKXLzud0mQQ"`

// g1Tags are g1's tags in t1 by version and by digest, from one read of it.
func g1Tags(t *testing.T, r *quarry.Resource[quarrytest.Gadget], version, digest exchange.Tagger[quarrytest.Gadget]) (string, string) {
	t.Helper()
	ctx := t.Context()
	t1 := quarry.Scope{Tenant: "t1"}
	row := gadget(t, r, "g1")
	byVersion, err := exchange.Tag(ctx, r, t1, version, row)
	require.NoError(t, err)
	byDigest, err := exchange.Tag(ctx, r, t1, digest, row)
	require.NoError(t, err)
	return byVersion, byDigest
}

// conditionalRefusesAStaleTag: a write under If-Match naming a state the
// row has left since it was read, by another writer's change of its
// columns or of its memberships alone, is E2094, answered 412, and writes
// nothing, with either tagger.
func conditionalRefusesAStaleTag(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadGadgets(t, b)
		r, err := gadgetDefinition(quarry.VersionColumn("version")).Bind(p)
		require.NoError(t, err)
		version, err := rowtag.Version(r)
		require.NoError(t, err)
		digest, err := rowtag.Digest(r)
		require.NoError(t, err)
		stored := func() string {
			row := gadget(t, r, "g1")
			state := row.Name + " " + fmt.Sprint(tagPairs(t, b, db))
			return state
		}
		for _, tt := range []struct {
			name   string
			tagger exchange.Tagger[quarrytest.Gadget]
		}{
			{"version", version},
			{"digest", digest},
		} {
			others := []struct{ name, body string }{
				{"columns", `{"name":"` + tt.name + ` columns"}`},
				{"memberships", `{"tags":["` + tt.name + `"]}`},
			}
			for _, other := range others {
				t.Run(tt.name+"/"+other.name, func(t *testing.T) {
					refuseStaleWrite(t, r, tt.tagger, other.body, stored)
				})
			}
		}
	})
}

// refuseStaleWrite reads g1's tag, writes body as another writer, and
// requires a write under If-Match naming the tag read to be refused 412
// with nothing written.
func refuseStaleWrite(t *testing.T, r *quarry.Resource[quarrytest.Gadget], tagger exchange.Tagger[quarrytest.Gadget], body string, stored func() string) {
	t.Helper()
	ctx := t.Context()
	t1 := quarry.Scope{Tenant: "t1"}
	read, err := exchange.Tag(ctx, r, t1, tagger, gadget(t, r, "g1"))
	require.NoError(t, err)
	_, err = r.Update(ctx, gadgetPatch(t, r, body), quarry.ByID("g1"), t1)
	require.NoError(t, err)
	before := stored()

	_, err = exchange.Conditional(ctx, r, quarry.Key{"g1"}, t1, ifMatch(read), tagger, renaming(t, r, "g1", "stale"))
	require.ErrorIs(t, err, exchange.ErrPrecondition)
	problem, err := exchange.Problem(err)
	require.NoError(t, err)
	assert.Equal(t, http.StatusPreconditionFailed, problem.Status)
	assert.Equal(t, before, stored(), "the refused write wrote nothing")
}

// conditionalNamesTheState: Digest names a state, so a row changed and
// changed back, columns and memberships, has its first tag again, and
// If-Match naming it holds. A version column is part of the state and
// moves on, so with one the row changed back is another state, under
// either tagger.
func conditionalNamesTheState(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		plain, _ := gadgetsOf(t, b)
		digest, err := rowtag.Digest(plain)
		require.NoError(t, err)
		read := tagChangedBack(t, plain, digest)
		_, err = exchange.Conditional(ctx, plain, quarry.Key{"g1"}, t1, ifMatch(read), digest, renaming(t, plain, "g1", "kept"))
		require.NoError(t, err, "the row holds the state its tag names")
		assert.Equal(t, "kept", gadget(t, plain, "g1").Name)

		versioned, _ := gadgetsOf(t, b, quarry.VersionColumn("version"))
		version, err := rowtag.Version(versioned)
		require.NoError(t, err)
		versionedDigest, err := rowtag.Digest(versioned)
		require.NoError(t, err)
		taggers := []struct {
			name   string
			tagger exchange.Tagger[quarrytest.Gadget]
		}{
			{"version", version},
			{"digest", versionedDigest},
		}
		for _, tt := range taggers {
			stale := tagChangedBack(t, versioned, tt.tagger)
			_, err = exchange.Conditional(ctx, versioned, quarry.Key{"g1"}, t1, ifMatch(stale), tt.tagger, renaming(t, versioned, "g1", "stale"))
			require.ErrorIs(t, err, exchange.ErrPrecondition, "%s: the version moved twice", tt.name)
		}
		assert.Equal(t, "one", gadget(t, versioned, "g1").Name)
	})
}

// tagChangedBack is g1's tag before a write of its name and its tags, and
// another writing both back.
func tagChangedBack(t *testing.T, r *quarry.Resource[quarrytest.Gadget], tagger exchange.Tagger[quarrytest.Gadget]) string {
	t.Helper()
	ctx := t.Context()
	t1 := quarry.Scope{Tenant: "t1"}
	read, err := exchange.Tag(ctx, r, t1, tagger, gadget(t, r, "g1"))
	require.NoError(t, err)
	require.NotEmpty(t, read)
	for _, body := range []string{`{"name":"changed","tags":["blue"]}`, `{"name":"one","tags":["red"]}`} {
		_, err = r.Update(ctx, gadgetPatch(t, r, body), quarry.ByID("g1"), t1)
		require.NoError(t, err)
	}
	return read
}

// conditionalOnTheRoutes: the routes hold a write to the If-Match a client
// sends with the tag a read gave it. A masked get's ETag is the row's, and
// guards a write as the whole row's does. If-None-Match naming the row's
// tag, or "*", refuses a write of a row that exists. An application's
// tagger names the rows instead, the same way. Routes with no tagger send
// no ETag, and a tag in If-Match never holds for them (E2094, nothing
// written) while "*" does. A key the scope reaches no row of is E2101
// under any precondition, as without it, a restore's too: a restore under
// a tag is E2094 for a row the scope reaches, deleted or live, and
// restores nothing.
func conditionalOnTheRoutes(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := gadgetsOf(t, b)
		scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
			scope := quarry.Scope{Tenant: "t1"}
			return scope, nil
		}
		routesWith := func(t *testing.T, opts ...exchange.Option) []exchange.Route {
			t.Helper()
			routes, err := exchange.Routes(r, scopeOf, opts...)
			require.NoError(t, err)
			return routes
		}
		get := func(t *testing.T, routes []exchange.Route, query url.Values) exchange.Response {
			t.Helper()
			res := serveRoute(t, routes, "{id}", exchange.Request{Method: http.MethodGet, Params: []string{"g1"}, Query: query})
			require.Equal(t, http.StatusOK, res.Status)
			return res
		}

		digest, err := rowtag.Digest(r)
		require.NoError(t, err)
		digested := routesWith(t, exchange.WithTagger[quarrytest.Gadget](digest))
		masked := get(t, digested, url.Values{filter.ParamFields: {"name"}}).Header.ETag
		require.NotEmpty(t, masked)
		assert.Equal(t, get(t, digested, nil).Header.ETag, masked, "a masked read carries the row's tag")
		res := servePatch(t, digested, "g1", masked, `{"name":"masked"}`)
		require.Equal(t, http.StatusOK, res.Status, "%#v", res.Body)
		written := res.Header.ETag
		assert.NotEqual(t, masked, written, "the write moved the row's tag")
		res = servePatch(t, digested, "g1", masked, `{"name":"stale"}`)
		requireProblem(t, res, http.StatusPreconditionFailed, client.CodePreconditionFailed)
		for _, noneMatch := range []string{written, "*"} {
			res = servePatchUnder(t, digested, "g1", textproto.MIMEHeader{"If-None-Match": {noneMatch}}, `{"name":"stale"}`)
			requireProblem(t, res, http.StatusPreconditionFailed, client.CodePreconditionFailed)
		}

		own := exchange.TagFunc[quarrytest.Gadget](func(g quarrytest.Gadget) (string, error) {
			tag := hex.EncodeToString([]byte(g.Name))
			return tag, nil
		})
		owned := routesWith(t, exchange.WithTagger[quarrytest.Gadget](own))
		etag := get(t, owned, nil).Header.ETag
		assert.Equal(t, `"`+hex.EncodeToString([]byte("masked"))+`"`, etag, "the application's tag of the row")
		res = servePatch(t, owned, "g1", etag, `{"name":"owned"}`)
		require.Equal(t, http.StatusOK, res.Status, "%#v", res.Body)
		assert.Equal(t, `"`+hex.EncodeToString([]byte("owned"))+`"`, res.Header.ETag)
		res = servePatch(t, owned, "g1", etag, `{"name":"stale"}`)
		requireProblem(t, res, http.StatusPreconditionFailed, client.CodePreconditionFailed)

		untagged := routesWith(t)
		assert.Empty(t, get(t, untagged, nil).Header.ETag, "routes with no tagger send no ETag")
		res = servePatch(t, untagged, "g1", etag, `{"name":"stale"}`)
		requireProblem(t, res, http.StatusPreconditionFailed, client.CodePreconditionFailed)
		assert.Equal(t, "owned", gadget(t, r, "g1").Name, "the refused write wrote nothing")
		res = servePatch(t, untagged, "g1", "*", `{"name":"any"}`)
		require.Equal(t, http.StatusOK, res.Status, "%#v", res.Body)
		assert.Equal(t, "any", gadget(t, r, "g1").Name)

		res = servePatch(t, digested, "zz", "*", `{"name":"none"}`)
		requireProblem(t, res, http.StatusNotFound, client.CodeNotFound)

		restore := func(id string, header textproto.MIMEHeader) exchange.Response {
			req := exchange.Request{Method: http.MethodPost, Params: []string{id}, Header: header}
			restored := serveRoute(t, digested, "{id}/restore", req)
			return restored
		}
		tagged := textproto.MIMEHeader{"If-Match": {written}}
		for _, id := range []string{"g1", "g3"} {
			requireProblem(t, restore(id, tagged), http.StatusPreconditionFailed, client.CodePreconditionFailed)
		}
		_, err = r.Get(t.Context(), nil, quarry.Key{"g3"}, quarry.Scope{Tenant: "t1"})
		require.ErrorIs(t, err, quarry.ErrNotFound, "the refused restore restored nothing")
		for _, id := range []string{"zz", "h1"} {
			requireProblem(t, restore(id, tagged), http.StatusNotFound, client.CodeNotFound)
			requireProblem(t, restore(id, textproto.MIMEHeader{"If-None-Match": {"*"}}), http.StatusNotFound, client.CodeNotFound)
		}
	})
}

// weighedItem is a versioned row whose weight a column of floats may hold
// as an infinity, which JSON has no number for.
type weighedItem struct {
	ID      string  `json:"id"      db:"id"      quarry:"filter,sort"`
	Name    string  `json:"name"    db:"name"    quarry:"patch"`
	Weight  float64 `json:"weight"  db:"weight"  quarry:"server"`
	Version int64   `json:"version" db:"version" quarry:"filter"`
}

// unencodableAnswersCarryNoTag: a stored row JSON cannot carry is the
// application's failure to answer, on a get, a HEAD, a list and a write,
// and that answer carries none of the row's: no ETag, which a client would
// send back as the state of a row it never received, no Vary, no caching.
// What the application set itself stays, and a row JSON can carry beside it
// is answered with its tag.
func unencodableAnswersCarryNoTag(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		table := sqlTable{name: "weighed_items", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id"), column[string]("name"), column[float64]("weight"), column[int64]("version"),
		}}
		b.load(t, db, table, [][]any{{"w1", "endless", math.Inf(1), int64(1)}, {"w2", "light", 0.5, int64(1)}})
		r, err := quarry.New[weighedItem](p, "weighed_items", quarry.VersionColumn("version"))
		require.NoError(t, err)
		version, err := rowtag.Version(r)
		require.NoError(t, err)
		routes, err := exchange.Routes(r, func(context.Context, exchange.Request) (quarry.Scope, error) {
			return quarry.Scope{}, nil
		}, exchange.WithTagger[weighedItem](version))
		require.NoError(t, err)

		var failures []error
		binding, err := quarryhttp.New(quarryhttp.WithCodec(exchangetest.HexJSON),
			quarryhttp.WithErrorHandler(func(w http.ResponseWriter, _ *http.Request, err error) {
				failures = append(failures, err)
				w.WriteHeader(http.StatusInternalServerError)
			}))
		require.NoError(t, err)
		mux := http.NewServeMux()
		require.NoError(t, binding.Mount(mux, "/items", routes))
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-Id", "r1")
			w.Header().Set("Vary", "Origin")
			mux.ServeHTTP(w, r)
		})
		send := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/merge-patch+json")
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			return w
		}

		w := send(http.MethodGet, "/items/w2", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, `"1"`, w.Header().Get("ETag"))
		for _, request := range []struct{ method, path, body string }{
			{http.MethodGet, "/items/w1", ""},
			{http.MethodHead, "/items/w1", ""},
			{http.MethodGet, "/items", ""},
			{http.MethodPatch, "/items/w1", `{"name":"renamed"}`},
		} {
			failures = nil
			w = send(request.method, request.path, request.body)
			assert.Equal(t, http.StatusInternalServerError, w.Code, "%s %s", request.method, request.path)
			assert.Equal(t, http.Header{"X-Request-Id": {"r1"}, "Vary": {"Origin"}}, w.Header(), "%s %s", request.method, request.path)
			require.Len(t, failures, 1, "%s %s", request.method, request.path)
			require.ErrorContains(t, failures[0], "unsupported value: +Inf", "%s %s", request.method, request.path)
		}
	})
}

// ifMatch is a patch request under If-Match naming etag.
func ifMatch(etag string) exchange.Request {
	req := exchange.Request{Method: http.MethodPatch, Header: textproto.MIMEHeader{"If-Match": {etag}}}
	return req
}

// renaming is Conditional's write of the name of the row of id.
func renaming(t *testing.T, r *quarry.Resource[quarrytest.Gadget], id, name string) func(context.Context, *quarry.Resource[quarrytest.Gadget]) (quarry.UpdateResult[quarrytest.Gadget], error) {
	t.Helper()
	renamed := gadgetPatch(t, r, `{"name":"`+name+`"}`)
	write := func(ctx context.Context, in *quarry.Resource[quarrytest.Gadget]) (quarry.UpdateResult[quarrytest.Gadget], error) {
		res, err := in.Update(ctx, renamed, quarry.ByID(id), quarry.Scope{Tenant: "t1"})
		return res, err
	}
	return write
}

// serveRoute is the answer of the route of routes that serves req's method
// at path, which must answer it rather than leave it to the application.
func serveRoute(t *testing.T, routes []exchange.Route, path string, req exchange.Request) exchange.Response {
	t.Helper()
	at := slices.IndexFunc(routes, func(r exchange.Route) bool {
		matched := r.Method == req.Method && r.Path == path
		return matched
	})
	require.GreaterOrEqual(t, at, 0, "no route %s %q", req.Method, path)
	res, err := routes[at].Serve(t.Context(), req)
	require.NoError(t, err)
	return res
}

// servePatch is the answer to a merge patch of the row of id under
// If-Match naming etag.
func servePatch(t *testing.T, routes []exchange.Route, id, etag, body string) exchange.Response {
	t.Helper()
	res := servePatchUnder(t, routes, id, textproto.MIMEHeader{"If-Match": {etag}}, body)
	return res
}

// servePatchUnder is the answer to a merge patch of the row of id sent
// with header.
func servePatchUnder(t *testing.T, routes []exchange.Route, id string, header textproto.MIMEHeader, body string) exchange.Response {
	t.Helper()
	req := exchange.Request{
		Method: http.MethodPatch, Params: []string{id}, Header: header,
		Media: "application/merge-patch+json", Body: strings.NewReader(body),
	}
	res := serveRoute(t, routes, "{id}", req)
	return res
}

// requireProblem requires res to be the problem of code, answered status.
func requireProblem(t *testing.T, res exchange.Response, status int, code client.Code) {
	t.Helper()
	problem, ok := res.Body.(client.Error)
	require.True(t, ok, "a problem answer: %#v", res.Body)
	assert.Equal(t, status, res.Status)
	assert.Equal(t, code, problem.Code)
}

// rowTagsDigestWhatTheScopeRelates: Digest reads the keys of a
// policy-scoped relation the scope's policy admits, so one row's tag
// differs between scopes that may relate different targets and agrees
// between scopes that relate the same. A scope with no policy for the
// relation's targets gets no tag: the read is refused.
func rowTagsDigestWhatTheScopeRelates(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadRelations(t, b)
		devices := quarrytest.RelationResources(t, p).Devices
		ctx := t.Context()
		digest, err := rowtag.Digest(devices)
		require.NoError(t, err)
		typesWhere := func(constraint *filter.PolicyConstraint) quarry.Scope {
			scope := quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
				"device_types": {Constraints: []*filter.PolicyConstraint{constraint}},
			}}
			return scope
		}
		tagIn := func(t *testing.T, scope quarry.Scope) (string, error) {
			t.Helper()
			row, getErr := devices.Get(ctx, nil, quarry.Key{"d1"}, scope)
			require.NoError(t, getErr)
			tag, tagErr := exchange.Tag(ctx, devices, scope, digest, row.Item)
			return tag, tagErr
		}

		// d1 shares pt, the platform's type, and t2x, t2's.
		sharedAndOwn, err := tagIn(t, quarrytest.RelationScopeT1())
		require.NoError(t, err)
		platform, err := tagIn(t, typesWhere(&filter.PolicyConstraint{Field: "tenant_id", Operator: filter.OpNull}))
		require.NoError(t, err)
		own, err := tagIn(t, typesWhere(&filter.PolicyConstraint{Field: "tenant_id", Operator: filter.OpEq, Value: "t1"}))
		require.NoError(t, err)
		assert.Equal(t, sharedAndOwn, platform, "both scopes relate d1 to pt alone")
		assert.NotEqual(t, sharedAndOwn, own, "t1's own types are none of d1's")

		_, err = tagIn(t, quarry.Scope{Tenant: "t1"})
		require.ErrorIs(t, err, filter.ErrRelatedPolicyRequired)
	})
}
