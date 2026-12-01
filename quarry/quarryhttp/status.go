package quarryhttp

import (
	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/httpstatus"
)

// Status is the HTTP status a code is answered with: 400 for a value the
// request cannot hold (a geometry, a UUID), 404 for a schema the registry
// lacks, 500 for one the server could not build, 409 for a replace body
// that contradicts the stored row, and 422 for every other code and for
// one quarry does not define. WriteError and the schema
// routes answer through it, so a handler that writes Body itself sends
// Status(quarry.Code(pe.Code)).
func Status(code quarry.Code) int {
	status := httpstatus.Of(code.String())
	return status
}
