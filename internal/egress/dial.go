package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
	xproxy "golang.org/x/net/proxy"

	"github.com/dummy-run/dummy-run/internal/policy"
)

// refusedError is a connection the rules don't allow, as opposed to one that failed.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return "egress: refused: " + e.reason }

const (
	reasonInternal = "a private or local address"
	reasonMetadata = "a cloud metadata address"
	reasonMoved    = "the host now resolves to a private or local address"
	reasonMovedOut = "the host resolved to a private or local address, and now to a public one"
)

// metadata are addresses where a cloud machine reads its own identity, outside the link-local range that is refused
// as a whole: AWS over IPv6, Azure's host, Alibaba Cloud and Oracle Cloud.
var metadata = []net.IP{net.ParseIP("fd00:ec2::254"), net.ParseIP("168.63.129.16"), net.ParseIP("100.100.100.200"), net.ParseIP("192.0.0.192")}

func isMetadata(ip net.IP) bool {
	if v4 := policy.EmbeddedIPv4(ip); v4 != nil {
		ip = v4
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	return slices.ContainsFunc(metadata, ip.Equal)
}

// resolver turns a host into the addresses the browser may connect to.
type resolver struct {
	cfg    Config
	lookup policy.LookupFunc
	mu     sync.Mutex
	// kinds says, for each of the target's own hosts, whether it was internal when it was first looked up.
	kinds map[string]bool
}

func newResolver(cfg Config) *resolver {
	r := &resolver{cfg: cfg, lookup: cfg.Lookup, kinds: map[string]bool{}}
	if r.lookup == nil {
		r.lookup = policy.LookupHost
	}
	for _, h := range cfg.Hosts {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r.internal(ctx, h)
		}()
	}
	return r
}

// InternalHost reports whether every address a host has is internal, and whether that is known. A nil lookup uses the
// system resolver.
func InternalHost(ctx context.Context, lookup policy.LookupFunc, host string) (internal, known bool) {
	host = normHost(host)
	if ip := net.ParseIP(host); ip != nil {
		return policy.InternalIP(ip), true
	}
	if policy.InternalName(host) {
		return true, true
	}
	if lookup == nil {
		lookup = policy.LookupHost
	}
	ips, err := lookup(ctx, host)
	if err != nil || len(ips) == 0 {
		return false, false
	}
	return allInternal(ips), true
}

func allInternal(ips []net.IP) bool {
	return !slices.ContainsFunc(ips, func(ip net.IP) bool { return !policy.InternalIP(ip) })
}

// internal reports whether one of the target's own hosts was internal when it was first looked up. A lookup that
// fails isn't kept, so the next connection asks again.
func (r *resolver) internal(ctx context.Context, host string) (internal, known bool) {
	host = normHost(host)
	r.mu.Lock()
	internal, known = r.kinds[host]
	r.mu.Unlock()
	if known {
		return internal, true
	}
	if internal, known = InternalHost(ctx, r.lookup, host); known {
		internal = r.keep(host, internal)
	}
	return internal, known
}

// keep records whether an own host is internal, unless that is known already, and returns what is known.
func (r *resolver) keep(host string, internal bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if was, known := r.kinds[host]; known {
		return was
	}
	r.kinds[host] = internal
	return internal
}

// inside reports whether every page of a sweep is on an internal host, so the sweep may reach internal addresses. One
// public host is enough to lose that, since its pages would get it too. A host that can't be looked up has no page to
// load, so it doesn't count.
func (r *resolver) inside(ctx context.Context) bool {
	if !r.cfg.Nearby {
		return false
	}
	some := false
	for _, h := range r.cfg.Hosts {
		internal, known := r.internal(ctx, h)
		if known && !internal {
			return false
		}
		some = some || internal
	}
	return some
}

// addresses looks a host up and returns the addresses a connection may use. It refuses the rest.
func (r *resolver) addresses(ctx context.Context, scheme, host, port string) ([]net.IP, error) {
	host = normHost(host)
	own := r.cfg.Own(scheme, host, port)
	// A run's own host may be internal. In a sweep that depends on the other pages as well.
	mayBeInternal := func() bool { return own && !r.cfg.Nearby || r.inside(ctx) }
	if ip := net.ParseIP(host); ip != nil {
		switch {
		case !policy.InternalIP(ip) && !isMetadata(ip), own && mayBeInternal():
			return []net.IP{ip}, nil
		case isMetadata(ip):
			return nil, &refusedError{reasonMetadata}
		case mayBeInternal():
			return []net.IP{ip}, nil
		}
		return nil, &refusedError{reasonInternal}
	}
	if policy.InternalName(host) && !mayBeInternal() {
		return nil, &refusedError{reasonInternal}
	}
	ips, err := r.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	internalOK := false
	if own && len(ips) > 0 {
		was := r.keep(host, policy.InternalName(host) || allInternal(ips))
		if r.cfg.Nearby && was && !policy.InternalName(host) && !allInternal(ips) {
			// Its pages now come from outside, and the sweep may reach internal addresses.
			return nil, &refusedError{reasonMovedOut}
		}
		internalOK = was && mayBeInternal()
	} else if !own {
		internalOK = mayBeInternal()
	}
	var out []net.IP
	why := ""
	for _, ip := range ips {
		switch {
		case isMetadata(ip):
			why = reasonMetadata
		case policy.InternalIP(ip) && !internalOK:
			why = reasonInternal
			if own && !r.cfg.Nearby {
				why = reasonMoved
			}
		default:
			out = append(out, ip)
		}
	}
	// A host outside the target must be public at every address it has. One that mixes the two is trying something.
	if len(out) == 0 && why != "" || why != "" && !own {
		return nil, &refusedError{why}
	}
	if len(out) == 0 {
		return nil, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	return out, nil
}

// permit is the check for a connection another proxy will make. That proxy looks the name up itself, so an own host
// that this machine can't resolve is left to it.
func (r *resolver) permit(ctx context.Context, scheme, host, port string) error {
	_, err := r.addresses(ctx, scheme, host, port)
	if _, refused := err.(*refusedError); refused || err != nil && !r.cfg.Own(scheme, host, port) { //nolint:errorlint // addresses returns it unwrapped
		return err
	}
	if err != nil && r.cfg.Nearby {
		// Nothing says this page is internal, so the sweep can't count as inside any more.
		r.keep(normHost(host), false)
	}
	return nil
}

// dial connects to a host at an address that was checked. When there are several it starts the next one a moment
// after the last, and keeps the first that answers.
func (r *resolver) dial(ctx context.Context, scheme, host, port string) (net.Conn, error) {
	ips, err := r.addresses(ctx, scheme, host, port)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	results := make(chan result, len(ips))
	d := net.Dialer{Timeout: 20 * time.Second}
	start := func(ip net.IP) {
		go func() {
			c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
			results <- result{c, err}
		}()
	}
	next, waiting := 0, 0
	var first error
	begin := func() {
		start(ips[next])
		next++
		waiting++
	}
	begin()
	for {
		var stagger <-chan time.Time
		if next < len(ips) {
			stagger = time.After(250 * time.Millisecond)
		}
		select {
		case res := <-results:
			waiting--
			if res.err == nil {
				// The rest are cancelled, and any that still connected is closed.
				go func(n int) {
					for range n {
						if late := <-results; late.c != nil {
							_ = late.c.Close()
						}
					}
				}(waiting)
				return res.c, nil
			}
			if first == nil {
				first = res.err
			}
			if next < len(ips) {
				begin()
			} else if waiting == 0 {
				return nil, first
			}
		case <-stagger:
			begin()
		}
	}
}

// connect opens the far side of a tunnel, directly or through the user's own proxy.
func (p *Proxy) connect(ctx context.Context, u *url.URL, host, port string) (net.Conn, error) {
	up, err := p.cfg.Upstream(u)
	if err != nil {
		return nil, err
	}
	// Whether TLS follows isn't known yet, so a host and port the target allows either way will do. inspect checks again.
	scheme := "https"
	if !p.cfg.Own(scheme, host, port) && p.cfg.Own("ws", host, port) {
		scheme = "ws"
	}
	if up == nil {
		return p.resolver.dial(ctx, scheme, host, port)
	}
	if err := p.resolver.permit(ctx, scheme, host, port); err != nil {
		return nil, err
	}
	target := net.JoinHostPort(strings.Trim(host, "[]"), port)
	switch up.Scheme {
	case "socks5", "socks5h":
		d, err := xproxy.FromURL(up, &net.Dialer{Timeout: 20 * time.Second})
		if err != nil {
			return nil, err
		}
		if cd, ok := d.(xproxy.ContextDialer); ok {
			return cd.DialContext(ctx, "tcp", target)
		}
		return d.Dial("tcp", target)
	case "http", "https":
		return connectThrough(ctx, up, target)
	}
	return nil, fmt.Errorf("egress: the proxy %s has a scheme this doesn't support", up.Redacted())
}

// connectThrough asks an HTTP proxy for a tunnel.
func connectThrough(ctx context.Context, up *url.URL, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: 20 * time.Second}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(up.Hostname(), portOf(up)))
	if err != nil {
		return nil, fmt.Errorf("egress: your proxy %s: %w", up.Redacted(), err)
	}
	if up.Scheme == "https" {
		c = tls.Client(c, &tls.Config{ServerName: up.Hostname(), MinVersion: tls.VersionTLS12})
	}
	if t, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(t)
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: http.Header{}}
	if up.User != nil {
		pw, _ := up.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(up.User.Username()+":"+pw)))
	}
	if err := req.Write(c); err != nil {
		_ = c.Close()
		return nil, err
	}
	// The far side doesn't speak until the browser does, so nothing after the reply is lost in the buffer.
	res, err := http.ReadResponse(bufio.NewReader(&oneByte{c}), req)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_ = c.Close()
		return nil, fmt.Errorf("egress: your proxy answered %s", res.Status)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// upstreamFromEnvironment reads HTTP_PROXY, HTTPS_PROXY and NO_PROXY, and ALL_PROXY for whichever of the first two is
// not set. A loopback address never goes through a proxy.
func upstreamFromEnvironment() func(*url.URL) (*url.URL, error) {
	cfg := httpproxy.FromEnvironment()
	all := os.Getenv("ALL_PROXY")
	if all == "" {
		all = os.Getenv("all_proxy")
	}
	if cfg.HTTPProxy == "" {
		cfg.HTTPProxy = all
	}
	if cfg.HTTPSProxy == "" {
		cfg.HTTPSProxy = all
	}
	return cfg.ProxyFunc()
}
