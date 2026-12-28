package links

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		code    int
		timeout bool
		want    string
	}{{200, false, OK}, {301, false, OK}, {404, false, Broken}, {500, false, Broken}, {0, false, Broken},
		{403, false, Refused}, {429, false, Refused}, {999, false, Refused}, {0, true, TimedOut}} {
		if got := Classify(c.code, c.timeout); got != c.want {
			t.Errorf("Classify(%d, %v) = %s, want %s", c.code, c.timeout, got, c.want)
		}
	}
}

// A report in the shape lychee 0.24 writes.
const report = `{"total":5,"error_map":{"stdin":[
 {"url":"https://example.test/gone","status":{"text":"Rejected status code: 404 Not Found","code":404}},
 {"url":"https://example.test/wall","status":{"text":"Rejected status code: 403 Forbidden","code":403}},
 {"url":"https://nohost.test/","status":{"text":"Network error: dns error\nmore"}}]},
 "timeout_map":{"stdin":[{"url":"https://slow.test/","status":{"text":"Timeout"}}]},
 "excluded_map":{"stdin":[{"url":"https://x.invalid/","status":{"text":"Excluded"}}]}}`

func TestParse(t *testing.T) {
	urls := []string{"https://example.test/fine", "https://example.test/gone", "https://example.test/wall", "https://nohost.test", "https://slow.test/", "https://x.invalid/"}
	got, err := parse([]byte(report), urls)
	if err != nil {
		t.Fatal(err)
	}
	want := []Result{
		{URL: urls[0], Outcome: OK},
		{URL: urls[1], Outcome: Broken, Code: 404, Text: "Rejected status code: 404 Not Found"},
		{URL: urls[2], Outcome: Refused, Code: 403, Text: "Rejected status code: 403 Forbidden"},
		{URL: urls[3], Outcome: Broken, Text: "Network error: dns error"},
		{URL: urls[4], Outcome: TimedOut, Text: "Timeout"},
		{URL: urls[5], Outcome: Skipped},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestLycheeVersionMatchesDockerfile(t *testing.T) {
	b, err := os.ReadFile("../../docker/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nARG LYCHEE_VERSION="+LycheeVersion+"\n") {
		t.Errorf("docker/Dockerfile does not pin lychee %s", LycheeVersion)
	}
}

func TestPrivateHost(t *testing.T) {
	ctx := context.Background()
	saved := lookup
	t.Cleanup(func() { lookup = saved })
	// A controlled resolver: nohost.invalid doesn't exist, inside.test is on a private network, and anything else
	// fails the way an unreachable DNS server does.
	lookup = func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "nohost.invalid":
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		case "inside.test":
			return []net.IPAddr{{IP: net.ParseIP("10.9.8.7")}}, nil
		}
		return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
	}
	for host, want := range map[string]bool{
		"localhost": true, "app.localhost:3000": true, "127.0.0.1:8080": true, "[::1]:9": true, "10.1.2.3": true,
		"192.168.0.1": true, "169.254.169.254": true, "0.0.0.0": true, "8.8.8.8": false, "[2001:4860::8888]": false,
		"nohost.invalid": false, "100.100.100.200": true, "100.63.255.255": false, "100.128.0.1": false,
	} {
		if got := PrivateHost(ctx, host); got != want {
			t.Errorf("%s: private %v, want %v", host, got, want)
		}
	}
	// A name the sweep can't look up is private, so it is never fetched, but it is never trusted as private either.
	if !PrivateHost(ctx, "example.com") || ConfirmedPrivate(ctx, "example.com") {
		t.Error("a failed lookup: fetched, or trusted")
	}
	if !PrivateHost(ctx, "inside.test") || !ConfirmedPrivate(ctx, "inside.test") || ConfirmedPrivate(ctx, "nohost.invalid") {
		t.Error("a name on a private network, or one that doesn't exist")
	}
}

// Check asks lychee to skip private addresses, unless the sweep allows them.
func TestCheckExcludesPrivateAddresses(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "lychee")
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$@\" > " + args + "\ncat > /dev/null\necho '{}'\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil { //nolint:gosec // a test program must be executable
		t.Fatal(err)
	}
	for _, allow := range []bool{false, true} {
		if _, err := Check(context.Background(), fake, []string{"https://example.test/"}, "ua", allow); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(args)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), "--exclude-all-private"); got == allow {
			t.Errorf("allow private %v: lychee args %q", allow, b)
		}
	}
}

// lychee exits 2 when it found broken links, which is a result: Check reads its report. Any other failure is an error
// that names lychee's first line of complaint.
func TestCheckReadsExitCodes(t *testing.T) {
	dir := t.TempDir()
	report := `{"error_map":{"stdin":[{"url":"https://example.test/gone","status":{"text":"Not Found","code":404}}]}}`
	for _, tc := range []struct {
		name, script, err string
	}{
		{"broken", "#!/bin/sh\ncat > /dev/null\necho '" + report + "'\nexit 2\n", ""},
		{"failed", "#!/bin/sh\ncat > /dev/null\necho 'bad config: no such option' >&2\necho 'more' >&2\nexit 1\n", "bad config: no such option"},
	} {
		fake := filepath.Join(dir, tc.name)
		if err := os.WriteFile(fake, []byte(tc.script), 0o700); err != nil { //nolint:gosec // a test program must be executable
			t.Fatal(err)
		}
		got, err := Check(context.Background(), fake, []string{"https://example.test/gone", "https://example.test/fine"}, "ua", false)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "more") {
				t.Errorf("%s: error %v, want one naming %q", tc.name, err, tc.err)
			}
			continue
		}
		if err != nil || len(got) != 2 || got[0].Outcome != Broken || got[0].Code != 404 || got[1].Outcome != OK {
			t.Errorf("%s: %v %+v", tc.name, err, got)
		}
	}
}

// writeProgram writes a shell script that stands in for lychee.
func writeProgram(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // a test program must be executable
		t.Fatal(err)
	}
}

// lychee reads settings from files in the folder it starts in, and one of them names a file to write. Sweeping from a
// folder someone else filled must not load them, so lychee starts in a folder of its own with an empty config. A
// program named by a relative path is still found.
func TestLycheeIgnoresTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	cwd := filepath.Join(dir, "cwd")
	if err := os.Mkdir(cwd, 0o750); err != nil {
		t.Fatal(err)
	}
	writeProgram(t, filepath.Join(cwd, "lychee"), "cat > /dev/null\npwd > "+dir+"/pwd\nls -a > "+dir+"/files\necho \"$@\" > "+dir+"/args\n"+
		"while [ $# -gt 0 ]; do [ \"$1\" = --config ] && cat \"$2\" > "+dir+"/config; shift; done\necho '{}'\n")
	if err := os.WriteFile(filepath.Join(cwd, "lychee.toml"), []byte("output = \"elsewhere\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	if _, err := Check(context.Background(), "./lychee", []string{"https://example.test/"}, "ua", false); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if strings.Contains(read("files"), "lychee.toml") || strings.HasSuffix(read("pwd"), "/cwd") {
		t.Errorf("lychee started in %s, beside %q", read("pwd"), read("files"))
	}
	if !strings.Contains(read("args"), "--config ") || read("config") != "" {
		t.Errorf("lychee args %q, config %q, want an empty config", read("args"), read("config"))
	}
}

// lychee checks an address once, before it asks, and would follow a redirect anywhere, so it isn't let to. A redirect
// is a result of its own for the caller to follow.
func TestLycheeDoesNotFollowRedirects(t *testing.T) {
	dir := t.TempDir()
	writeProgram(t, filepath.Join(dir, "lychee"), "cat > /dev/null\necho \"$@\" > "+dir+"/args\necho '"+
		`{"error_map":{"stdin":[{"url":"https://example.test/moved","status":{"text":"Rejected status code: 302 Found","code":302}},`+
		`{"url":"https://example.test/same","status":{"text":"Rejected status code: 304 Not Modified","code":304}}]}}`+"'\nexit 2\n")
	got, err := Check(context.Background(), filepath.Join(dir, "lychee"), []string{"https://example.test/moved", "https://example.test/same"}, "ua", false)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Outcome != Redirected || got[0].Code != 302 || got[1].Outcome != OK {
		t.Errorf("%+v, want a redirect and a link that is fine", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "args")); !strings.Contains(string(b), "--max-redirects 0 ") {
		t.Errorf("lychee args %q, want no redirects", b)
	}
}

// The same two rules against the real program, where it is installed.
func TestRealLychee(t *testing.T) {
	bin, err := Find()
	if err != nil {
		t.Skip(err)
	}
	var followed atomic.Int32
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	defer inside.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, inside.URL, http.StatusFound)
		case "/gone":
			http.NotFound(w, r)
		}
	}))
	defer front.Close()
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine.txt")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "cwd")
	if err := os.Mkdir(cwd, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"lychee.toml": "output = \"" + mine + "\"\n", ".lycheeignore": ".*\n"} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(cwd)
	got, err := Check(context.Background(), bin, []string{front.URL + "/fine", front.URL + "/moved", front.URL + "/gone"}, "ua", true)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Outcome != OK || got[1].Outcome != Redirected || got[2].Outcome != Broken {
		t.Errorf("%+v, want ok, redirected and broken", got)
	}
	if n := followed.Load(); n != 0 {
		t.Errorf("lychee followed the redirect %d times", n)
	}
	if b, _ := os.ReadFile(mine); string(b) != "mine" {
		t.Errorf("a file the working directory named now holds %.60q", b)
	}
}
