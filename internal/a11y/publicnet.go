package a11y

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/dummy-run/dummy-run/internal/links"
)

// errPrivate is a redirect that leads to the machine the sweep runs on or the network around it.
var errPrivate = errors.New("a private address")

// guardLookup resolves a host name for guardedTransport, and guardDial makes its connections. Tests replace them.
var (
	guardLookup = net.DefaultResolver.LookupIPAddr
	guardDial   = (&net.Dialer{}).DialContext
)

// publicAddrs looks h up and returns its addresses, or errPrivate if any of them is private.
func publicAddrs(ctx context.Context, h string) ([]net.IPAddr, error) {
	if ip := net.ParseIP(h); ip != nil {
		if links.PrivateIP(ip) {
			return nil, fmt.Errorf("redirects to %w, %s", errPrivate, h)
		}
		return []net.IPAddr{{IP: ip}}, nil
	}
	ips, err := guardLookup(ctx, h)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s has no address", h)
	}
	for _, ip := range ips {
		if links.PrivateIP(ip.IP) {
			return nil, fmt.Errorf("redirects to %w, %s", errPrivate, h)
		}
	}
	return ips, nil
}

// guardedTransport connects to a host only at an address that isn't private, unless trusted says that the host and
// port are ones the sweep may reach anyway. The address is looked up once and the connection made to it, so a name
// can't pass the check and then resolve to a private address when the connection is made. Each checked address is
// tried in turn, as the standard dialer does. It uses no proxy, since a proxy would make the connection, and resolve
// the name, in place of this check.
func guardedTransport(trusted func(ctx context.Context, addr string) bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if trusted(ctx, addr) {
			return guardDial(ctx, network, addr)
		}
		ips, err := publicAddrs(ctx, h)
		if err != nil {
			return nil, err
		}
		var last error
		for _, ip := range ips {
			conn, err := guardDial(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, last
	}
	return t
}
