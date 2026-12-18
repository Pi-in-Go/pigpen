package gates

const (
	// GateStatusPass indicates all checks passed without degradation.
	GateStatusPass = "pass"
	// GateStatusFail indicates a hard gate failure.
	GateStatusFail = "fail"
	// GateStatusDegraded indicates checks passed only because an optional tool/mode was skipped or fell back.
	GateStatusDegraded = "degraded"
)

// AggregateGateStatus combines component gate statuses ("pass" | "fail" | "degraded").
// Any "fail" yields ("fail", false). Any "degraded" yields ("degraded", !strict).
// Otherwise ("pass", true).
func AggregateGateStatus(strict bool, statuses ...string) (status string, ok bool) {
	hasDegraded := false
	for _, s := range statuses {
		switch s {
		case GateStatusFail:
			return GateStatusFail, false
		case GateStatusDegraded:
			hasDegraded = true
		}
	}
	if hasDegraded {
		return GateStatusDegraded, !strict
	}
	return GateStatusPass, true
}
