module github.com/MichaelKinsy/pigpen/pig-porter/cmd/porter

go 1.26

// A module of its own: PiG rejects an extension directory that holds both a factory and a
// standalone main package, so the command line sits beside the factory, not in its module.
require github.com/MichaelKinsy/pigpen/pig-porter v0.0.0

require github.com/MichaelKinsy/PiG/extensions/sdk v0.9.0 // indirect

replace github.com/MichaelKinsy/pigpen/pig-porter => ../..
