package bidi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dummy-run/dummy-run/internal/egress"
	"github.com/dummy-run/dummy-run/internal/policy"
)

// guardAddress is the guard extension's own address. A page has no way to learn it, so the test gives it away.
func guardAddress(t *testing.T, b *Browser) string {
	t.Helper()
	if b.Name == "chrome" {
		tree, err := b.Conn.GetTree(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range tree {
			if at, ok := strings.CutSuffix(c.URL, "guard.html"); ok {
				return at
			}
		}
		t.Fatalf("no tab holds the guard: %+v", tree)
	}
	// Firefox gives each extension a random address, and writes it to the profile a moment later.
	line := regexp.MustCompile(`user_pref\("extensions\.webextensions\.uuids", (".*")\);`)
	for range 50 {
		prefs, _ := os.ReadFile(filepath.Join(b.tempDirs[0], "prefs.js")) //nolint:gosec // the browser's own profile
		if m := line.FindSubmatch(prefs); m != nil {
			var ids map[string]string
			if s, err := strconv.Unquote(string(m[1])); err == nil && json.Unmarshal([]byte(s), &ids) == nil && ids["guard@dummyrun.invalid"] != "" {
				return "moz-extension://" + ids["guard@dummyrun.invalid"] + "/"
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the profile doesn't name the guard's address")
	return ""
}

// TestGuardIsOutOfReach gives a page the guard's address and checks that the page still can't load it, send it a
// message or open it, so a page can neither notice the guard nor turn it off.
func TestGuardIsOutOfReach(t *testing.T) {
	v := os.Getenv("DUMMYRUN_BROWSERS")
	if v == "" {
		t.Skip("set DUMMYRUN_BROWSERS=chrome,firefox to run the browser tests")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><title>Page</title><h1>Page</h1>"))
	}))
	defer srv.Close()
	target := policy.Target{BaseURL: srv.URL + "/", AllowedHosts: []string{"127.0.0.1"}, ReadOnly: true}
	for _, browser := range strings.Split(v, ",") {
		t.Run(browser, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			b, err := Launch(ctx, LaunchOptions{Browser: browser, Headless: true, Egress: egress.ForTarget(target, nil)})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			at := guardAddress(t, b)
			cx, err := b.Conn.CreateContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.Conn.Navigate(ctx, cx, srv.URL+"/"); err != nil {
				t.Fatal(err)
			}
			var got map[string]string
			if err := b.Conn.CallFunctionJSON(ctx, cx, `async (at) => {
				const out = {};
				const element = (tag, name) => new Promise((done) => {
					const e = document.createElement(tag);
					e.onload = () => done(tag === "iframe" ? "loaded " + (() => { try { return e.contentDocument.title } catch { return "" } })() : "loaded");
					e.onerror = () => done("failed");
					setTimeout(() => done("nothing"), 3000);
					if (tag === "link") { e.rel = "stylesheet"; e.href = at + name } else e.src = at + name;
					document.head.append(e);
				});
				for (const name of ["manifest.json", "guard.js", "guard.html", "config.js", "defaults.json"]) {
					out["fetch " + name] = await fetch(at + name).then((r) => "answered " + r.status, () => "failed");
					out["fetch no-cors " + name] = await fetch(at + name, { mode: "no-cors" }).then((r) => "answered " + r.type, () => "failed");
				}
				out.script = await element("script", "guard.js");
				out.image = await element("img", "manifest.json");
				out.link = await element("link", "guard.js");
				const send = globalThis.chrome?.runtime?.sendMessage || globalThis.browser?.runtime?.sendMessage;
				out.message = send ? "can send" : "failed";
				out.global = "dummyrunGuard" in globalThis ? "visible" : "failed";
				return out;
			}`, &got, at); err != nil {
				t.Fatal(err)
			}
			for what, result := range got {
				if result != "failed" && result != "nothing" {
					t.Errorf("%s: %s", what, result)
				}
			}
			if len(got) != 15 {
				t.Errorf("%d results, want 15: %v", len(got), got)
			}
			// Going there doesn't work either.
			_, _ = b.Conn.CallFunction(ctx, cx, `(to) => { location.href = to }`, at+"guard.html")
			time.Sleep(time.Second)
			if href, err := b.Conn.Evaluate(ctx, cx, "location.href"); err == nil {
				if s, _ := href.String(); strings.HasPrefix(s, at) {
					t.Errorf("the page opened the guard: %s", s)
				}
			}
			if b.Conn.guard == nil {
				t.Error("the browser has no guard")
			}
		})
	}
}
