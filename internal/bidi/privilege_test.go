package bidi_test

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Firefox can let a remote client run code in the browser itself, with its full rights over files and programs. The
// engine opens websites it doesn't trust and never needs that, so Firefox must refuse it.
func TestFirefoxRefusesAccessToTheBrowserItself(t *testing.T) {
	for _, browser := range browsersUnderTest(t) {
		if browser != "firefox" {
			continue
		}
		b := launch(t, browser)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		var tree any
		if err := b.Conn.Call(ctx, "browsingContext.getTree", map[string]any{"moz:scope": "chrome"}, &tree); err == nil {
			t.Errorf("Firefox listed its own windows: %v", tree)
		}
		// Newer versions ignore that request, but still open one of their own pages in the first tab when access is on.
		tabs, err := b.Conn.GetTree(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tab := range tabs {
			if strings.HasPrefix(tab.URL, "chrome:") {
				t.Errorf("Firefox opened its own page %s", tab.URL)
			}
		}
	}
}
