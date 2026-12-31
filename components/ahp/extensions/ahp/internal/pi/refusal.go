package pi

// PackageName and OriginalSpec name this port and the original it ports, for the refusals a user
// reads when a feature of pi-ahp is not available here.
const (
	PackageName  = "@pi-in-go/pigpen-ahp"
	OriginalSpec = "git:github.com/Qusic/pi-ahp@fe1bde9d5b1845efc0b354fe38709252e537d8e8"
)

// Unsupported is the one wording of a refusal of something pi-ahp does and this port does not
// (yet): it names the feature and the original.
func Unsupported(feature string) string {
	return PackageName + " (Go port) does not support " + feature + " yet. The original, " +
		OriginalSpec + ", is a standalone Node host and runs on its own, outside PiG."
}
