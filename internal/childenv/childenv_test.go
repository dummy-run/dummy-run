package childenv

import (
	"slices"
	"testing"
)

func TestSecretsStayOutOfTheChild(t *testing.T) {
	for _, name := range []string{
		"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "AZURE_CLIENT_SECRET", "IDENTITY_HEADER", "IDENTITY_ENDPOINT",
		"AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "DUMMYRUN_PASSWORD", "MY_OWN_SECRET", "SSH_AUTH_SOCK",
	} {
		if got := filter([]string{name + "=x"}); len(got) != 0 {
			t.Errorf("%s reaches the child", name)
		}
	}
}

func TestAChildGetsWhatItNeedsToStart(t *testing.T) {
	for _, kv := range []string{
		"PATH=/bin", "HOME=/home/a", "LC_ALL=en_GB.UTF-8", "XDG_RUNTIME_DIR=/run/1", "FONTCONFIG_PATH=/etc/fonts",
		"MOZ_HEADLESS=1", "https_proxy=http://proxy:8080", "SystemRoot=C:\\Windows", "ProgramFiles(x86)=C:\\P",
	} {
		if got := filter([]string{kv}); !slices.Equal(got, []string{kv}) {
			t.Errorf("%s was left out", kv)
		}
	}
}

func TestExtraComesLastSoItWins(t *testing.T) {
	t.Setenv("HOME", "/home/a")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	got := Clean("HOME=/tmp/b", "GIVEN=1")
	if n := len(got); n < 3 || got[n-2] != "HOME=/tmp/b" || got[n-1] != "GIVEN=1" {
		t.Fatalf("extra is not last: %v", got)
	}
	if slices.Contains(got, "ANTHROPIC_API_KEY=x") {
		t.Error("a secret reached the child")
	}
}

func TestAMalformedEntryIsLeftOut(t *testing.T) {
	if got := filter([]string{"PATH", "=C:=C:\\work", ""}); len(got) != 0 {
		t.Errorf("kept %q", got)
	}
}
