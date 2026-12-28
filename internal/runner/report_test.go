package runner

import (
	"testing"

	"github.com/dummy-run/dummy-run/internal/page"
)

func TestBlockedRequestsAreListedOnceAndNotAsTheSitesFault(t *testing.T) {
	const beacon = "GET https://analytics.example/beacon.js (host not allowed)"
	steps := []Step{
		{N: 1, Obs: page.Observation{Blocked: []string{beacon}}},
		{N: 2},
		{N: 3, Obs: page.Observation{Blocked: []string{"POST https://site.example/save (read only)", beacon}}},
	}
	want := "\n## Requests this run blocked\n\nThe run's own rules stopped these. They aren't faults in the site.\n\n" +
		"- " + beacon + ": steps 1, 3\n" +
		"- POST https://site.example/save (read only): step 3\n"
	if got := blockedSection(steps); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := blockedSection(steps[1:2]); got != "" {
		t.Errorf("a run that blocked nothing has a section: %q", got)
	}
}
