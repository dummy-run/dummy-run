package egress

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/dummy-run/dummy-run/internal/policy"
)

// refuses says whether a pattern in the rules refuses a request, as the browser would decide it.
func refuses(ps []Pattern, method, rawURL string) bool {
	return slices.ContainsFunc(ps, func(p Pattern) bool {
		return (len(p.Methods) == 0 || slices.Contains(p.Methods, method)) && regexp.MustCompile("(?i)"+p.Regexp).MatchString(rawURL)
	})
}

// TestPatternsCoverTheBlockList checks that the browser's patterns refuse every request the target's block list does.
func TestPatternsCoverTheBlockList(t *testing.T) {
	segment := rapid.StringOfN(rapid.SampledFrom([]rune("abAB12-._~ é+@:")), 1, 5, -1)
	rapid.Check(t, func(t *rapid.T) {
		segs := rapid.SliceOfN(segment, 1, 3).Draw(t, "path")
		var rule []string
		for _, s := range segs {
			switch rapid.IntRange(0, 4).Draw(t, "how") {
			case 0:
				s = "*"
			case 1:
				r := []rune(s)
				r[rapid.IntRange(0, len(r)-1).Draw(t, "at")] = '?'
				s = string(r)
			case 2:
				s = string([]rune(s)[:1]) + "*"
			case 3:
				s = "[a-c]" + string([]rune(s)[1:])
			}
			rule = append(rule, s)
		}
		if rapid.Bool().Draw(t, "rest") {
			rule = append(rule, "**")
			segs = append(segs, rapid.SliceOfN(segment, 0, 2).Draw(t, "more")...)
		}
		var path strings.Builder
		for _, s := range segs {
			path.WriteString(rapid.SampledFrom([]string{"/", "/", "/", "//"}).Draw(t, "slash"))
			for _, c := range []byte(s) {
				if c == ' ' || c >= 0x80 || rapid.IntRange(0, 9).Draw(t, "encode") == 0 {
					path.WriteString("%" + strings.ToUpper(string("0123456789abcdef"[c>>4])+string("0123456789abcdef"[c&15])))
				} else {
					path.WriteByte(c)
				}
			}
		}
		raw := "https://shop.example" + path.String() + rapid.SampledFrom([]string{"", "/", "?q=1", "/?q=/x"}).Draw(t, "end")
		method := rapid.SampledFrom([]string{"GET", "POST", "DELETE"}).Draw(t, "method")
		target := policy.Target{Adapter: "url", Environment: "test", BaseURL: "https://shop.example/", AllowedHosts: []string{"shop.example"},
			Block: &policy.Block{Requests: []policy.RequestRule{{Method: rapid.SampledFrom([]string{"", method, "PUT"}).Draw(t, "rule method"), Path: "/" + strings.Join(rule, "/")}}}}
		if target.Validate() != nil {
			t.Skip("not a rule")
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Skip("not an address")
		}
		if target.Block.RequestBlocked(method, u) && !refuses(ForTarget(target, nil).Rules.Refuse, method, raw) {
			t.Fatalf("%s %s is on the list %q, but no pattern refuses it: %q", method, raw, target.Block.Requests, ForTarget(target, nil).Rules.Refuse)
		}
	})
}

// TestPatternsLeaveOtherRequests checks that the patterns don't refuse what the list doesn't.
func TestPatternsLeaveOtherRequests(t *testing.T) {
	target := policy.Target{Adapter: "url", Environment: "test", BaseURL: "https://shop.example/", AllowedHosts: []string{"shop.example"},
		Signin: &policy.Signin{BlockPaths: []string{"/logout"}},
		Block:  &policy.Block{Requests: []policy.RequestRule{{Method: "POST", Path: "/api/feedback"}, {Path: "/admin/**"}}}}
	ps := ForTarget(target, nil).Rules.Refuse
	for request, want := range map[string]bool{
		"POST https://shop.example/api/feedback":    true,
		"POST https://shop.example/API//feedback/":  true,
		"GET https://shop.example/api/feedback":     false,
		"POST https://shop.example/api/feedback2":   false,
		"POST https://shop.example/x/api/feedback":  false,
		"GET https://shop.example/admin/users?a=b":  true,
		"GET https://shop.example/admin":            false,
		"GET https://shop.example/administer/x":     false,
		"GET https://shop.example/logout":           true,
		"GET https://shop.example/logout/?next=/":   true,
		"GET https://shop.example/logout-help":      false,
		"GET https://shop.example/a%20b?x=/admin/x": false,
		"GET https://shop.example/?go=/logout":      false,
	} {
		method, raw, _ := strings.Cut(request, " ")
		if got := refuses(ps, method, raw); got != want {
			t.Errorf("%s: refused %v, want %v", request, got, want)
		}
	}
}

// TestScopesAgreeWithThePolicy checks that the browser lets a page, a write or a socket go exactly where the target
// allows, whatever the scheme and port.
func TestScopesAgreeWithThePolicy(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		host := rapid.SampledFrom([]string{"shop.example", "api.shop.example", "[::1]", "127.0.0.1"})
		port := rapid.SampledFrom([]string{"", ":80", ":443", ":3000", ":8443"})
		scheme := rapid.SampledFrom([]string{"http", "https", "ws", "wss"})
		var allowed []string
		for range rapid.IntRange(1, 3).Draw(t, "n") {
			allowed = append(allowed, host.Draw(t, "allowed host")+port.Draw(t, "allowed port"))
		}
		target := policy.Target{BaseURL: rapid.SampledFrom([]string{"http", "https"}).Draw(t, "base scheme") + "://" + allowed[0] + "/", AllowedHosts: allowed}
		raw := scheme.Draw(t, "scheme") + "://" + host.Draw(t, "host") + port.Draw(t, "port") + "/x"
		u, err := url.Parse(raw)
		if err != nil {
			t.Skip()
		}
		r := ForTarget(target, nil).Rules
		if want, got := target.OriginAllowed(u.Scheme, u.Hostname(), u.Port()), r.Writes.Has(u); got != want {
			t.Fatalf("%s with %v: allowed %v, want %v", raw, allowed, got, want)
		}
	})
}

// TestChromeRules checks the rules Chrome gets for a target that allows writes, and for one that doesn't.
func TestChromeRules(t *testing.T) {
	filters := func(readOnly bool, kind, method string) []string {
		var out []string
		target := policy.Target{BaseURL: "https://shop.example/", AllowedHosts: []string{"shop.example"}, ReadOnly: readOnly}
		for _, r := range ForTarget(target, nil).Rules.Chrome() {
			c := r.Condition
			if r.Action.Type == "allow" && slices.Contains(c.ResourceTypes, kind) && (len(c.RequestMethods) == 0 || slices.Contains(c.RequestMethods, method)) {
				out = append(out, c.URLFilter)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if got := filters(true, "xmlhttprequest", "post"); len(got) > 0 {
		t.Errorf("a read-only target allows writes to %q", got)
	}
	// The policy also takes http on 443, so the browser does.
	want := []string{"|http://shop.example./", "|http://shop.example.:443/", "|http://shop.example/", "|http://shop.example:443/", "|https://shop.example./", "|https://shop.example/"}
	if got := filters(false, "xmlhttprequest", "post"); !slices.Equal(got, want) {
		t.Errorf("writes go to %q, want %q", got, want)
	}
	for _, f := range filters(true, "websocket", "get") {
		if !strings.HasPrefix(f, "|ws") || !strings.HasSuffix(f, "/") {
			t.Errorf("a socket filter that isn't tied to one origin: %q", f)
		}
	}
	if rule, ok := ChromeSignin("POST", "https://shop.example/login"); !ok || rule.Condition.RequestMethods[0] != "post" ||
		!regexp.MustCompile(rule.Condition.RegexFilter).MatchString("https://shop.example/login?next=/") ||
		regexp.MustCompile(rule.Condition.RegexFilter).MatchString("https://shop.example/login2") {
		t.Errorf("the sign-in rule: %+v %v", rule, ok)
	}
}

func TestTheFilterForAnOversizedPattern(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/tickets": "/api*/v1*/tickets", "/": "/", "/my file": "/my", "/a*b": "/a", "": "", "/x/": "/x*/",
	} {
		if got := chromePath(path); got != want {
			t.Errorf("chromePath(%q) = %q, want %q", path, got, want)
		}
	}
}
