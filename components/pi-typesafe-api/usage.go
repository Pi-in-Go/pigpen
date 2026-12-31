package pitypesafe

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultUSDPerMTok mirrors the $42-per-billion-input-token rate the original's README quotes, so a spend cap
// means something before anyone configures a price. TypeSafe bills input tokens only; output is free.
const DefaultUSDPerMTok = 0.042

const (
	keepDays     = 31
	usageVersion = 1
	// LockWait is the longest an update waits for the ledger lock. A request that cannot get it keeps its
	// delta and adds it with the next update.
	LockWait = 200 * time.Millisecond
	// LockStale is the age after which a lock file belongs to a process that died while holding it.
	LockStale   = 5 * time.Second
	lockRetryMS = 2 * time.Millisecond
)

// UsageTotals are counters for one window (a session, or one local day).
type UsageTotals struct {
	RequestsStarted   int `json:"requestsStarted"`
	RequestsSucceeded int `json:"requestsSucceeded"`
	RequestsFailed    int `json:"requestsFailed"`
	InputTokens       int `json:"inputTokens"`
	OutputTokens      int `json:"outputTokens"`
}

// UsageReport is one day of persisted totals plus the cost estimate for that day.
type UsageReport struct {
	UsageTotals
	Day          string
	EstimatedUSD float64
}

// DayRecord is one stored day: totals plus the cost recorded request by request, and the input tokens it covers.
type DayRecord struct {
	UsageTotals
	CostUSD           *float64 `json:"costUsd,omitempty"`
	CostedInputTokens *int     `json:"costedInputTokens,omitempty"`
}

// SpendCaps are client-side spend caps. A zero field is unlimited. A cap that is reached raises a budget
// error before the next request leaves the process.
type SpendCaps struct {
	MaxRequests          int
	MaxRequestsPerDay    int
	MaxInputTokensPerDay int
	MaxUSDPerDay         float64
}

// BlockedCapName names a reached cap.
type BlockedCapName string

// The day caps.
const (
	CapRequestsPerDay    BlockedCapName = "requestsPerDay"
	CapInputTokensPerDay BlockedCapName = "inputTokensPerDay"
	CapUSDPerDay         BlockedCapName = "usdPerDay"
)

// BlockedCap is the cap that stops the next request, with what it allows and what has been used today.
type BlockedCap struct {
	Cap   BlockedCapName
	Limit float64
	Used  float64
	Day   string
}

var dayPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// LocalDay is the local calendar day of t as YYYY-MM-DD.
func LocalDay(t time.Time) string { return t.Format("2006-01-02") }

// UsagePath is the stored ledger, alongside the key store so one directory holds every file of this package.
func UsagePath() string { return filepath.Join(TypeSafeDir(), "usage.json") }

// EstimateUSD is the input-token cost, rounded to a micro-dollar so the number stays readable.
func EstimateUSD(inputTokens int, usdPerMTok float64) float64 {
	return math.Floor(float64(inputTokens)*usdPerMTok/1e6*1e6+0.5) / 1e6
}

// EmptyTotals returns zeroed counters.
func EmptyTotals() UsageTotals { return UsageTotals{} }

// CapsFromEnvironment reads the caps a headless run may set without code: PI_TYPESAFE_MAX_USD_PER_DAY and its
// siblings. getenv nil uses the process environment. Values that are not positive numbers are ignored.
func CapsFromEnvironment(getenv func(string) string) SpendCaps {
	if getenv == nil {
		getenv = os.Getenv
	}
	number := func(name string) float64 {
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			return 0
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		return v
	}
	return SpendCaps{
		MaxRequestsPerDay:    int(math.Floor(number("PI_TYPESAFE_MAX_REQUESTS_PER_DAY"))),
		MaxInputTokensPerDay: int(math.Floor(number("PI_TYPESAFE_MAX_INPUT_TOKENS_PER_DAY"))),
		MaxUSDPerDay:         number("PI_TYPESAFE_MAX_USD_PER_DAY"),
	}
}

// MergeCaps combines an explicit cap with the environment's; the lowest set value wins, so the environment may
// lower an explicit cap and never raise it. The session cap comes from the explicit caps only.
func MergeCaps(explicit, environment SpendCaps) SpendCaps {
	lowestInt := func(a, b int) int {
		switch {
		case a == 0:
			return b
		case b == 0:
			return a
		}
		return min(a, b)
	}
	lowestFloat := func(a, b float64) float64 {
		switch {
		case a == 0:
			return b
		case b == 0:
			return a
		}
		return math.Min(a, b)
	}
	return SpendCaps{
		MaxRequests:          explicit.MaxRequests,
		MaxRequestsPerDay:    lowestInt(explicit.MaxRequestsPerDay, environment.MaxRequestsPerDay),
		MaxInputTokensPerDay: lowestInt(explicit.MaxInputTokensPerDay, environment.MaxInputTokensPerDay),
		MaxUSDPerDay:         lowestFloat(explicit.MaxUSDPerDay, environment.MaxUSDPerDay),
	}
}

// LedgerOptions configure OpenUsageLedger.
type LedgerOptions struct {
	// Path defaults to UsagePath(); tests point it at a temporary file.
	Path string
	// Now is the clock for the local day and for rollover; injectable for tests.
	Now func() time.Time
	// UsdPerMTok is the rate for input tokens that have no recorded cost: requests recorded without one, and
	// days from an older ledger file. Nil defaults to DefaultUSDPerMTok; 0 means free.
	UsdPerMTok *float64
}

// UsageLedger is one day of persisted request, token, and cost totals, plus the caps that stop the next
// request. The file is the record for every process: each update adds its delta to the file's current content
// under a lock, and Today, Blocked, and Describe read the file, so a cap counts every process that writes it.
// A delta that cannot be written in time stays in this process and is added with its next update. Reads are
// defensive, writes are atomic and best-effort, and a day rolls over on the local date.
type UsageLedger interface {
	Path() string
	UsdPerMTok() float64
	// Today returns today's totals, after any rollover.
	Today() UsageReport
	// RecordStart counts the attempt before it is submitted; a request that never returns still counts.
	RecordStart()
	// RecordSuccess records the request's tokens and, when usd is passed, its cost at its own price.
	RecordSuccess(inputTokens, outputTokens int, usd ...float64)
	RecordFailure()
	// Blocked returns the reached day cap that blocks the next request, or nil. The caller owns the caps.
	Blocked(caps SpendCaps) *BlockedCap
	// Describe is one line for status output: today's requests, tokens, and cost, with the caps that apply.
	Describe(caps SpendCaps) string
	// Flush adds to the file any delta this process still holds.
	Flush()
}

type fileLedger struct {
	mu         sync.Mutex
	path       string
	now        func() time.Time
	usdPerMTok float64
	pending    map[string]DayRecord
}

// OpenUsageLedger opens (or starts) the ledger file.
func OpenUsageLedger(opts LedgerOptions) UsageLedger {
	l := &fileLedger{path: opts.Path, now: opts.Now, pending: map[string]DayRecord{}}
	if l.path == "" {
		l.path = UsagePath()
	}
	if l.now == nil {
		l.now = time.Now
	}
	if opts.UsdPerMTok != nil && !math.IsNaN(*opts.UsdPerMTok) && !math.IsInf(*opts.UsdPerMTok, 0) && *opts.UsdPerMTok >= 0 {
		l.usdPerMTok = *opts.UsdPerMTok
	} else {
		l.usdPerMTok = DefaultUSDPerMTok
	}
	return l
}

func count(v any) int {
	f, ok := v.(float64)
	if !ok || f < 0 || f != math.Floor(f) || f > 1<<53-1 {
		return 0
	}
	return int(f)
}

func totalsOfMap(raw map[string]any) UsageTotals {
	return UsageTotals{
		RequestsStarted:   count(raw["requestsStarted"]),
		RequestsSucceeded: count(raw["requestsSucceeded"]),
		RequestsFailed:    count(raw["requestsFailed"]),
		InputTokens:       count(raw["inputTokens"]),
		OutputTokens:      count(raw["outputTokens"]),
	}
}

func dayOf(value any) DayRecord {
	raw, _ := value.(map[string]any)
	record := DayRecord{UsageTotals: totalsOfMap(raw)}
	cost, costOK := raw["costUsd"].(float64)
	costed, costedOK := raw["costedInputTokens"].(float64)
	if costOK && !math.IsNaN(cost) && !math.IsInf(cost, 0) && cost >= 0 &&
		costedOK && costed >= 0 && costed == math.Floor(costed) && costed <= 1<<53-1 {
		c := cost
		ci := int(costed)
		record.CostUSD = &c
		record.CostedInputTokens = &ci
	}
	return record
}

// readDays is defensive: a missing or corrupt file is empty; ok is false when the file exists but cannot be
// read, so the caller never replaces a ledger it could not see.
func readDays(path string) (map[string]DayRecord, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]DayRecord{}, true
		}
		return nil, false
	}
	out := map[string]DayRecord{}
	var parsed map[string]any
	if json.Unmarshal(data, &parsed) != nil {
		return out, true
	}
	days, ok := parsed["days"].(map[string]any)
	if !ok {
		return out, true
	}
	for day, totals := range days {
		if dayPattern.MatchString(day) {
			out[day] = dayOf(totals)
		}
	}
	return out, true
}

func keepRecent(days map[string]DayRecord, today string) map[string]DayRecord {
	names := make([]string, 0, len(days))
	for n := range days {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > keepDays {
		names = names[len(names)-keepDays:]
	}
	out := map[string]DayRecord{}
	for _, n := range names {
		out[n] = days[n]
	}
	if _, ok := days[today]; !ok {
		out[today] = DayRecord{}
	} else {
		out[today] = days[today]
	}
	return out
}

// addDay returns base plus delta. Cost fields appear once either side has them, so a day from an older file
// stays as it was until a cost is recorded.
func addDay(base, delta DayRecord) DayRecord {
	out := DayRecord{UsageTotals: UsageTotals{
		RequestsStarted:   base.RequestsStarted + delta.RequestsStarted,
		RequestsSucceeded: base.RequestsSucceeded + delta.RequestsSucceeded,
		RequestsFailed:    base.RequestsFailed + delta.RequestsFailed,
		InputTokens:       base.InputTokens + delta.InputTokens,
		OutputTokens:      base.OutputTokens + delta.OutputTokens,
	}}
	if base.CostUSD != nil || delta.CostUSD != nil {
		var baseCost, deltaCost float64
		if base.CostUSD != nil {
			baseCost = *base.CostUSD
		}
		if delta.CostUSD != nil {
			deltaCost = *delta.CostUSD
		}
		cost := math.Round((baseCost+deltaCost)*1e12) / 1e12
		var baseCosted, deltaCosted int
		if base.CostedInputTokens != nil {
			baseCosted = *base.CostedInputTokens
		}
		if delta.CostedInputTokens != nil {
			deltaCosted = *delta.CostedInputTokens
		}
		costed := baseCosted + deltaCosted
		out.CostUSD = &cost
		out.CostedInputTokens = &costed
	}
	return out
}

// writeDays is owner-only, atomic, and best-effort: a ledger this process cannot write never fails a request.
func writeDays(path string, days map[string]DayRecord) bool {
	body, err := json.MarshalIndent(map[string]any{"version": usageVersion, "days": days}, "", "  ")
	if err != nil {
		return false
	}
	return writeOwnerOnly(path, append(body, '\n')) == nil
}

type lockProbe struct {
	acquired    bool
	release     func()
	stale       bool
	unavailable bool
}

func probeLock(lock string, now time.Time) lockProbe {
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_ = f.Close()
		return lockProbe{acquired: true, release: func() { _ = os.Remove(lock) }}
	}
	if !os.IsExist(err) {
		return lockProbe{unavailable: true}
	}
	info, statErr := os.Stat(lock)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return lockProbe{stale: true}
		}
		return lockProbe{unavailable: true}
	}
	if now.Sub(info.ModTime()) > LockStale {
		if rmErr := os.Remove(lock); rmErr != nil && !os.IsNotExist(rmErr) {
			return lockProbe{unavailable: true}
		}
		return lockProbe{stale: true}
	}
	return lockProbe{}
}

func takeLock(lock string) (func(), bool) {
	deadline := time.Now().Add(LockWait)
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		return nil, false
	}
	for {
		p := probeLock(lock, time.Now())
		switch {
		case p.acquired:
			return p.release, true
		case p.unavailable:
			return nil, false
		case p.stale:
			if !time.Now().Before(deadline) {
				return nil, false
			}
			continue
		default:
			if !time.Now().Before(deadline) {
				return nil, false
			}
			time.Sleep(lockRetryMS)
		}
	}
}

func (l *fileLedger) Path() string        { return l.path }
func (l *fileLedger) UsdPerMTok() float64 { return l.usdPerMTok }

// costOf is recorded costs plus an estimate for the input tokens that have none.
func (l *fileLedger) costOf(day DayRecord) float64 {
	var recorded float64
	if day.CostUSD != nil {
		recorded = *day.CostUSD
	}
	var costed int
	if day.CostedInputTokens != nil {
		costed = *day.CostedInputTokens
	}
	uncosted := max(0, day.InputTokens-costed)
	return math.Round((recorded+EstimateUSD(uncosted, l.usdPerMTok))*1e6) / 1e6
}

func (l *fileLedger) report(day DayRecord, name string) UsageReport {
	return UsageReport{UsageTotals: day.UsageTotals, Day: name, EstimatedUSD: l.costOf(day)}
}

// current reads the file's current content for today plus whatever this process still holds.
func (l *fileLedger) current() (string, DayRecord) {
	day := LocalDay(l.now())
	stored, ok := readDays(l.path)
	var base DayRecord
	if ok {
		base = stored[day]
	}
	if pending, has := l.pending[day]; has {
		return day, addDay(base, pending)
	}
	return day, base
}

func (l *fileLedger) flushLocked() {
	if len(l.pending) == 0 {
		return
	}
	release, ok := takeLock(l.path + ".lock")
	if !ok {
		return
	}
	defer release()
	stored, readable := readDays(l.path)
	if !readable {
		return
	}
	for day, delta := range l.pending {
		stored[day] = addDay(stored[day], delta)
	}
	if writeDays(l.path, keepRecent(stored, LocalDay(l.now()))) {
		l.pending = map[string]DayRecord{}
	}
}

func (l *fileLedger) add(delta DayRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	day := LocalDay(l.now())
	l.pending[day] = addDay(l.pending[day], delta)
	l.flushLocked()
}

func (l *fileLedger) Flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLocked()
}

func (l *fileLedger) Today() UsageReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	day, totals := l.current()
	return l.report(totals, day)
}

func (l *fileLedger) RecordStart() {
	l.add(DayRecord{UsageTotals: UsageTotals{RequestsStarted: 1}})
}

func (l *fileLedger) RecordSuccess(in, out int, usd ...float64) {
	input := max(in, 0)
	output := max(out, 0)
	delta := DayRecord{UsageTotals: UsageTotals{RequestsSucceeded: 1, InputTokens: input, OutputTokens: output}}
	if len(usd) > 0 && !math.IsNaN(usd[0]) && !math.IsInf(usd[0], 0) && usd[0] >= 0 {
		cost := usd[0]
		costed := input
		delta.CostUSD = &cost
		delta.CostedInputTokens = &costed
	}
	l.add(delta)
}

func (l *fileLedger) RecordFailure() {
	l.add(DayRecord{UsageTotals: UsageTotals{RequestsFailed: 1}})
}

func (l *fileLedger) Blocked(caps SpendCaps) *BlockedCap {
	l.mu.Lock()
	defer l.mu.Unlock()
	day, totals := l.current()
	checks := []struct {
		cap   BlockedCapName
		limit float64
		used  float64
	}{
		{CapRequestsPerDay, float64(caps.MaxRequestsPerDay), float64(totals.RequestsStarted)},
		{CapInputTokensPerDay, float64(caps.MaxInputTokensPerDay), float64(totals.InputTokens)},
		{CapUSDPerDay, caps.MaxUSDPerDay, l.costOf(totals)},
	}
	for _, c := range checks {
		if c.limit > 0 && c.used >= c.limit {
			return &BlockedCap{Cap: c.cap, Limit: c.limit, Used: c.used, Day: day}
		}
	}
	return nil
}

func (l *fileLedger) Describe(caps SpendCaps) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	day, totals := l.current()
	cur := l.report(totals, day)
	var limits []string
	if caps.MaxRequestsPerDay > 0 {
		limits = append(limits, fmt.Sprintf("%d/%d requests", cur.RequestsStarted, caps.MaxRequestsPerDay))
	}
	if caps.MaxInputTokensPerDay > 0 {
		limits = append(limits, fmt.Sprintf("%d/%d input tokens", cur.InputTokens, caps.MaxInputTokensPerDay))
	}
	if caps.MaxUSDPerDay > 0 {
		limits = append(limits, fmt.Sprintf("$%.4f/$%.2f", cur.EstimatedUSD, caps.MaxUSDPerDay))
	}
	tail := "; no daily cap"
	if len(limits) > 0 {
		tail = "; caps " + strings.Join(limits, ", ")
	}
	return fmt.Sprintf("%d requests today (%d ok, %d failed), %d input / %d output tokens, ~$%.4f%s",
		cur.RequestsStarted, cur.RequestsSucceeded, cur.RequestsFailed, cur.InputTokens, cur.OutputTokens, cur.EstimatedUSD, tail)
}
