package pi_test

import (
	"testing"

	"github.com/MichaelKinsy/pigpen/ahp/internal/pi"
)

func TestUnsupportedWording(t *testing.T) {
	want := "@pi-in-go/pigpen-ahp (Go port) does not support creating a session yet. The original, " +
		"git:github.com/Qusic/pi-ahp@fe1bde9d5b1845efc0b354fe38709252e537d8e8, is a standalone Node host and runs on its own, outside PiG."
	if got := pi.Unsupported("creating a session"); got != want {
		t.Fatalf("got %q", got)
	}
}
