package main

import (
	"strings"
	"sync"
	"time"
)

const (
	diagnosticsBucketDuration = time.Minute
	diagnosticsBucketSeconds  = int64(diagnosticsBucketDuration / time.Second)
	diagnosticsBucketCount    = int64(24 * 60)
)

// deliveryStats is a rolling count over the last 24 hours.
type deliveryStats struct {
	Received int `json:"received"`
	Posted   int `json:"posted"`
	Thaws    int `json:"thaws"`
	Retries  int `json:"retries"`
	Failures int `json:"failures"`
}

// deliveryStatus is the diagnostic payload exposed in subscriptionStatus.
// It never contains credentials, message bodies or message identifiers.
type deliveryStatus struct {
	Trusted        bool          `json:"trusted"`
	AckEnabled     bool          `json:"ack_enabled"`
	LastHeartbeat  string        `json:"last_heartbeat,omitempty"`
	ReplayState    string        `json:"replay_state"`
	WakeStrategy   string        `json:"wake_strategy,omitempty"`
	WakeResult     string        `json:"wake_result,omitempty"`
	LastWakeAt     string        `json:"last_wake_at,omitempty"`
	LastResult     string        `json:"last_result,omitempty"`
	LastFailure    string        `json:"last_failure,omitempty"`
	LastFailureAt  string        `json:"last_failure_at,omitempty"`
	LastDeliveryAt string        `json:"last_delivery_at,omitempty"`
	LastSuccessAt  string        `json:"last_success_at,omitempty"`
	LatencyMs      int64         `json:"latency_ms"`
	Stats          deliveryStats `json:"stats"`
}

type diagnosticsBucket struct {
	received int
	posted   int
	thaws    int
	retries  int
	failures int
}

type diagnostics struct {
	mu  sync.Mutex
	now func() time.Time // test hook; nil uses time.Now

	lastHeartbeat  time.Time
	replayState    string
	wakeStrategy   string
	wakeResult     string
	lastWakeAt     time.Time
	lastResult     string
	lastFailure    string
	lastFailureAt  time.Time
	lastDeliveryAt time.Time
	lastSuccessAt  time.Time
	latencyMs      int64

	buckets      map[int64]*diagnosticsBucket
	prunedMinute int64
	pruned       bool
}

func (d *diagnostics) clock() time.Time {
	if d.now != nil {
		return d.now().UTC()
	}
	return time.Now().UTC()
}

func cleanDiagnosticToken(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) > max {
		value = value[:max]
	}
	for i := range len(value) {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			continue
		}
		return ""
	}
	return value
}

func formatDiagnosticTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// pruneLocked drops buckets that are at least 24 hours old relative to minute.
func (d *diagnostics) pruneLocked(minute int64) {
	if d.pruned && d.prunedMinute == minute {
		return
	}
	cutoff := minute - diagnosticsBucketCount
	for key := range d.buckets {
		if key <= cutoff {
			delete(d.buckets, key)
		}
	}
	d.prunedMinute = minute
	d.pruned = true
}

func (d *diagnostics) bucketLocked(now time.Time) *diagnosticsBucket {
	minute := now.Unix() / diagnosticsBucketSeconds
	d.pruneLocked(minute)
	if d.buckets == nil {
		d.buckets = make(map[int64]*diagnosticsBucket)
	}
	bucket := d.buckets[minute]
	if bucket == nil {
		bucket = &diagnosticsBucket{}
		d.buckets[minute] = bucket
	}
	return bucket
}

func (s *Subscription) heartbeat() {
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastHeartbeat = d.clock()
}

// setReplay records the stream replay state: live, replaying or unsupported.
func (s *Subscription) setReplay(state string) {
	state = cleanDiagnosticToken(state, 32)
	switch state {
	case "live", "replaying", "unsupported":
	default:
		state = "unknown"
	}
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	d.replayState = state
}

func (s *Subscription) received() {
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	d.bucketLocked(now).received++
}

// woke records the last wake attempt. A result of "thawed" counts as a
// successful thaw.
func (s *Subscription) woke(strategy, result string) {
	strategy = cleanDiagnosticToken(strategy, 32)
	result = cleanDiagnosticToken(result, 32)
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	d.wakeStrategy = strategy
	d.wakeResult = result
	d.lastWakeAt = now
	if result == "thawed" {
		d.bucketLocked(now).thaws++
	}
}

func (s *Subscription) retried() {
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	d.bucketLocked(now).retries++
}

// completed records a terminal delivery outcome.
// Only a posted receipt confirms submission to the Android notification manager.
// Failure outcomes: failed, timeout, stopped, permission_denied, invalid,
// expired, queue_full.
func (s *Subscription) completed(status string, elapsed time.Duration) {
	status = cleanDiagnosticToken(status, 32)
	switch status {
	case "posted", "duplicate", "filtered", "expired", "permission_denied", "invalid", "failed", "timeout", "stopped", "dispatched", "queue_full":
	default:
		status = "unknown"
	}
	if elapsed < 0 {
		elapsed = 0
	}
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	d.lastResult = status
	d.lastDeliveryAt = now
	d.latencyMs = elapsed.Milliseconds()
	bucket := d.bucketLocked(now)
	switch status {
	case "posted":
		bucket.posted++
		d.lastSuccessAt = now
	case "failed", "timeout", "stopped", "permission_denied", "invalid", "expired", "queue_full":
		bucket.failures++
		d.lastFailure = status
		d.lastFailureAt = now
	}
}

func (s *Subscription) deliveryStatus() deliveryStatus {
	d := &s.diag
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	d.pruneLocked(now.Unix() / diagnosticsBucketSeconds)
	stats := deliveryStats{}
	for _, bucket := range d.buckets {
		stats.Received += bucket.received
		stats.Posted += bucket.posted
		stats.Thaws += bucket.thaws
		stats.Retries += bucket.retries
		stats.Failures += bucket.failures
	}
	replay := d.replayState
	if replay == "" {
		replay = "unknown"
	}
	return deliveryStatus{
		Trusted:        s.trusted,
		AckEnabled:     s.ackEnabled,
		LastHeartbeat:  formatDiagnosticTime(d.lastHeartbeat),
		ReplayState:    replay,
		WakeStrategy:   d.wakeStrategy,
		WakeResult:     d.wakeResult,
		LastWakeAt:     formatDiagnosticTime(d.lastWakeAt),
		LastResult:     d.lastResult,
		LastFailure:    d.lastFailure,
		LastFailureAt:  formatDiagnosticTime(d.lastFailureAt),
		LastDeliveryAt: formatDiagnosticTime(d.lastDeliveryAt),
		LastSuccessAt:  formatDiagnosticTime(d.lastSuccessAt),
		LatencyMs:      d.latencyMs,
		Stats:          stats,
	}
}
