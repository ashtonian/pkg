package quarryhttp

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// Mount registers each of routes on router below path, the collection's
// path ("/api/devices"), or the path the schema routes sit under ("/api",
// or "" for the root), as "METHOD path/route.Path" with route.Path's
// parameters as ServeMux wildcards, each answered by Handler. A path that
// is neither "" nor absolute, or that ends in "/", is refused; a pattern
// that conflicts with one the router holds panics, as ServeMux.Handle
// does. A collection with QUERY gets OPTIONS discovery unless routes
// supply OPTIONS explicitly. CORS policy belongs to the application.
func (b *Binding) Mount(router Router, path string, routes []exchange.Route) error {
	if router == nil {
		err := errors.New("quarryhttp: Mount needs a router")
		return err
	}
	relative := path != "" && !strings.HasPrefix(path, "/")
	if relative || strings.HasSuffix(path, "/") {
		err := fmt.Errorf("quarryhttp: mount path %q is not absolute or ends in /", path)
		return err
	}
	var methods []string
	for _, route := range routes {
		if route.Path == "" {
			methods = append(methods, route.Method)
		}
		pattern := route.Method + " " + path
		if route.Path != "" {
			pattern += "/" + route.Path
		}
		router.Handle(pattern, b.Handler(route))
	}
	if slices.Contains(methods, "QUERY") && !slices.Contains(methods, http.MethodOptions) {
		if slices.Contains(methods, http.MethodGet) && !slices.Contains(methods, http.MethodHead) {
			methods = append(methods, http.MethodHead)
		}
		methods = append(methods, http.MethodOptions)
		slices.Sort(methods)
		allow := strings.Join(methods, ", ")
		discover := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			h := exchange.ResponseHeader{AcceptQuery: []string{httpjson.MediaType}}
			b.Send(w, r, exchange.Response{Status: http.StatusNoContent, Header: h})
		}
		router.Handle("OPTIONS "+path, http.HandlerFunc(discover))
	}
	return nil
}

// Handler answers route's requests: Read, then route.Serve, then Send. A
// request Read or the route refuses is answered with its problem
// (exchange.Problem); an error the route leaves to the application goes to
// the error handler; a server failure the route answered goes to the
// reporter beside its answer.
func (b *Binding) Handler(route exchange.Route) http.Handler {
	handler := func(w http.ResponseWriter, r *http.Request) {
		req, err := b.Read(r, route)
		if err != nil {
			b.refuse(w, r, err)
			return
		}
		res, err := route.Serve(r.Context(), req)
		if err != nil && res.Status == 0 {
			b.onError(w, r, err)
			return
		}
		if err != nil {
			b.reportError(r, err)
		}
		b.Send(w, r, res)
	}
	served := http.HandlerFunc(handler)
	return served
}

// refuse answers err, a request Read could not read: its problem when
// quarry codes it, the error going to the reporter beside a server
// failure's answer, and otherwise the error handler's answer.
func (b *Binding) refuse(w http.ResponseWriter, r *http.Request, err error) {
	problem, unanswered := exchange.Problem(err)
	if problem.Status == 0 {
		b.onError(w, r, unanswered)
		return
	}
	if unanswered != nil {
		b.reportError(r, unanswered)
	}
	b.Send(w, r, problem)
}
