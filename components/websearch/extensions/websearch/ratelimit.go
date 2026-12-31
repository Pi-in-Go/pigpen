package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ports of brave-rate-limit.ts and duckduckgo-rate-limit.ts.

func formatWait(ms int64) string {
	seconds := int64(math.Ceil(float64(ms) / 1000))
	if seconds < 60 {
		return strconv.FormatInt(seconds, 10) + "s"
	}
	minutes := int64(math.Ceil(float64(seconds) / 60))
	if minutes < 60 {
		return strconv.FormatInt(minutes, 10) + "m"
	}
	return strconv.FormatInt(int64(math.Ceil(float64(minutes)/60)), 10) + "h"
}

func sleepCtx(ctx context.Context, ms int64) error {
	if ctx.Err() != nil {
		return errors.New("Aborted")
	}
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return errors.New("Aborted")
	case <-t.C:
		return nil
	}
}

func splitHeaderNumbers(value string) []float64 {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			out = append(out, math.NaN())
		} else {
			out = append(out, f)
		}
	}
	return out
}

var bravePolicyWindowRE = regexp.MustCompile(`(?i)(?:^|;)\s*w=(\d+(?:\.\d+)?)(?:\s*(?:;|$))`)

func splitBravePolicyWindows(value string) []float64 {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		m := bravePolicyWindowRE.FindStringSubmatch(strings.TrimSpace(p))
		if m == nil {
			out = append(out, math.NaN())
			continue
		}
		f, err := strconv.ParseFloat(m[1], 64)
		if err != nil || f < 0 {
			out = append(out, math.NaN())
		} else {
			out = append(out, f)
		}
	}
	return out
}

type braveRateLimitBucket struct {
	limit, remaining, resetSeconds float64
	windowSeconds                  float64
	hasWindow                      bool
}

func parseBraveRateLimitHeaders(headers http.Header) []braveRateLimitBucket {
	limits := splitHeaderNumbers(headers.Get("x-ratelimit-limit"))
	remaining := splitHeaderNumbers(headers.Get("x-ratelimit-remaining"))
	resets := splitHeaderNumbers(headers.Get("x-ratelimit-reset"))
	windows := splitBravePolicyWindows(headers.Get("x-ratelimit-policy"))
	count := max(len(limits), len(remaining), len(resets), len(windows))
	var out []braveRateLimitBucket
	for i := range count {
		limit, left, reset := math.NaN(), math.NaN(), math.NaN()
		if i < len(limits) {
			limit = limits[i]
		}
		if i < len(remaining) {
			left = remaining[i]
		}
		if i < len(resets) {
			reset = resets[i]
		}
		if math.IsNaN(limit) || math.IsNaN(left) || math.IsNaN(reset) || limit < 0 || left < 0 || reset < 0 {
			continue
		}
		b := braveRateLimitBucket{limit: limit, remaining: left, resetSeconds: reset}
		if i < len(windows) && !math.IsNaN(windows[i]) {
			b.windowSeconds, b.hasWindow = windows[i], true
		}
		out = append(out, b)
	}
	return out
}

func parseRetryAfterMs(headers http.Header, now int64) (int64, bool) {
	value := strings.TrimSpace(headers.Get("retry-after"))
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(seconds) && seconds >= 0 {
		return int64(seconds * 1000), true
	}
	if t, err := http.ParseTime(value); err == nil {
		delay := t.UnixMilli() - now
		if delay < 0 {
			delay = 0
		}
		return delay, true
	}
	return 0, false
}

func exhaustedBraveBuckets(headers http.Header) []braveRateLimitBucket {
	var out []braveRateLimitBucket
	for _, b := range parseBraveRateLimitHeaders(headers) {
		if b.limit > 0 && b.remaining == 0 {
			out = append(out, b)
		}
	}
	return out
}

const (
	braveSafetyMarginMs = int64(100)
	braveMaxWaitMs      = int64(30_000)
)

type braveRateLimitCoordinator struct {
	queueMu      sync.Mutex
	mu           sync.Mutex
	blockedUntil int64
	now          func() int64
}

func newBraveRateLimitCoordinator() *braveRateLimitCoordinator {
	return &braveRateLimitCoordinator{now: func() int64 { return time.Now().UnixMilli() }}
}

var braveRateLimit = newBraveRateLimitCoordinator()

func (c *braveRateLimitCoordinator) blockFor(delayMs int64, addMargin bool) {
	delay := max(int64(0), delayMs)
	if addMargin {
		delay += braveSafetyMarginMs
	}
	c.mu.Lock()
	if until := c.now() + delay; until > c.blockedUntil {
		c.blockedUntil = until
	}
	c.mu.Unlock()
}

func (c *braveRateLimitCoordinator) waitForAvailability(ctx context.Context) error {
	for {
		c.mu.Lock()
		wait := c.blockedUntil - c.now()
		c.mu.Unlock()
		if wait <= 0 {
			return nil
		}
		if wait > braveMaxWaitMs {
			return fmt.Errorf("Brave Search quota exhausted; estimated reset in %s. Refusing to wait longer than %s inside one search call.", formatWait(wait), formatWait(braveMaxWaitMs))
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *braveRateLimitCoordinator) observe(headers http.Header) {
	exhausted := exhaustedBraveBuckets(headers)
	if len(exhausted) == 0 {
		return
	}
	reset := int64(0)
	for _, b := range exhausted {
		if v := int64(b.resetSeconds * 1000); v > reset {
			reset = v
		}
	}
	c.blockFor(reset, true)
}

func (c *braveRateLimitCoordinator) retryDelay(headers http.Header) (int64, bool) {
	now := c.now()
	advertised, hasAdvertised := parseRetryAfterMs(headers, now)
	exhausted := exhaustedBraveBuckets(headers)
	var bucketDelay int64
	hasBucket := false
	for _, b := range exhausted {
		if v := int64(b.resetSeconds * 1000); !hasBucket || v > bucketDelay {
			bucketDelay, hasBucket = v, true
		}
	}
	if !hasAdvertised && !hasBucket {
		return 0, false
	}
	delay := max(advertised, bucketDelay)
	return delay + braveSafetyMarginMs, true
}

func (c *braveRateLimitCoordinator) recordRetryDelay(delayMs int64) { c.blockFor(delayMs, false) }

// run serializes operations and waits out a recorded cooldown first.
func (c *braveRateLimitCoordinator) run(ctx context.Context, operation func() (*http.Response, error)) (*http.Response, error) {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if err := c.waitForAvailability(ctx); err != nil {
		return nil, err
	}
	return operation()
}

// resetBraveRateLimit replaces the coordinator state (tests).
func resetBraveRateLimit(now func() int64) {
	braveRateLimit.mu.Lock()
	if now != nil {
		braveRateLimit.now = now
	} else {
		braveRateLimit.now = func() int64 { return time.Now().UnixMilli() }
	}
	braveRateLimit.blockedUntil = 0
	braveRateLimit.mu.Unlock()
}

// ---- DuckDuckGo ---------------------------------------------------------------------------

const browserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

var duckDuckGoBotCheckRE = regexp.MustCompile(`(?i)(?:class\s*=\s*["'][^"']*\banomaly-modal__box\b|id\s*=\s*["']challenge-form["'])`)

type duckDuckGoRateLimitOptions struct {
	minIntervalMs int64
	windowMs      int64
	maxStarts     int
	cooldownMs    int64
	maxCooldownMs int64
	timeoutMs     int64
	statePath     string
	now           func() int64
}

func defaultDuckDuckGoRateLimitOptions(maxStarts int) *duckDuckGoRateLimitOptions {
	return &duckDuckGoRateLimitOptions{
		minIntervalMs: 10_000,
		windowMs:      10 * 60_000,
		maxStarts:     max(1, maxStarts),
		cooldownMs:    30 * 60_000,
		maxCooldownMs: 2 * 60 * 60_000,
		timeoutMs:     30_000,
		statePath:     filepath.Join(ConfigDir(), "duckduckgo-cooldown.json"),
		now:           func() int64 { return time.Now().UnixMilli() },
	}
}

type duckDuckGoCooldown struct{ BlockedUntil, NextCooldownMs int64 }

type duckDuckGoRateLimit struct {
	mu       sync.Mutex
	starts   []int64
	cooldown duckDuckGoCooldown
	waiting  int
	opts     *duckDuckGoRateLimitOptions
}

func newDuckDuckGoRateLimit(opts *duckDuckGoRateLimitOptions) *duckDuckGoRateLimit {
	return &duckDuckGoRateLimit{opts: opts, cooldown: duckDuckGoCooldown{NextCooldownMs: opts.cooldownMs}}
}

var duckDuckGoLimiterMu sync.Mutex
var duckDuckGoLimiter *duckDuckGoRateLimit

func getDuckDuckGoRateLimit() *duckDuckGoRateLimit {
	duckDuckGoLimiterMu.Lock()
	defer duckDuckGoLimiterMu.Unlock()
	if duckDuckGoLimiter == nil {
		duckDuckGoLimiter = newDuckDuckGoRateLimit(defaultDuckDuckGoRateLimitOptions(10))
	}
	return duckDuckGoLimiter
}

// resetDuckDuckGoRateLimit replaces the limiter (tests); nil discards it so the defaults are
// rebuilt lazily with the config directory that is current at the next search.
func resetDuckDuckGoRateLimit(opts *duckDuckGoRateLimitOptions) {
	duckDuckGoLimiterMu.Lock()
	defer duckDuckGoLimiterMu.Unlock()
	if opts == nil {
		duckDuckGoLimiter = nil
		return
	}
	if opts.now == nil {
		opts.now = func() int64 { return time.Now().UnixMilli() }
	}
	if opts.timeoutMs == 0 {
		opts.timeoutMs = 30_000
	}
	if opts.cooldownMs == 0 {
		opts.cooldownMs = 30 * 60_000
	}
	if opts.maxCooldownMs == 0 {
		opts.maxCooldownMs = 2 * 60 * 60_000
	}
	if opts.windowMs == 0 {
		opts.windowMs = 10 * 60_000
	}
	if opts.maxStarts == 0 {
		opts.maxStarts = 10
	}
	duckDuckGoLimiter = newDuckDuckGoRateLimit(opts)
}

type duckDuckGoBotCheckError struct{ Status int }

func (e *duckDuckGoBotCheckError) Error() string {
	return fmt.Sprintf("DuckDuckGo blocked the request with a bot check (HTTP %d, rate limited); use another search provider", e.Status)
}

func duckDuckGoCooldownError(remaining int64) error {
	return fmt.Errorf("DuckDuckGo showed a bot check recently; not retrying for %s so the block can clear (rate limited); use another search provider", formatWait(remaining))
}

func (l *duckDuckGoRateLimit) loadSharedCooldown() {
	if l.opts.statePath == "" {
		return
	}
	data, err := os.ReadFile(l.opts.statePath)
	if err != nil {
		return
	}
	var saved duckDuckGoCooldown
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	if saved.NextCooldownMs <= 0 {
		return
	}
	now := l.opts.now()
	if saved.BlockedUntil > now+l.opts.maxCooldownMs {
		return
	}
	if saved.BlockedUntil >= l.cooldown.BlockedUntil {
		l.cooldown = duckDuckGoCooldown{BlockedUntil: saved.BlockedUntil, NextCooldownMs: min(saved.NextCooldownMs, l.opts.maxCooldownMs)}
	}
}

func (l *duckDuckGoRateLimit) saveSharedCooldown() {
	if l.opts.statePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(l.opts.statePath), 0o700)
	data, err := json.Marshal(l.cooldown)
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d.tmp", l.opts.statePath, os.Getpid())
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, l.opts.statePath)
	}
}

func (l *duckDuckGoRateLimit) throwIfBlocked(now int64) error {
	l.loadSharedCooldown()
	if remaining := l.cooldown.BlockedUntil - now; remaining > 0 {
		return duckDuckGoCooldownError(remaining)
	}
	return nil
}

func (l *duckDuckGoRateLimit) nextSlot(now int64, count int) int64 {
	starts := append([]int64{}, l.starts...)
	slot := now
	for range count {
		prev := int64(math.MinInt64)
		if len(starts) > 0 {
			prev = starts[len(starts)-1]
		}
		if prev > math.MinInt64/2 {
			slot = max(now, prev+l.opts.minIntervalMs)
		}
		if len(starts) >= l.opts.maxStarts {
			slot = max(slot, starts[len(starts)-l.opts.maxStarts]+l.opts.windowMs)
		}
		starts = append(starts, slot)
	}
	return slot
}

func (l *duckDuckGoRateLimit) busyError(waitMs int64) error {
	return fmt.Errorf("DuckDuckGo is limited to one search every %s and %d every %s in this process to avoid its bot check; the next free slot is in %s (rate limited); use another search provider",
		formatWait(l.opts.minIntervalMs), l.opts.maxStarts, formatWait(l.opts.windowMs), formatWait(waitMs))
}

func (l *duckDuckGoRateLimit) run(ctx context.Context, operation func(context.Context) (*SearchResponse, error)) (*SearchResponse, error) {
	if ctx.Err() != nil {
		return nil, errors.New("Aborted")
	}
	now := l.opts.now()
	latestStart := now + max(int64(0), l.opts.timeoutMs-10_000)
	l.mu.Lock()
	if err := l.throwIfBlocked(now); err != nil {
		l.mu.Unlock()
		return nil, err
	}
	slot := l.nextSlot(now, l.waiting+1)
	if slot > latestStart {
		err := l.busyError(slot - now)
		l.mu.Unlock()
		return nil, err
	}
	l.waiting++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.waiting--
		l.mu.Unlock()
	}()
	// Serialize the actual searches and wait for this search's slot.
	l.mu.Lock()
	for {
		if ctx.Err() != nil {
			l.mu.Unlock()
			return nil, errors.New("Aborted")
		}
		now = l.opts.now()
		if err := l.throwIfBlocked(now); err != nil {
			l.mu.Unlock()
			return nil, err
		}
		slot := l.nextSlot(now, 1)
		if slot <= now {
			l.starts = append(l.starts, now)
			if len(l.starts) > l.opts.maxStarts {
				l.starts = l.starts[len(l.starts)-l.opts.maxStarts:]
			}
			break
		}
		if slot > latestStart {
			err := l.busyError(slot - now)
			l.mu.Unlock()
			return nil, err
		}
		l.mu.Unlock()
		if err := sleepCtx(ctx, slot-now); err != nil {
			return nil, err
		}
		l.mu.Lock()
	}
	defer l.mu.Unlock()
	searchCtx, cancel := context.WithTimeout(ctx, time.Duration(l.opts.timeoutMs)*time.Millisecond)
	defer cancel()
	result, err := operation(searchCtx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("Aborted")
		}
		if searchCtx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("DuckDuckGo request timed out after %s", formatWait(l.opts.timeoutMs))
		}
		var bot *duckDuckGoBotCheckError
		if errors.As(err, &bot) {
			l.loadSharedCooldown()
			now = l.opts.now()
			if l.cooldown.BlockedUntil <= now {
				pause := l.cooldown.NextCooldownMs
				l.cooldown = duckDuckGoCooldown{BlockedUntil: now + pause, NextCooldownMs: min(pause*2, l.opts.maxCooldownMs)}
				l.saveSharedCooldown()
			}
		}
		return nil, err
	}
	l.loadSharedCooldown()
	if l.cooldown.NextCooldownMs != l.opts.cooldownMs && l.cooldown.BlockedUntil <= l.opts.now() {
		l.cooldown.NextCooldownMs = l.opts.cooldownMs
		l.saveSharedCooldown()
	}
	return result, nil
}
