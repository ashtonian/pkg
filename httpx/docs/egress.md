# Egress policy

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md#base-transport)

Enable `transport.WithEgressPolicy` when a client accepts untrusted destination URLs.
It refuses internal addresses immediately before socket connection, after DNS
resolution, including connections initiated by redirects. It is opt-in; a
standard base transport retains ordinary Go networking behavior.

```go
policy := transport.NewEgressPolicy()
base, err := transport.New(transport.WithEgressPolicy(policy))
if err != nil {
	return err
}
client := &http.Client{Transport: base, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
```

`transport.NewEgressPolicy(allow ...netip.Prefix)` creates an immutable policy. It rejects
invalid, unspecified, loopback, private, link-local, multicast, CGNAT
(`100.64.0.0/10`), `0.0.0.0/8`, limited broadcast and IPv6 site-local addresses.
It also rejects `168.63.129.16`, which looks public but reaches
[Azure's platform services](https://learn.microsoft.com/azure/virtual-network/what-is-ip-address-168-63-129-16)
from an Azure virtual machine.
IPv4-mapped IPv6 is checked as IPv4. Explicit trusted prefixes may allow those
addresses; treat the prefixes as operator configuration, never request input.
Invalid prefixes grant no access.

`policy.Refuse(prefixes ...netip.Prefix)` returns a policy that refuses those too,
whatever the first one trusts: the operator's own public networks, or a block the
registries call reachable that only leads to a relay or a service of the local
network, such as `192.0.0.9/32` and `192.88.99.0/24`. `transport.New` returns
`ErrInvalidConfig` for an invalid one.

`Permits(netip.Addr)` checks an address. `CheckURL(string)` validates an absolute
HTTP(S) URL without userinfo and checks literal IPs; it does not resolve a
hostname. Use it for early input feedback while retaining the guarded transport
for DNS and redirects. Error text contains no URL path, userinfo or query.

## Dialers and proxies

`transport.WithDialer` preserves a custom `net.Resolver`, dial timeout, local address and
control hook. The constructor copies the dialer and installs policy checks in
`ControlContext`; every candidate address is checked immediately before connect.
An answer set containing refused and allowed addresses can still connect to an
allowed address. No separate pre-resolution result can become stale before dial.
Existing `ControlContext` or `Control` runs only after the policy permits the IP.

The policy is applied after all base options, so option order cannot remove it.
`transport.WithTransportSettings` exposes other standard transport fields, but guarded
bases reject custom `DialContext`, `DialTLSContext` and `DialTLS` functions:
those alternate paths would bypass the check. Configure dial behavior through
`transport.WithDialer`. Do not mutate a constructed transport's dial/proxy fields.

The environment's proxies are ignored with this policy, and so is one set through
`transport.WithTransportSettings`: such a proxy resolves the destination itself, and
nothing here would check what it reaches. A `NewClient` configuration
combining `WithTransport` and a base egress policy returns `ErrInvalidConfig`;
construct the guarded base explicitly and inject that transport instead.

### Behind an egress proxy

Where the only way out is an HTTP proxy, name it with `transport.WithEgressProxy`:

```go
policy := transport.NewEgressPolicy()
proxy, err := url.Parse("http://agent:secret@proxy.example.com:3128")
if err != nil {
	return err
}
base, err := transport.New(transport.WithEgressPolicy(policy), transport.WithEgressProxy(proxy))
if err != nil {
	return err
}
```

- **The policy still decides.** The transport resolves the destination, checks each
  address, and asks the proxy for a tunnel (`CONNECT`) to one that passed, never to the
  name. A refused destination fails with `ErrDestinationRefused` before the proxy hears
  of it. When the proxy cannot reach an address, the next permitted one is tried.
- **The proxy must allow `CONNECT`** to every port the destinations use, port 80
  included: an `http` request goes through a tunnel too. It sees addresses and ports. A
  proxy that allows destinations by name refuses these tunnels.
- **This host must resolve the destinations.** A network where only the proxy has DNS
  cannot use this option.
- **The proxy's address is not checked.** Its URL is operator configuration, `http` or
  `https`. User information in it is sent to the proxy as Basic credentials and appears
  in no error. `ProxyConnectHeader`, set through `transport.WithTransportSettings`, adds
  headers to each `CONNECT`.
- **The dialer** set through `transport.WithDialer` connects to the proxy, and its control
  hook sees the proxy's address. Its timeout, 30 seconds when it has none, bounds a
  connection from the lookup to the open tunnel.

## Failures and limits

Match `transport.ErrDestinationRefused` with `errors.Is`. Retry and circuit transports
exclude it before custom classifiers: refusal is local policy, not origin
health. A cache may still serve a permitted stored response without connecting.
Observe the request's error or logging layer; this policy emits no global logs.

This is an address policy, not a hostname/port allowlist, application authorization
or protection from a public gateway that itself accesses internal resources.
Keep TLS verification, credential origin binding and the application's redirect
policy. Trusted CIDRs deliberately widen network access. Reuse one policy across
clients with the same trust boundary and build separate clients for different
network permissions.
