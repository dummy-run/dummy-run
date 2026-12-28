// Package childenv builds the environment for the programs the engine starts, such as browsers and checkers.
//
// The engine's own environment often holds secrets: provider API keys, cloud identities, test logins and preview
// tokens. A browser runs whatever a website sends it, so it gets only the variables a program needs to start, find
// its files and draw text. Anything else is left out, whatever its name.
package childenv

import (
	"os"
	"strings"
)

// names are the variables a child may see, in upper case. The comparison ignores case, because Windows does and
// because the proxy variables are written both ways.
var names = map[string]bool{
	// Where programs and files are.
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "TMPDIR": true, "TMP": true, "TEMP": true,
	"LD_LIBRARY_PATH": true, "JAVA_HOME": true,
	// Language and time.
	"LANG": true, "LANGUAGE": true, "TZ": true, "TZDIR": true,
	// The display and session, for a browser with a window.
	"DISPLAY": true, "WAYLAND_DISPLAY": true, "XAUTHORITY": true, "DBUS_SESSION_BUS_ADDRESS": true,
	"LIBGL_ALWAYS_SOFTWARE": true, "__CF_USER_TEXT_ENCODING": true,
	// The network's proxy and certificates. A browser behind a company proxy can't load a page without them.
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	// What Windows programs need to start.
	"SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true, "COMSPEC": true, "PATHEXT": true, "USERPROFILE": true,
	"HOMEDRIVE": true, "HOMEPATH": true, "APPDATA": true, "LOCALAPPDATA": true, "PROGRAMDATA": true,
	"PROGRAMFILES": true, "PROGRAMFILES(X86)": true, "PROGRAMW6432": true, "NUMBER_OF_PROCESSORS": true,
	"PROCESSOR_ARCHITECTURE": true,
}

// prefixes are families of variables a child may see: locale, desktop folders, fonts and Firefox's own switches.
var prefixes = []string{"LC_", "XDG_", "FONTCONFIG_", "MOZ_"}

// Clean returns the variables of this process that a child may see, with extra added after them. A variable in extra
// wins over one of the same name before it, as it does for exec.Cmd.
func Clean(extra ...string) []string {
	return append(filter(os.Environ()), extra...)
}

func filter(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		// Windows keeps the current folder of each drive in variables that start with "=", such as "=C:=C:\work".
		name, _, ok := strings.Cut(kv, "=")
		if ok && allowed(strings.ToUpper(name)) {
			out = append(out, kv)
		}
	}
	return out
}

func allowed(name string) bool {
	if names[name] {
		return true
	}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
