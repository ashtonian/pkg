// Package origin names the scheme, host and port of a URL (RFC 6454): the
// boundary a credential is bound to, and the unit httpx keeps a circuit
// breaker, a rate limit and a retry budget for.
package origin

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Origin is the scheme, host and port of a URL (RFC 6454): the boundary a
// credential is bound to. https://api.example.com and http://api.example.com
// are different origins, as are two ports on one host. The zero Origin
// matches no request.
type Origin struct {
	scheme string
	host   string // lower-case host joined with an explicit port
}

// Parse returns the origin of an absolute http or https URL. Any path,
// query or fragment is ignored; userinfo is rejected so a credential cannot
// hide in a binding. Errors never repeat the input, which may hold a
// credential: a rejected URL is described by its scheme and host at most.
func Parse(rawURL string) (Origin, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		urlErr, ok := errors.AsType[*url.Error](err)
		if ok {
			err = urlErr.Err // url.Error's text quotes the whole input
		}
		err = fmt.Errorf("origin: not a valid URL: %w", err)
		return Origin{}, err
	}
	if u.User != nil {
		err = fmt.Errorf("origin %s://%s: userinfo is not allowed", u.Scheme, u.Host)
		return Origin{}, err
	}
	o := Of(u)
	if o.IsZero() {
		err = fmt.Errorf("origin %s://%s: want an absolute http or https URL", u.Scheme, u.Host)
		return Origin{}, err
	}
	return o, nil
}

// Of returns the origin of u, or the zero Origin when u is nil, not
// http(s), or has no host.
func Of(u *url.URL) Origin {
	if u == nil {
		return Origin{}
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch scheme {
	case "http":
		if port == "" {
			port = "80"
		}
	case "https":
		if port == "" {
			port = "443"
		}
	default:
		return Origin{}
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return Origin{}
	}
	originOf := Origin{scheme: scheme, host: net.JoinHostPort(hostname, port)}
	return originOf
}

// IsZero reports whether o is the zero Origin.
func (o Origin) IsZero() bool {
	isZero := o == Origin{}
	return isZero
}

// String returns the origin as scheme://host:port.
func (o Origin) String() string {
	if o.IsZero() {
		return ""
	}
	s := o.scheme + "://" + o.host
	return s
}

// OfRequest accounts for virtual-host routing: URL.Host is the
// connection destination, while Request.Host is the authority sent to it.
// Both must match the binding before a provider's credentials are applied.
func OfRequest(req *http.Request) Origin {
	if req.URL == nil {
		return Origin{}
	}
	u := *req.URL
	if req.Host != "" {
		u.Host = req.Host
	}
	authorityOrigin := Of(&u)
	return authorityOrigin
}
