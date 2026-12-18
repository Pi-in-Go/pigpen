package porter

import (
	"context"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/explore"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fromtests"
)

// Exported type aliases for fromtests and explore so companion CLI module
// cmd/porter can invoke them across the Go module boundary.
type (
	FromTestsOptions = fromtests.Options
	FromTestsCase    = fromtests.ExtractedCase
	FromTestsReport  = fromtests.Report

	ExploreBounds        = explore.Bounds
	ExploreAction        = explore.Action
	ExploreStepResult    = explore.StepResult
	ExploreRunResult     = explore.RunResult
	ExploreRunner        = explore.Runner
	ExploreRunnerFunc    = explore.RunnerFunc
	ExploreConfig        = explore.Config
	ExploreGraph         = explore.Graph
	ExploreVerifyReport  = explore.VerifyReport
	ExploreReport        = explore.Report
)

// ExtractFromTests walks opts.Root read-only, statically parses test cases from
// TS/JS, Python, Rust, and Go sources, applies deterministic reservoir sampling,
// and returns a structured pig-porter case/suite report.
func ExtractFromTests(opts FromTestsOptions) (*FromTestsReport, error) {
	return fromtests.Extract(opts)
}

// ExploreStateMachine runs deterministic BFS + W-method exploration against run.
func ExploreStateMachine(ctx context.Context, cfg ExploreConfig, run ExploreRunner) (*ExploreGraph, error) {
	return explore.Explore(ctx, cfg, run)
}

// VerifyStateMachine executes W-method distinguishing-suffix verification and
// minimal counterexample shrinking against cand.
func VerifyStateMachine(ctx context.Context, g *ExploreGraph, ref, cand ExploreRunner) (*ExploreVerifyReport, error) {
	return explore.Verify(ctx, g, ref, cand)
}

// ExploreSpec loads a JSON state-machine spec file, explores its transition
// graph, and verifies any declared candidateStates using W-method suffixes.
func ExploreSpec(ctx context.Context, specPath string, bounds ExploreBounds, seed int64) (*ExploreReport, error) {
	return explore.RunSpec(ctx, specPath, bounds, seed)
}
