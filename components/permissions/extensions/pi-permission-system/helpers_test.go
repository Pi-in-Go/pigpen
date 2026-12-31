package pi_permission_system

import (
	"reflect"
	"runtime"
	"testing"
)

// posixOnly skips a case that only holds in the POSIX path flavor: a drive-less absolute path ("/home/…") is
// not absolute on Windows, so it resolves against the working directory and the literal expectation never
// holds. The suite runs its POSIX paths on Linux CI; the Windows flavor has its own twins (the
// windowsSeparators and separator-normalization cases).
func posixOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path flavor: a drive-less absolute path resolves against the cwd on Windows")
	}
}

func eq(t *testing.T, got, want any, what string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %#v, want %#v", what, got, want)
	}
}

func jo(t *testing.T, s string) *jsObject {
	t.Helper()
	v, err := parseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	o, ok := v.(*jsObject)
	if !ok {
		t.Fatalf("not an object: %s", s)
	}
	return o
}

func sp(s string) *string { return &s }

// rule builds a Rule with a structured origin: layer "config" carries the scope in origin, "session" the
// grantedBy, "default" the scope (or "builtin" for no scope), and "" carries origin as the scope.
func rule(surface, pattern, action, layer, origin string) Rule {
	r := Rule{Surface: surface, Pattern: pattern, Action: action}
	switch layer {
	case "config":
		r.Origin = RuleOrigin{Layer: "config", Scope: origin}
	case "session":
		r.Origin = RuleOrigin{Layer: "session", GrantedBy: origin}
	case "default":
		if origin != "" && origin != "builtin" {
			r.Origin = RuleOrigin{Layer: "default", Scope: origin}
		} else {
			r.Origin = RuleOrigin{Layer: "default"}
		}
	case "":
		if origin != "" && origin != "builtin" {
			r.Origin = RuleOrigin{Scope: origin}
		}
	default:
		r.Origin = RuleOrigin{Layer: layer, Scope: origin}
	}
	return r
}

const fakeHome = "/home/testuser"

func useFakeHome(t *testing.T) {
	old := homeDir
	homeDir = func() string { return fakeHome }
	t.Cleanup(func() { homeDir = old })
}

var win = &MatchOptions{CaseInsensitive: true, WindowsSeparators: true}
