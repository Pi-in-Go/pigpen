module github.com/MichaelKinsy/pigpen/components/pi-typesafe-api

go 1.26

// PiG resolves this requirement to the version-matched staged SDK at build time.
require github.com/Pi-in-Go/PiG/extensions/sdk v0.9.6

// The shared TypeSafe client (components/typesafe), found through go.work.
require github.com/MichaelKinsy/pigpen/components/typesafe v0.0.0
