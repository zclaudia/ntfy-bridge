package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func diagTestClock(t *testing.T, start time.Time) (*Subscription, *time.Time) {
	t.Helper()
	now := start
	s := &Subscription{trusted: true, ackEnabled: true}
	s.diag.now = func() time.Time { return now }
	return s, &now
}

func TestDiagnosticsJSONContract(t *testing.T) {
	// The full payload uses the documented subscription status path.
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s, _ := diagTestClock(t, now)
	credential := strings.Join([]string{"do", "not", "leak", "this"}, "-")
	s.AuthToken = credential
	s.heartbeat()
	s.setReplay("replaying")
	s.woke("greezer", "thawed")
	s.completed("posted", 1250*time.Millisecond)

	snap := subscriptionStatus{Delivery: s.deliveryStatus()}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal subscription status: %v", err)
	}
	if strings.Contains(string(raw), credential) {
		t.Fatalf("diagnostics must not expose credentials: %s", raw)
	}
	var wrapper struct {
		Delivery map[string]json.RawMessage `json:"delivery"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		t.Fatalf("unmarshal subscription status: %v", err)
	}
	for _, key := range []string{
		"trusted", "ack_enabled", "last_heartbeat", "replay_state",
		"wake_strategy", "wake_result", "last_wake_at",
		"last_result", "last_delivery_at", "last_success_at",
		"latency_ms", "stats",
	} {
		if _, ok := wrapper.Delivery[key]; !ok {
			t.Fatalf("expected delivery json field %q in %s", key, raw)
		}
	}
	wantTime := `"` + now.Format(time.RFC3339) + `"`
	if string(wrapper.Delivery["last_heartbeat"]) != wantTime {
		t.Fatalf("expected last_heartbeat %s, got %s", wantTime, wrapper.Delivery["last_heartbeat"])
	}
	if string(wrapper.Delivery["last_result"]) != `"posted"` {
		t.Fatalf("expected last_result posted, got %s", wrapper.Delivery["last_result"])
	}
	if string(wrapper.Delivery["latency_ms"]) != "1250" {
		t.Fatalf("expected latency_ms 1250, got %s", wrapper.Delivery["latency_ms"])
	}
	if string(wrapper.Delivery["replay_state"]) != `"replaying"` {
		t.Fatalf("expected replay_state replaying, got %s", wrapper.Delivery["replay_state"])
	}
}

func TestDiagnosticsHeartbeatReplayAndWake(t *testing.T) {
	start := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	s, now := diagTestClock(t, start)

	s.heartbeat()
	status := s.deliveryStatus()
	if status.LastHeartbeat != start.Format(time.RFC3339) {
		t.Fatalf("unexpected heartbeat %q", status.LastHeartbeat)
	}

	for _, state := range []string{"live", "replaying", "unsupported"} {
		s.setReplay(state)
		if got := s.deliveryStatus().ReplayState; got != state {
			t.Fatalf("expected replay state %q, got %q", state, got)
		}
	}
	s.setReplay("live<script>")
	if got := s.deliveryStatus().ReplayState; got != "unknown" {
		t.Fatalf("expected unsafe replay state to become unknown, got %q", got)
	}

	*now = start.Add(time.Minute)
	s.woke("greezer", "thawed")
	status = s.deliveryStatus()
	if status.WakeStrategy != "greezer" || status.WakeResult != "thawed" {
		t.Fatalf("unexpected wake status %q/%q", status.WakeStrategy, status.WakeResult)
	}
	if status.LastWakeAt != now.Format(time.RFC3339) {
		t.Fatalf("unexpected last wake time %q", status.LastWakeAt)
	}
	if status.Stats.Thaws != 1 {
		t.Fatalf("expected one thaw, got %d", status.Stats.Thaws)
	}

	*now = start.Add(2 * time.Minute)
	s.woke("android", "thawed")
	if got := s.deliveryStatus().Stats.Thaws; got != 2 {
		t.Fatalf("expected two thaws, got %d", got)
	}

	*now = start.Add(3 * time.Minute)
	s.woke("none", "awake")
	status = s.deliveryStatus()
	if status.Stats.Thaws != 2 {
		t.Fatalf("non-thaw wake must not count as a thaw, got %d", status.Stats.Thaws)
	}
	if status.WakeStrategy != "none" || status.WakeResult != "awake" {
		t.Fatalf("unexpected latest wake %q/%q", status.WakeStrategy, status.WakeResult)
	}
}

func TestDiagnosticsCompletedOutcomes(t *testing.T) {
	success := []string{"posted", "duplicate", "filtered", "dispatched"}
	for _, status := range success {
		t.Run("success_"+status, func(t *testing.T) {
			start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			s, _ := diagTestClock(t, start)
			s.completed(status, 1500*time.Millisecond)
			got := s.deliveryStatus()
			if got.LastResult != status {
				t.Fatalf("expected last_result %q, got %q", status, got.LastResult)
			}
			if got.LastFailure != "" || got.Stats.Failures != 0 {
				t.Fatalf("success status must not count as failure: %+v", got)
			}
			if (got.LastSuccessAt != "") != (status == "posted") {
				t.Fatalf("only a posted ACK confirms submission, got %q for %q", got.LastSuccessAt, status)
			}
			if got.LastDeliveryAt != start.Format(time.RFC3339) {
				t.Fatalf("expected last_delivery_at set, got %q", got.LastDeliveryAt)
			}
			if got.LatencyMs != 1500 {
				t.Fatalf("expected latency 1500ms, got %d", got.LatencyMs)
			}
			wantPosted := 0
			if status == "posted" {
				wantPosted = 1
			}
			if got.Stats.Posted != wantPosted {
				t.Fatalf("expected posted=%d, got %d", wantPosted, got.Stats.Posted)
			}
		})
	}

	failures := []string{"failed", "timeout", "stopped", "permission_denied", "invalid", "expired", "queue_full"}
	for _, status := range failures {
		t.Run("failure_"+status, func(t *testing.T) {
			start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			s, _ := diagTestClock(t, start)
			s.completed(status, 250*time.Millisecond)
			got := s.deliveryStatus()
			if got.LastResult != status {
				t.Fatalf("expected last_result %q, got %q", status, got.LastResult)
			}
			if got.LastFailure != status {
				t.Fatalf("expected last_failure %q, got %q", status, got.LastFailure)
			}
			if got.LastFailureAt != start.Format(time.RFC3339) {
				t.Fatalf("expected last_failure_at set, got %q", got.LastFailureAt)
			}
			if got.LastSuccessAt != "" {
				t.Fatalf("failure status must not set last_success_at, got %q", got.LastSuccessAt)
			}
			if got.Stats.Failures != 1 || got.Stats.Posted != 0 {
				t.Fatalf("unexpected stats for failure: %+v", got.Stats)
			}
			if got.LatencyMs != 250 {
				t.Fatalf("expected latency 250ms, got %d", got.LatencyMs)
			}
		})
	}

	t.Run("negative_elapsed_and_unknown_status", func(t *testing.T) {
		start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		s, _ := diagTestClock(t, start)
		s.completed("not-a-status", -5*time.Second)
		got := s.deliveryStatus()
		if got.LastResult != "unknown" {
			t.Fatalf("expected unknown result, got %q", got.LastResult)
		}
		if got.LatencyMs != 0 {
			t.Fatalf("expected negative elapsed clamped to 0, got %d", got.LatencyMs)
		}
		if got.Stats != (deliveryStats{}) {
			t.Fatalf("unknown status must not alter stats, got %+v", got.Stats)
		}
		if got.LastDeliveryAt == "" {
			t.Fatalf("expected last_delivery_at set for completed attempt")
		}
	})
}

func TestDiagnosticsRolling24HourStats(t *testing.T) {
	start := time.Date(2026, 4, 5, 0, 0, 0, 0, time.UTC)
	s, now := diagTestClock(t, start)

	s.received()
	s.retried()
	s.woke("greezer", "thawed")
	s.completed("posted", 100*time.Millisecond)
	s.completed("failed", 200*time.Millisecond)

	wantAll := deliveryStats{Received: 1, Posted: 1, Thaws: 1, Retries: 1, Failures: 1}
	if got := s.deliveryStatus().Stats; got != wantAll {
		t.Fatalf("expected %+v, got %+v", wantAll, got)
	}

	*now = start.Add(23*time.Hour + 59*time.Minute)
	if got := s.deliveryStatus().Stats; got != wantAll {
		t.Fatalf("events inside 24h must remain counted, got %+v", got)
	}

	*now = start.Add(24 * time.Hour)
	if got := s.deliveryStatus().Stats; got != (deliveryStats{}) {
		t.Fatalf("events at 24h must expire, got %+v", got)
	}

	// New events at the boundary are counted and expire after another 24h.
	s.received()
	*now = start.Add(47*time.Hour + 59*time.Minute)
	if got := s.deliveryStatus().Stats.Received; got != 1 {
		t.Fatalf("expected 1 received inside window, got %d", got)
	}
	*now = start.Add(48 * time.Hour)
	if got := s.deliveryStatus().Stats.Received; got != 0 {
		t.Fatalf("expected received event expired, got %d", got)
	}

	// Last result/success timestamps are retained separately from rolling stats.
	got := s.deliveryStatus()
	if got.LastResult != "failed" || got.LastFailure != "failed" {
		t.Fatalf("expected latest failure retained, got %q/%q", got.LastResult, got.LastFailure)
	}
	if got.LastSuccessAt == "" {
		t.Fatalf("expected last_success_at retained")
	}
}

func TestDiagnosticsConcurrentAccess(t *testing.T) {
	s := &Subscription{trusted: true, ackEnabled: true}
	const workers = 8
	const iterations = 100

	var writers sync.WaitGroup
	for range workers {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for range iterations {
				s.heartbeat()
				s.setReplay("live")
				s.received()
				s.retried()
				s.woke("greezer", "thawed")
				s.completed("posted", time.Millisecond)
				s.completed("failed", 2*time.Millisecond)
			}
		}()
	}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 2 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = s.deliveryStatus()
				}
			}
		}()
	}

	writers.Wait()
	close(stop)
	readers.Wait()

	got := s.deliveryStatus()
	want := deliveryStats{
		Received: workers * iterations,
		Posted:   workers * iterations,
		Thaws:    workers * iterations,
		Retries:  workers * iterations,
		Failures: workers * iterations,
	}
	if got.Stats != want {
		t.Fatalf("expected %+v, got %+v", want, got.Stats)
	}
	if !got.Trusted || !got.AckEnabled {
		t.Fatalf("expected trusted/ack flags preserved")
	}
}
