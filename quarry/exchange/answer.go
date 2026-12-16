package exchange

import (
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// The statuses the answers send.
const (
	statusOK          = 200
	statusCreated     = 201
	statusNoContent   = 204
	statusNotModified = 304
	statusServerError = 500
)

// answerHeader is a response's header fields with what req's preferences
// set (Vary: Prefer, Preference-Applied), for a route that applies return=
// when write.
func answerHeader(req Request, write bool) (ResponseHeader, preferences) {
	var h ResponseHeader
	p := readPreferences(req, write)
	p.apply(&h)
	return h, p
}

// Found answers a read of one row: 200 with row, a value whose JSON is
// the row (a quarry.Row, a masked row), and its ETag when etag is not "";
// 304 with no body when If-None-Match names etag or is "*"; and 412 E2094
// when If-Match names neither etag nor "*", as RFC 9110 §13.2.2 evaluates
// them for a row that exists. A malformed If-Match is E2067.
func Found(req Request, row any, etag string) Response {
	h, _ := answerHeader(req, false)
	h.ETag = etag
	res := evaluated(req, h, etag, Response{Status: statusOK, Header: h, Body: row})
	return res
}

func answerList(req Request, tenant string, page any) (Response, error) {
	h, _ := answerHeader(req, false)
	if req.Method == "QUERY" {
		h.CacheControl = perRequestCaching
		h.AcceptQuery = []string{httpjson.MediaType}
		var result QueryResult
		var err error
		if req.EncodeQuery == nil {
			result.Media = httpjson.MediaType
			result.Data, err = httpjson.Encode(page)
		} else {
			result, err = req.EncodeQuery(page)
			page = result
		}
		if err != nil {
			err = fmt.Errorf("encoding QUERY result: %w", err)
			return Response{}, err
		}
		if result.Media == "" {
			refused := Response{Status: 406, Header: h}
			return refused, nil
		}
		// Recompute under the current policy before comparing validators.
		digest := sha256.New()
		prefix := fmt.Sprintf("%q %q %q ", req.Collection, tenant, result.Media)
		digest.Write([]byte(prefix))
		digest.Write(result.Data)
		h.ETag = fmt.Sprintf(`"%x"`, digest.Sum(nil))
	}
	res := evaluated(req, h, h.ETag, Response{Status: statusOK, Header: h, Body: page})
	return res, nil
}

// evaluated is answer, the read of a target tagged etag, under req's
// preconditions: answer when they hold, otherwise 304 or 412 with h.
func evaluated(req Request, h ResponseHeader, etag string, answer Response) Response {
	p, err := readPreconditions(req)
	if err != nil {
		// readPreconditions refuses with E2067 alone, which is coded.
		refused, _ := problemFor(h, err)
		return refused
	}
	verdict := p.evaluate(req.Method, etag)
	switch verdict {
	case notModified:
		unmodified := Response{Status: statusNotModified, Header: h}
		return unmodified
	case failed:
		refused := problemWith(h, preconditionFailed())
		return refused
	}
	return answer
}

// answerCreate answers a create: 201 with {"created": [...]} (client.CreateAnswer),
// and for one row its ETag, etag, and when it created it its Location,
// location, each when not "". A create that names a conflict target
// (quarry.OnConflict, its result's Indexes set) answers {"created",
// "updated", "existing", "indexes"}, and is
// 201 only when it created every row it names: one that merged into or
// left an existing row created none of it, so it is 200. Under Prefer:
// return=minimal a 201 has no body and a 200 is 204, the Location and ETag
// still sent. A create of no rows, an empty batch, made nothing, which 201
// would claim it did (RFC 9110 §15.3.2): it is 200 with {"created": []},
// or 204 under return=minimal.
func answerCreate[T any](req Request, res quarry.CreateResult[T], location, etag string) Response {
	h, p := answerHeader(req, true)
	rows := len(res.Created) + len(res.Updated) + len(res.Existing)
	if rows == 1 {
		h.ETag = etag
	}
	if rows == 1 && len(res.Created) == 1 {
		h.Location = location
	}
	status := statusCreated
	if len(res.Created) == 0 || len(res.Created) < rows {
		status = statusOK
	}
	if p.minimal {
		if status == statusOK {
			status = statusNoContent
		}
		minimal := Response{Status: status, Header: h}
		return minimal
	}
	body := client.CreateAnswer[T]{Created: res.Created}
	if res.Indexes != nil {
		body.Updated, body.Existing = res.Updated, res.Existing
		body.Indexes = &client.CreateIndexes{Created: res.Indexes.Created, Updated: res.Indexes.Updated, Existing: res.Indexes.Existing}
	}
	created := Response{Status: status, Header: h, Body: body}
	return created
}

// answerUpdate answers a write that leaves its rows in place, a patch, a
// replace or a restore: 200 with {"updated": [...], "failed": [...]}
// (client.PatchAnswer), the rows as the write left them and, for a batch,
// the keys that matched none; and for one row its ETag, etag, when not "".
// Under Prefer: return=minimal it is 204 with no body, the ETag still
// sent.
func answerUpdate[T any](req Request, res quarry.UpdateResult[T], failed []client.Failure, etag string) Response {
	h, p := answerHeader(req, true)
	rows := slices.Concat(res.Changed, res.Unchanged)
	if len(rows) == 1 && len(failed) == 0 {
		h.ETag = etag
	}
	if p.minimal {
		minimal := Response{Status: statusNoContent, Header: h}
		return minimal
	}
	body := client.PatchAnswer[T]{Updated: rows, Failed: failed}
	updated := Response{Status: statusOK, Header: h, Body: body}
	return updated
}

// answerDelete answers a delete: 200 with {"deleted": [...], "failed": [...]}
// (client.DeleteAnswer), the rows as they were and, for a batch, the keys
// that matched none. A deleted row has no ETag. Under Prefer:
// return=minimal it is 204 with no body.
func answerDelete[T any](req Request, res quarry.DeleteResult[T], failed []client.Failure) Response {
	h, p := answerHeader(req, true)
	if p.minimal {
		minimal := Response{Status: statusNoContent, Header: h}
		return minimal
	}
	body := client.DeleteAnswer[T]{Deleted: res.Deleted, Failed: failed}
	deleted := Response{Status: statusOK, Header: h, Body: body}
	return deleted
}
