package egress

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// ChromeRule is one rule for Chrome's declarativeNetRequest API. Chrome applies the rules in its own process, to every
// request a page, a worker or a pop-up makes, so there is no moment when a request waits on the engine.
type ChromeRule struct {
	ID        int             `json:"id"`
	Priority  int             `json:"priority"`
	Action    ChromeAction    `json:"action"`
	Condition ChromeCondition `json:"condition"`
	// Fallback is the address filter to use when Chrome finds RegexFilter too big.
	Fallback string `json:"fallback,omitempty"`
}

// ChromeAction is what a rule does: block or allow.
type ChromeAction struct {
	Type string `json:"type"`
}

// ChromeCondition is what a rule matches.
type ChromeCondition struct {
	URLFilter      string   `json:"urlFilter,omitempty"`
	RegexFilter    string   `json:"regexFilter,omitempty"`
	RequestDomains []string `json:"requestDomains,omitempty"`
	RequestMethods []string `json:"requestMethods,omitempty"`
	ResourceTypes  []string `json:"resourceTypes,omitempty"`
}

// The priorities of the rules. A higher one wins, and an allow beats a block of the same priority.
const (
	chromeDefault = iota + 1 // the extension's own rules: no writes, no WebSockets
	chromeAllow              // what the scopes let through
	chromeRefuse             // the target's block list
	chromeSignin             // the sign-in request, while the engine signs in
)

// ChromeSigninRule is the ID of the rule that lets the sign-in request through.
const ChromeSigninRule = 1

// chromeTypes are every kind of request there is. A rule that names none skips page loads.
var chromeTypes = []string{"main_frame", "sub_frame", "stylesheet", "script", "image", "font", "object",
	"xmlhttprequest", "ping", "csp_report", "media", "websocket", "webtransport", "webbundle", "other"}

var chromeWrites = []string{"post", "put", "patch", "delete", "connect", "other"}

// plainHost is a host name or address a filter can hold. The filter characters "*", "|" and "^" are not in it.
var plainHost = regexp.MustCompile(`^[a-z0-9._:-]+$`)

// ChromeDefaults are the rules in the extension itself. They refuse every write and every socket, so if the rules the
// engine adds were ever lost, the browser would refuse more and not less.
func ChromeDefaults() []ChromeRule {
	return []ChromeRule{
		{ID: 1, Priority: chromeDefault, Action: ChromeAction{"block"}, Condition: ChromeCondition{RequestMethods: chromeWrites, ResourceTypes: chromeTypes}},
		{ID: 2, Priority: chromeDefault, Action: ChromeAction{"block"}, Condition: ChromeCondition{ResourceTypes: []string{"websocket", "webtransport"}}},
	}
}

// Chrome turns the rules into declarativeNetRequest rules, to add to ChromeDefaults.
func (r Rules) Chrome() []ChromeRule {
	var out []ChromeRule
	add := func(priority int, action string, c ChromeCondition, fallback string) {
		out = append(out, ChromeRule{ID: ChromeSigninRule + 1 + len(out), Priority: priority, Action: ChromeAction{action}, Condition: c, Fallback: fallback})
	}
	allow := func(s Scope, c ChromeCondition, schemes ...string) {
		if s.Any {
			add(chromeAllow, "allow", c, "")
			return
		}
		for _, f := range chromeFilters(s.Origins, schemes) {
			c.URLFilter = f
			add(chromeAllow, "allow", c, "")
		}
		c.URLFilter = ""
		if sites := plainHosts(s.Sites); len(sites) > 0 {
			c.RequestDomains = sites
			add(chromeAllow, "allow", c, "")
		}
	}
	allow(r.Writes, ChromeCondition{RequestMethods: chromeWrites, ResourceTypes: chromeTypes}, "http", "https")
	allow(r.Sockets, ChromeCondition{ResourceTypes: []string{"websocket"}}, "ws", "wss")
	// The guard's own, to an address only the proxy answers for.
	// nosemgrep: javascript.lang.security.detect-insecure-websocket.detect-insecure-websocket -- it goes no further than the proxy on this machine
	add(chromeAllow, "allow", ChromeCondition{URLFilter: "|ws://" + guardHost + "/", ResourceTypes: []string{"websocket"}}, "")
	if !r.Pages.Any {
		add(chromeDefault, "block", ChromeCondition{ResourceTypes: []string{"main_frame"}}, "")
		// A page that posts a form is a write as well as a page load, so only the reads are let through here.
		allow(r.Pages, ChromeCondition{RequestMethods: []string{"get", "head", "options"}, ResourceTypes: []string{"main_frame"}}, "http", "https")
	}
	for _, p := range r.Refuse {
		hosts := plainHosts(p.Hosts)
		if len(hosts) == 0 {
			continue
		}
		c := ChromeCondition{RegexFilter: p.Regexp, RequestDomains: hosts, ResourceTypes: chromeTypes}
		for _, m := range p.Methods {
			c.RequestMethods = append(c.RequestMethods, chromeMethod(m))
		}
		add(chromeRefuse, "block", c, "://*"+chromePath(p.Prefix))
	}
	return out
}

// ChromeSignin is the rule that lets one method and address through, for the sign-in request.
func ChromeSignin(method, rawURL string) (ChromeRule, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || !plainHost.MatchString(normHost(u.Hostname())) {
		return ChromeRule{}, false
	}
	return ChromeRule{ID: ChromeSigninRule, Priority: chromeSignin, Action: ChromeAction{"allow"}, Condition: ChromeCondition{
		RegexFilter:    `^` + regexp.QuoteMeta(rawURL) + `([?#]|$)`,
		RequestMethods: []string{chromeMethod(method)},
		ResourceTypes:  chromeTypes,
	}}, true
}

func chromeMethod(m string) string {
	switch m = strings.ToLower(m); m {
	case "get", "head", "options", "post", "put", "patch", "delete", "connect":
		return m
	}
	return "other"
}

// chromePath is a path as a filter. It stops at the first character that a filter reads as more than itself or that an
// address may hold in another form, and lets anything stand before a slash, since a doubled slash means the same.
func chromePath(p string) string {
	if i := strings.IndexFunc(p, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("/-._~", c)
	}); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return p
	}
	return p[:1] + strings.ReplaceAll(p[1:], "/", "*/")
}

func plainHosts(in []string) []string {
	var out []string
	for _, h := range in {
		if plainHost.MatchString(h) {
			if strings.Contains(h, ":") {
				h = "[" + h + "]"
			}
			out = append(out, h)
		}
	}
	return out
}

// chromeFilters are the address filters for origins of the given schemes. "|" anchors a filter to the start of the
// address, and the "/" after the host and port ends it, so no longer host name or port can match.
func chromeFilters(origins, schemes []string) []string {
	var out []string
	for _, o := range origins {
		scheme, rest, ok := strings.Cut(o, "://")
		if !ok || !slices.Contains(schemes, scheme) {
			continue
		}
		host, port, err := net.SplitHostPort(rest)
		if err != nil || !plainHost.MatchString(host) {
			continue
		}
		names := []string{host}
		if strings.Contains(host, ":") {
			names[0] = "[" + host + "]"
		} else if net.ParseIP(host) == nil {
			// A name may end in a dot and still be the same host.
			names = append(names, host+".")
		}
		if port == defaultPort(scheme) {
			port = ""
		} else {
			port = ":" + port
		}
		for _, n := range names {
			out = append(out, "|"+scheme+"://"+n+port+"/")
		}
	}
	return out
}
