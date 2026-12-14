package exchangetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"net/url"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// Mount is a route table served below Prefix, as a binding mounts one: ""
// for the root, or a path that starts with "/" and does not end with one.
type Mount struct {
	Prefix string
	Routes []exchange.Route
}

// Router is a Binding over route tables with no HTTP stack: the contract
// alone. It routes a request by its method and its path's segments, a
// literal segment before a parameter as http.ServeMux ranks them; reads it
// as a binding must (each path parameter unescaped on its own, the
// collection's path as the client spelled it, the header fields, and, for
// a route that reads one, the body as it arrived with its Content-Type);
// and answers the route's Response in its encoding/json form. It speaks
// JSON alone. A request no route serves, an error a route leaves to the
// application and a failure a route reports are errors.
type Router struct {
	mounts []Mount
}

// NewRouter is a Router over mounts. It refuses a prefix that is not ""
// or absolute, or that ends in "/", and two routes of one method and path.
func NewRouter(mounts ...Mount) (*Router, error) {
	seen := map[string]bool{}
	for _, m := range mounts {
		if m.Prefix != "" && (!strings.HasPrefix(m.Prefix, "/") || strings.HasSuffix(m.Prefix, "/")) {
			err := fmt.Errorf("exchangetest: mount prefix %q is not \"\" or a path that starts with \"/\" and does not end with one", m.Prefix)
			return nil, err
		}
		for _, route := range m.Routes {
			pattern := route.Method + " " + joinPath(m.Prefix, route.Path)
			if seen[pattern] {
				err := fmt.Errorf("exchangetest: two routes serve %s", pattern)
				return nil, err
			}
			seen[pattern] = true
		}
	}
	r := &Router{mounts: slices.Clone(mounts)}
	return r, nil
}

// joinPath is the path a route of path serves below prefix.
func joinPath(prefix, path string) string {
	if path != "" {
		joined := prefix + "/" + path
		return joined
	}
	if prefix == "" {
		return "/"
	}
	return prefix
}

// errUnrouted is a request no route of the Router serves.
var errUnrouted = errors.New("exchangetest: no route serves the request")

// RoundTrip serves req by the route its method and path name.
func (r *Router) RoundTrip(ctx context.Context, req Sent) (Received, error) {
	route, collection, params, ok := r.match(req.Method, req.Path)
	if !ok {
		err := fmt.Errorf("%s %s: %w", req.Method, req.Path, errUnrouted)
		return Received{}, err
	}
	in := exchange.Request{
		Method:     req.Method,
		Collection: collection,
		Params:     params,
		Query:      req.Query,
		Header:     req.Header,
	}
	if in.Query == nil {
		in.Query = url.Values{}
	}
	// An empty body keeps its media type, as quarryhttp's Read keeps it.
	if route.BodyLimit > 0 {
		in.Media = req.Header.Get("Content-Type")
	}
	if route.BodyLimit > 0 && len(req.Body) > 0 {
		in.Body = bytes.NewReader(req.Body)
	}
	res, err := route.Serve(ctx, in)
	if err != nil && res.Status == 0 {
		err = fmt.Errorf("%s %s: the route left an error to the application: %w", req.Method, req.Path, err)
		return Received{}, err
	}
	if err != nil {
		err = fmt.Errorf("%s %s: the route answered %d and reported: %w", req.Method, req.Path, res.Status, err)
		return Received{}, err
	}
	got, err := received(res)
	if err != nil {
		err = fmt.Errorf("%s %s: %w", req.Method, req.Path, err)
		return Received{}, err
	}
	return got, nil
}

// received is res as a client receives it in JSON.
func received(res exchange.Response) (Received, error) {
	header := textproto.MIMEHeader{}
	for name, value := range res.Header.All() {
		header.Add(name, value)
	}
	got := Received{Status: res.Status, Header: header}
	if res.Body == nil {
		return got, nil
	}
	body, err := httpjson.Encode(res.Body)
	if err != nil {
		err = fmt.Errorf("encoding the answer: %w", err)
		return Received{}, err
	}
	header.Set("Content-Type", httpjson.MediaType)
	got.Body = body
	return got, nil
}

// match is the route of method that serves path, the collection's path as
// path spells it, and the route's parameters, unescaped; false for none.
// Of the routes that match, the one with the most literal segments wins.
func (r *Router) match(method, path string) (exchange.Route, string, []string, bool) {
	var (
		best       exchange.Route
		collection string
		params     []string
		literals   = -1
	)
	for _, m := range r.mounts {
		rest, ok := below(path, m.Prefix)
		if !ok {
			continue
		}
		for _, route := range m.Routes {
			if route.Method != method {
				continue
			}
			values, n, matched := matchSegments(route.Path, rest)
			if matched && n > literals {
				best, collection, params, literals = route, m.Prefix, values, n
			}
		}
	}
	found := literals >= 0
	return best, collection, params, found
}

// below is path less prefix and the slash after it; false when path is not
// prefix or below it.
func below(path, prefix string) (string, bool) {
	if path == prefix {
		return "", true
	}
	rest, ok := strings.CutPrefix(path, prefix+"/")
	return rest, ok
}

// matchSegments matches rest, a path's escaped segments below its mount,
// to routePath's: each literal equal, each parameter a non-empty segment,
// unescaped. It returns the parameters' values, the literals matched and
// whether rest matched.
func matchSegments(routePath, rest string) ([]string, int, bool) {
	if routePath == "" || rest == "" {
		matched := routePath == rest
		return nil, 0, matched
	}
	want := strings.Split(routePath, "/")
	got := strings.Split(rest, "/")
	if len(want) != len(got) {
		return nil, 0, false
	}
	var values []string
	literals := 0
	for i, segment := range want {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			value, err := url.PathUnescape(got[i])
			if err != nil || value == "" {
				return nil, 0, false
			}
			values = append(values, value)
			continue
		}
		if segment != got[i] {
			return nil, 0, false
		}
		literals++
	}
	return values, literals, true
}
