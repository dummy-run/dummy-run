//go:build unix

package bidi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dummy-run/dummy-run/internal/egress"
)

// A website runs its own code in the browser, so the browser must not hold the engine's secrets.
func TestABrowserGetsNoSecrets(t *testing.T) {
	secrets := map[string]string{"ANTHROPIC_API_KEY": "planted-1", "IDENTITY_HEADER": "planted-2", "A_USER_PASSWORD": "planted-3"}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	for _, browser := range []string{"chrome", "firefox"} {
		t.Run(browser, func(t *testing.T) {
			dir := t.TempDir()
			seen := filepath.Join(dir, "seen")
			fake := filepath.Join(dir, "fake")
			script := "#!/bin/sh\nenv > '" + seen + ".part' && mv '" + seen + ".part' '" + seen + "'\nsleep 5\n"
			if err := os.WriteFile(fake, []byte(script), 0o700); err != nil { //nolint:gosec // it has to run
				t.Fatal(err)
			}
			// The fake never answers, so the launch fails. What it was given is the point.
			_, err := Launch(t.Context(), LaunchOptions{Browser: browser, Headless: true, Timeout: 2 * time.Second, Egress: egress.Anything(),
				ChromePath: fake, ChromedriverPath: fake, FirefoxPath: fake, Env: []string{"GIVEN_ON_PURPOSE=yes"}})
			if err == nil {
				t.Fatal("the fake browser launched")
			}
			b, err := os.ReadFile(seen) //nolint:gosec // a file this test wrote
			if err != nil {
				t.Fatalf("the fake browser never started: %v", err)
			}
			got := string(b)
			for k, v := range secrets {
				if strings.Contains(got, k) || strings.Contains(got, v) {
					t.Errorf("%s reached the browser", k)
				}
			}
			for _, want := range []string{"PATH=", "GIVEN_ON_PURPOSE=yes"} {
				if !strings.Contains(got, want) {
					t.Errorf("%s did not reach the browser", want)
				}
			}
		})
	}
}
