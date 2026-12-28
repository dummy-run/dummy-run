package bidi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dummy-run/dummy-run/internal/browsers"
	"github.com/dummy-run/dummy-run/internal/childenv"
	"github.com/dummy-run/dummy-run/internal/egress"
)

// LaunchOptions says which browser to start and how.
type LaunchOptions struct {
	// Browser is "chrome" or "firefox".
	Browser string
	// Headless runs the browser without a window. Default true.
	Headless bool
	// UserAgent replaces the browser's user agent when set, at launch time.
	UserAgent string
	// ChromePath is the Chrome binary. Env DUMMYRUN_CHROME, then a platform default.
	ChromePath string
	// ChromedriverPath is the chromedriver binary. Env DUMMYRUN_CHROMEDRIVER, then PATH.
	ChromedriverPath string
	// FirefoxPath is the Firefox binary. Env DUMMYRUN_FIREFOX, then a platform default.
	FirefoxPath string
	// Timeout bounds the launch. Default 60 seconds.
	Timeout time.Duration
	// Env is added to the browser's environment, which is otherwise only what childenv.Clean lets through.
	Env []string
	// Args are extra command-line arguments for the browser, appended after the defaults.
	Args []string
	// FirefoxPrefs are extra Firefox preferences, written to the temporary profile.
	FirefoxPrefs map[string]any
	// ChromePrefs are extra Chrome profile preferences, as the nested map of the profile's Preferences file.
	// They go to chromedriver's "prefs" option, which writes them before the browser starts.
	ChromePrefs map[string]any
	// Egress says what the browser may reach. It is required: a browser is never started without rules.
	Egress *egress.Config
	// DevTools opens Chrome's DevTools address, for a tool that drives the same browser, such as Lighthouse. It is
	// closed otherwise, since any program on the machine can use it.
	DevTools bool
}

// Browser is a launched browser with its BiDi connection.
type Browser struct {
	Conn *Conn
	// Name is "chrome" or "firefox".
	Name string
	// Version is the browser version the session reported.
	Version string
	// UserAgent is navigator.userAgent of the first context.
	UserAgent string
	// DebuggerAddress is Chrome's DevTools address, such as localhost:9222, as chromedriver reports it, so a tool
	// such as Lighthouse can use the same browser. It is empty in Firefox, and without LaunchOptions.DevTools.
	DebuggerAddress string
	// NoServiceWorkers is true when the rules allow no writes and the browser is Firefox, which then has them off.
	NoServiceWorkers bool
	proxy            *egress.Proxy
	procs            []*proc
	tempDirs         []string
	closeOnce        sync.Once
}

// proc is a started process, its exit watcher and its parent-death guard.
type proc struct {
	cmd      *exec.Cmd
	done     chan struct{}
	watchdog *exec.Cmd
}

// start runs cmd in a group of its own and reaps it when it exits.
func (b *Browser) start(cmd *exec.Cmd) error {
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	p := &proc{cmd: cmd, done: make(chan struct{}), watchdog: startWatchdog(cmd)}
	go func() { _ = cmd.Wait(); close(p.done) }()
	b.procs = append(b.procs, p)
	return nil
}

// Launch starts the browser and connects to it. It returns only a browser that
// Close can stop. When it fails or panics, it stops what it started first.
func Launch(ctx context.Context, opts LaunchOptions) (br *Browser, err error) {
	if opts.Timeout == 0 {
		opts.Timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	if opts.Egress == nil {
		return nil, errors.New("bidi: a browser needs egress rules")
	}
	b := &Browser{Name: opts.Browser}
	g := newGuard(opts.Browser)
	// Chrome's guard doesn't see every WebSocket, so they get a port of their own. Firefox's guard does.
	if b.proxy, err = egress.Start(*opts.Egress, opts.Browser == "chrome", g.fromProxy); err != nil {
		return nil, err
	}
	register(b)
	defer func() {
		if r := recover(); r != nil {
			b.Close()
			panic(r)
		}
		if err != nil {
			b.Close()
			br = nil
		}
	}()
	switch opts.Browser {
	case "firefox":
		err = launchFirefox(ctx, opts, b)
	case "chrome":
		err = launchChrome(ctx, opts, b)
	default:
		err = fmt.Errorf("bidi: unknown browser %q (chrome or firefox)", opts.Browser)
	}
	if err != nil {
		return nil, err
	}
	if err = g.install(ctx, b, opts.Egress.Rules); err != nil {
		return nil, fmt.Errorf("bidi: %s can't be kept to the target's rules, so it was not used: %w", opts.Browser, err)
	}
	return b, nil
}

// Close ends the session, stops the driver and the browser with every helper,
// waits for them to exit and removes the temporary profile. It is safe to call
// more than once and from a deferred call.
func (b *Browser) Close() {
	b.closeOnce.Do(func() {
		defer unregister(b)
		if b.Conn != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = b.Conn.SessionEnd(ctx)
			_ = b.Conn.BrowserClose(ctx)
			cancel()
			_ = b.Conn.Close()
		}
		// Stop the driver first would orphan the browser, so signal every group, newest first.
		for i := len(b.procs) - 1; i >= 0; i-- {
			stopProc(b.procs[i])
		}
		for _, d := range b.tempDirs {
			// Helpers that left the group still name the profile on their command line.
			stopProcsUsing(d)
			_ = removeProfile(d)
		}
		b.proxy.Close()
	})
}

func stopProc(p *proc) {
	if p.watchdog != nil && p.watchdog.Process != nil {
		_ = p.watchdog.Process.Kill()
		_ = p.watchdog.Wait()
	}
	exited := func() bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	}
	// Give the browser a moment to quit after the session ended, then ask, then force.
	if !waitGone(func() bool { return !exited() || groupAlive(p.cmd) }, 500*time.Millisecond) {
		termGroup(p.cmd)
		if !waitGone(func() bool { return !exited() || groupAlive(p.cmd) }, 3*time.Second) {
			killGroup(p.cmd)
		}
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
	}
}

func freePort() (int, error) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	return port, l.Close()
}

func firstExisting(candidates ...string) string {
	for _, c := range candidates {
		if c == "" {
			continue
		}
		// Only a path is checked on disk. A bare name goes through exec.LookPath, which
		// refuses to resolve it against the current directory.
		if filepath.IsAbs(c) || strings.ContainsRune(c, os.PathSeparator) {
			if fi, err := os.Stat(c); err == nil && !fi.IsDir() { //nolint:gosec // candidate paths are configuration, not user input
				return c
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}

// firefoxPrefs quieten first-run and update behaviour in the temporary profile.
var firefoxPrefs = map[string]any{
	"browser.shell.checkDefaultBrowser":          false,
	"browser.aboutwelcome.enabled":               false,
	"browser.startup.homepage":                   "about:blank",
	"startup.homepage_welcome_url":               "about:blank",
	"browser.newtabpage.enabled":                 false,
	"app.update.disabledForTesting":              true,
	"app.update.auto":                            false,
	"datareporting.policy.dataSubmissionEnabled": false,
	"datareporting.healthreport.uploadEnabled":   false,
	"toolkit.telemetry.reportingpolicy.firstRun": false,
	"signon.rememberSignons":                     false,
	"browser.tabs.warnOnClose":                   false,
	"browser.warnOnQuit":                         false,
	"remote.active-protocols":                    1, // BiDi only
}

// noSandbox reports whether the browsers' own sandboxes are switched off. It is true on CI, and when
// DUMMYRUN_NO_SANDBOX is set, as it is in the container image, where the container is the sandbox.
func noSandbox() bool {
	return os.Getenv("CI") != "" || os.Getenv("DUMMYRUN_NO_SANDBOX") != ""
}

func launchFirefox(ctx context.Context, opts LaunchOptions, b *Browser) error {
	cached, _ := browsers.CachedFirefox()
	bin := firstExisting(opts.FirefoxPath, os.Getenv("DUMMYRUN_FIREFOX"), cached,
		"/Applications/Firefox.app/Contents/MacOS/firefox", "firefox", "firefox-esr")
	if bin == "" {
		return errors.New("bidi: firefox not found. Install Firefox, or run: dummyrun browsers install firefox (or set DUMMYRUN_FIREFOX)")
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	profile, err := os.MkdirTemp("", "dummyrun-firefox-")
	if err != nil {
		return err
	}
	b.tempDirs = append(b.tempDirs, profile)
	prefs := make(map[string]any, len(firefoxPrefs)+1)
	for k, v := range firefoxPrefs {
		prefs[k] = v
	}
	if opts.UserAgent != "" {
		prefs["general.useragent.override"] = opts.UserAgent
	}
	for k, v := range opts.FirefoxPrefs {
		prefs[k] = v
	}
	b.NoServiceWorkers = opts.Egress.Rules.Writes.Empty()
	// These come last, so no caller preference opens another way out.
	for k, v := range firefoxGuardPrefs(b.proxy, b.NoServiceWorkers) {
		prefs[k] = v
	}
	if err := writeExtension("firefox", profile, opts.Egress.Rules, b.proxy); err != nil {
		return fmt.Errorf("bidi: write the guard extension: %w", err)
	}
	var userJS strings.Builder
	for k, v := range prefs {
		val, _ := json.Marshal(v)
		fmt.Fprintf(&userJS, "user_pref(%q, %s);\n", k, val)
	}
	if err := os.WriteFile(filepath.Join(profile, "user.js"), []byte(userJS.String()), 0o600); err != nil {
		return err
	}
	args := []string{
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--profile", profile, "--no-remote",
	}
	if opts.Headless {
		args = append(args, "--headless")
	}
	args = append(args, opts.Args...)
	args = append(args, "about:blank")
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- the binary path is the operator's configuration, never page or model output
	cmd := exec.CommandContext(context.Background(), bin, args...) //nolint:gosec // see above
	cmd.Env = withoutProxies(childenv.Clean(opts.Env...))
	if runtime.GOOS == "linux" {
		// A clean config home keeps the system Firefox's settings out of the run.
		cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME="+profile)
		if noSandbox() {
			// The GitHub runner's user namespaces stop the content sandbox from starting.
			cmd.Env = append(cmd.Env, "MOZ_DISABLE_CONTENT_SANDBOX=1")
		}
	}
	if err := b.start(cmd); err != nil {
		return fmt.Errorf("bidi: start firefox: %w", err)
	}
	url := fmt.Sprintf("ws://127.0.0.1:%d/session", port)
	conn, err := dialUntilReady(ctx, url)
	if err != nil {
		return fmt.Errorf("bidi: firefox did not open its BiDi port: %w", err)
	}
	b.Conn = conn
	res, err := conn.SessionNew(ctx, Capabilities{AlwaysMatch: map[string]any{
		"browserName":             "firefox",
		"webSocketUrl":            true,
		"unhandledPromptBehavior": map[string]any{"default": "ignore"},
	}})
	if err != nil {
		return err
	}
	b.Version, _ = res.Capabilities["browserVersion"].(string)
	return nil
}

func dialUntilReady(ctx context.Context, url string) (*Conn, error) {
	for {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := Dial(dctx, url)
		cancel()
		if err == nil {
			return c, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func launchChrome(ctx context.Context, opts LaunchOptions, b *Browser) error {
	// The browsers installed by "dummyrun browsers install" are a matched pair, so they are used only when
	// neither program was named by the caller or the environment.
	var cachedChrome, cachedDriver string
	if opts.ChromePath == "" && opts.ChromedriverPath == "" && os.Getenv("DUMMYRUN_CHROME") == "" && os.Getenv("DUMMYRUN_CHROMEDRIVER") == "" {
		cachedChrome, cachedDriver, _ = browsers.CachedChrome()
	}
	driver := firstExisting(opts.ChromedriverPath, os.Getenv("DUMMYRUN_CHROMEDRIVER"), cachedDriver, "chromedriver")
	if driver == "" {
		return errors.New("bidi: chromedriver not found. Run: dummyrun browsers install chrome (or set DUMMYRUN_CHROME and DUMMYRUN_CHROMEDRIVER)")
	}
	chrome := firstExisting(opts.ChromePath, os.Getenv("DUMMYRUN_CHROME"), cachedChrome,
		"/Applications/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"google-chrome", "chrome", "chromium")
	port, err := freePort()
	if err != nil {
		return err
	}
	userData, err := os.MkdirTemp("", "dummyrun-chrome-")
	if err != nil {
		return err
	}
	b.tempDirs = append(b.tempDirs, userData)
	if err := writeExtension("chrome", userData, opts.Egress.Rules, b.proxy); err != nil {
		return fmt.Errorf("bidi: write the guard extension: %w", err)
	}
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- the binary path is the operator's configuration, never page or model output
	cmd := exec.CommandContext(context.Background(), driver, fmt.Sprintf("--port=%d", port)) //nolint:gosec // see above
	cmd.Env = withoutProxies(childenv.Clean(opts.Env...))
	if err := b.start(cmd); err != nil {
		return fmt.Errorf("bidi: start chromedriver: %w", err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := waitHTTP(ctx, base+"/status"); err != nil {
		return fmt.Errorf("bidi: chromedriver did not answer: %w", err)
	}
	args := []string{"--user-data-dir=" + userData, "--no-first-run", "--no-default-browser-check",
		"--disable-background-networking", "--disable-sync", "--window-size=1280,900"}
	if opts.Headless {
		args = append(args, "--headless=new")
	}
	if opts.UserAgent != "" {
		args = append(args, "--user-agent="+opts.UserAgent)
	}
	if noSandbox() {
		args = append(args, "--no-sandbox", "--disable-dev-shm-usage")
	}
	if opts.DevTools {
		args = append(args, "--remote-debugging-port=0")
	}
	args = append(args, opts.Args...)
	// These come last, so no caller argument opens another way out.
	args = append(args, chromeGuardArgs(b.proxy)...)
	chromeOpts := map[string]any{"args": args}
	chromeOpts["prefs"] = chromePrefs(opts.ChromePrefs)
	// A proxied Chrome opens at most 32 connections by default, too few for a page that uses many hosts.
	chromeOpts["localState"] = map[string]any{"net": map[string]any{"max_connections_per_proxy": 99}}
	if chrome != "" {
		chromeOpts["binary"] = chrome
	}
	body, _ := json.Marshal(map[string]any{"capabilities": map[string]any{"alwaysMatch": map[string]any{
		"browserName":             "chrome",
		"webSocketUrl":            true,
		"unhandledPromptBehavior": map[string]any{"default": "ignore"},
		"goog:chromeOptions":      chromeOpts,
	}}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/session", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("bidi: chromedriver session: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var v struct {
		Value struct {
			SessionID    string         `json:"sessionId"`
			Capabilities map[string]any `json:"capabilities"`
			Error        string         `json:"error"`
			Message      string         `json:"message"`
		} `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return fmt.Errorf("bidi: chromedriver session reply: %w", err)
	}
	if v.Value.Error != "" {
		return fmt.Errorf("bidi: chromedriver: %s: %s", v.Value.Error, v.Value.Message)
	}
	wsURL, _ := v.Value.Capabilities["webSocketUrl"].(string)
	if wsURL == "" {
		return errors.New("bidi: chromedriver returned no webSocketUrl")
	}
	conn, err := Dial(ctx, wsURL)
	if err != nil {
		return err
	}
	b.Conn = conn
	b.Version, _ = v.Value.Capabilities["browserVersion"].(string)
	if o, ok := v.Value.Capabilities["goog:chromeOptions"].(map[string]any); ok {
		b.DebuggerAddress, _ = o["debuggerAddress"].(string)
	}
	return nil
}

func waitHTTP(ctx context.Context, url string) error {
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// chromePrefs adds the preloading switch to the caller's Chrome preferences. Chrome fetches pages ahead of a click
// when a page asks with speculation rules, or when it adds rules of its own. Those requests skip the request interception, so they would carry no run headers and pass no request
// policy. Preloading is off, and it is applied last, so no caller preference turns it back on.
func chromePrefs(user map[string]any) map[string]any {
	return mergePrefs(user, map[string]any{"net": map[string]any{"network_prediction_options": 2}})
}
