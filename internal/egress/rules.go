// Package egress decides what a browser the engine starts may reach, and enforces it where a page can't get at it.
//
// There are two parts. Rules is what the browser itself is told to refuse: a request by its method, a page load or a
// WebSocket by where it goes, and a path the target's block list names. The bidi package loads the rules into the
// browser's own process, so they cover requests that WebDriver BiDi never reports, such as those of a shared worker.
// Proxy carries every connection the browser makes. It looks up each name itself, checks the address, and connects to
// the address it checked.
package egress

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/dummy-run/dummy-run/internal/policy"
)

// Scope is a set of destinations.
type Scope struct {
	// Any is every destination.
	Any bool `json:"any"`
	// Origins are scheme://host:port, in lower case, with the port always given.
	Origins []string `json:"origins"`
	// Sites are host names. Each stands for itself and its subdomains, on any port.
	Sites []string `json:"sites"`
}

// Pattern is a request to refuse by method and address.
type Pattern struct {
	// Methods are upper case. None means every method.
	Methods []string `json:"methods"`
	// Hosts are the hosts it applies to.
	Hosts []string `json:"hosts"`
	// Regexp matches the whole address, ignoring case. It uses only what RE2 and JavaScript read the same way.
	Regexp string `json:"regexp"`
	// Prefix starts every address Regexp matches, after the host. Chrome limits the size of a pattern, and refuses
	// by this instead when Regexp is too big, which may refuse more.
	Prefix string `json:"prefix"`
}

// Rules is what the browser refuses by itself, before a request leaves it.
type Rules struct {
	// Writes is where a request with a method other than GET, HEAD or OPTIONS may go.
	Writes Scope `json:"writes"`
	// Pages is where a tab may load a page from. A frame is left to the request interception, which sees every one.
	Pages Scope `json:"pages"`
	// Sockets is where a WebSocket may connect. WebTransport is always refused.
	Sockets Scope `json:"sockets"`
	// Refuse lists requests to refuse whatever the scopes say.
	Refuse []Pattern `json:"refuse"`
}

// Config is everything a browser launch needs to know about what the browser may reach.
type Config struct {
	Rules Rules
	// Own says whether a connection goes to the target itself. Any other connection must go to a public address.
	Own func(scheme, host, port string) bool
	// Hosts are the target's own hosts. The proxy looks them up as it starts, to learn which are internal, so a
	// public one that later resolves to an internal address (DNS rebinding) is refused.
	Hosts []string
	// Nearby is for a sweep, which has no list of hosts. It lets the pages load from other internal hosts too, as long
	// as every one of Hosts is internal. When one is public, none of them may reach an internal address.
	Nearby bool
	// Request decides a request the proxy can read in full: plain HTTP, or a WebSocket without TLS, whose scheme is
	// ws. It returns why the request is refused, or nothing.
	Request func(method, rawURL string) string
	// Lookup resolves names. Nil uses the system resolver with a short cache.
	Lookup policy.LookupFunc
	// Upstream picks the proxy to go through for an address, or nil to connect directly. Nil reads the usual
	// environment variables.
	Upstream func(*url.URL) (*url.URL, error)
}

// ForTarget is the config for a run on a target. forwarded says whether a write the policy would refuse is the
// sign-in request it made an exception for; nil means none is.
func ForTarget(t policy.Target, forwarded func(method, rawURL string) bool) *Config {
	origins := targetOrigins(t)
	hosts := targetHosts(t)
	own := Scope{Origins: origins}
	r := Rules{Pages: own, Sockets: own, Refuse: targetPatterns(t, hosts)}
	if !t.ReadOnly {
		r.Writes = own
	}
	return &Config{
		Rules: r,
		Own:   t.OriginAllowed,
		Hosts: hosts,
		Request: func(method, rawURL string) string {
			if forwarded != nil && forwarded(method, rawURL) {
				return ""
			}
			if v := t.DecideRequest(method, rawURL, policy.Subresource); v != policy.Allow {
				return v.String()
			}
			return ""
		},
		Lookup: t.Lookup,
	}
}

// ForSites is the config for a sweep of the given pages: reads only, and WebSockets only to the pages' own sites.
func ForSites(rawURLs []string) *Config {
	var hosts, sites []string
	for _, raw := range rawURLs {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			continue
		}
		h := normHost(u.Hostname())
		hosts = appendNew(hosts, h)
		sites = appendNew(sites, siteOf(h))
	}
	sockets := Scope{Sites: sites}
	return &Config{
		Rules:  Rules{Pages: Scope{Any: true}, Sockets: sockets},
		Own:    func(_, host, _ string) bool { return slices.Contains(hosts, normHost(host)) },
		Hosts:  hosts,
		Nearby: true,
		Request: func(method, rawURL string) string {
			if !Reads(method) {
				return policy.BlockWrite.String()
			}
			if u, err := url.Parse(rawURL); err != nil || (u.Scheme == "ws" && !sockets.Has(u)) {
				return policy.BlockHost.String()
			}
			return ""
		},
	}
}

// Anything is a config that refuses nothing. It is for tests of the browser protocol itself.
func Anything() *Config {
	all := Scope{Any: true}
	return &Config{
		Rules:   Rules{Writes: all, Pages: all, Sockets: all},
		Own:     func(string, string, string) bool { return true },
		Request: func(string, string) string { return "" },
	}
}

// Reads reports whether a method only reads.
func Reads(method string) bool {
	switch strings.ToUpper(method) {
	case "GET", "HEAD", "OPTIONS":
		return true
	}
	return false
}

// Empty reports whether the scope holds nothing.
func (s Scope) Empty() bool { return !s.Any && len(s.Origins) == 0 && len(s.Sites) == 0 }

// Has reports whether the scope holds an address.
func (s Scope) Has(u *url.URL) bool {
	if s.Any {
		return true
	}
	host := normHost(u.Hostname())
	for _, site := range s.Sites {
		if host == site || strings.HasSuffix(host, "."+site) {
			return true
		}
	}
	return slices.Contains(s.Origins, origin(u.Scheme, host, u.Port()))
}

func origin(scheme, host, port string) string {
	if port == "" {
		port = defaultPort(scheme)
	}
	return strings.ToLower(scheme) + "://" + net.JoinHostPort(normHost(host), port)
}

func defaultPort(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	}
	return ""
}

func normHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// siteOf is the domain a host's owner registered, such as example.co.uk for www.example.co.uk, or the host itself
// when it is an address or a name with no public suffix.
func siteOf(host string) string {
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return host
	}
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}
	return host
}

// targetHosts are the host names in allowed_hosts.
func targetHosts(t policy.Target) []string {
	var out []string
	for _, e := range t.AllowedHosts {
		if h, _ := policy.SplitEntry(e); h != "" {
			out = appendNew(out, h)
		}
	}
	return out
}

// targetOrigins lists every origin policy.Target.OriginAllowed accepts, so the two can't disagree.
func targetOrigins(t policy.Target) []string {
	ports := []string{"80", "443"}
	if u, err := url.Parse(t.BaseURL); err == nil && u.Port() != "" {
		ports = appendNew(ports, u.Port())
	}
	for _, e := range t.AllowedHosts {
		if _, p := policy.SplitEntry(e); p != "" {
			ports = appendNew(ports, p)
		}
	}
	var out []string
	for _, h := range targetHosts(t) {
		for _, scheme := range []string{"http", "https", "ws", "wss"} {
			for _, p := range ports {
				// An address's host has no brackets, and the policy compares it as it stands.
				if t.OriginAllowed(scheme, strings.Trim(h, "[]"), p) {
					out = append(out, origin(scheme, h, p))
				}
			}
		}
	}
	return out
}

// encodedPlain matches an address whose path spells a letter, digit, "-", "." , "_" or "~" as a percent code. No
// browser writes one that way itself, and a server reads it as the plain character.
const encodedPlain = `^[a-z]+://[^/?#]*/[^?#]*%(2[de]|3[0-9]|4[1-9a-f]|5[0-9af]|6[1-9a-f]|7[0-9ae])`

// targetPatterns turns the target's block list and sign-out paths into patterns the browser can match.
func targetPatterns(t policy.Target, hosts []string) []Pattern {
	var out []Pattern
	every, methods := false, []string(nil)
	if t.Block != nil {
		for _, r := range t.Block.Requests {
			re, prefix := pathRegexp(r.Path)
			p := Pattern{Hosts: hosts, Regexp: re, Prefix: prefix}
			if r.Method == "" {
				every = true
			} else {
				p.Methods = []string{strings.ToUpper(r.Method)}
				methods = appendNew(methods, p.Methods[0])
			}
			out = append(out, p)
		}
	}
	if every {
		methods = nil
	}
	if every || len(methods) > 0 {
		// The interception decodes a path before it compares it. A pattern can't, so a request that hides a plain
		// character behind a percent code is refused as it stands, for each method the list names.
		out = append(out, Pattern{Methods: methods, Hosts: hosts, Regexp: encodedPlain, Prefix: "/"})
	}
	if t.Signin != nil {
		for _, p := range t.Signin.BlockPaths {
			p = (&url.URL{Path: strings.TrimSuffix(p, "/")}).EscapedPath()
			out = append(out, Pattern{Hosts: hosts, Regexp: `^[a-z]+://[^/?#]*` + regexp.QuoteMeta(p) + `/?([?#]|$)`, Prefix: p})
		}
	}
	return out
}

// pathRegexp turns a block list path into a pattern for a whole address, and the part of the path before its first
// wildcard.
func pathRegexp(p string) (re, prefix string) {
	var b strings.Builder
	b.WriteString(`^[a-z]+://[^/?#]*`)
	prefix = "/"
	open := true
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if s == "" {
			continue
		}
		b.WriteString(`/+`)
		if s == "**" && i == len(segs)-1 {
			b.WriteString(`[^?#]*[^?#/][^?#]*`)
			break
		}
		if open && strings.ContainsAny(s, `*?[\`) {
			open = false
		}
		if open {
			prefix = path.Join(prefix, s)
		}
		b.WriteString(segmentRegexp(s))
	}
	b.WriteString(`/*([?#]|$)`)
	return b.String(), prefix
}

// escaped is one character of an address written as percent codes, up to four of them in UTF-8.
const escaped = `(%[0-9a-f][0-9a-f]){1,4}`

// literal matches one byte of a path, written as it is or as a percent code. A letter, digit, "-", ".", "_" or "~" is
// matched only as it is, since encodedPlain refuses the other way.
func literal(c byte) string {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '~' {
		return string(c)
	}
	if c == '.' {
		return `\.`
	}
	code := fmt.Sprintf("%%%02x", c)
	if c >= 0x80 || c <= ' ' {
		return code
	}
	return "(" + regexp.QuoteMeta(string(c)) + "|" + code + ")"
}

// segmentRegexp turns one path.Match segment into a pattern. A segment is never empty. Where the two can't agree on
// a character that is written as percent codes, the pattern matches more.
func segmentRegexp(s string) string {
	if s == "*" {
		return `[^/?#]+`
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '*':
			b.WriteString(`[^/?#]*`)
		case '?':
			b.WriteString(`([^/?#%]|` + escaped + `)`)
		case '\\':
			i++
			if i < len(s) {
				b.WriteString(literal(s[i]))
			}
		case '[':
			end := i + 1
			for end < len(s) && s[end] != ']' {
				if s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(s) {
				b.WriteString(regexp.QuoteMeta(s[i:]))
				return b.String()
			}
			b.WriteString(`(` + s[i:end+1] + `|` + escaped + `)`)
			i = end
		default:
			b.WriteString(literal(c))
		}
	}
	return b.String()
}
