package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func deliveryFixture(t *testing.T) (*Subscription, http.Handler) {
	t.Helper()
	m := NewManager(t.TempDir())
	s, err := newSubscription(subscribeRequest{ID: "alerts", Package: "example.app", Receiver: ".Receiver", Topic: "news", NtfyURL: "https://example.org", AuthMode: "bearer", AuthToken: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	s.trusted, s.ackEnabled = true, true
	m.subs[s.ID] = s
	t.Cleanup(m.Close)
	return s, NewAPI(m, nil).routes()
}

func TestGrantDoesNotFollowReplacementSubscription(t *testing.T) {
	s, _ := deliveryFixture(t)
	grant := "ack:" + s.fingerprint()
	if trusted, ack := s.matchGrant(grant); !trusted || !ack {
		t.Fatal("approved subscription lost authorization")
	}
	for _, field := range []*string{&s.Topic, &s.NtfyURL, &s.AuthToken, &s.Package, &s.Receiver, &s.ID} {
		old := *field
		*field += "x"
		if trusted, ack := s.matchGrant(grant); trusted || ack {
			t.Fatal("changed subscription inherited privileged delivery")
		}
		*field = old
	}
}

func TestReceiptIsSingleUseAndTerminalOutcomesStopRetries(t *testing.T) {
	s, handler := deliveryFixture(t)
	ack := func(id, status string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/ack", strings.NewReader(fmt.Sprintf(`{"delivery_id":%q,"status":%q}`, id, status))))
		if w.Code != want {
			t.Fatalf("ack %s: got %d, want %d", status, w.Code, want)
		}
	}
	for _, terminal := range []string{"posted", "permission_denied", "filtered", "expired", "duplicate", "invalid"} {
		calls := 0
		var previous string
		result := s.sendWithRetry(ntfyMessage{}, func(_ context.Context, _ ntfyMessage, id string) error {
			calls++
			if calls == 1 {
				previous = id
				ack(strings.Repeat("0", 64), "posted", http.StatusNotFound)
				ack(id, "unsupported", http.StatusBadRequest)
				ack(id, "failed", http.StatusNoContent)
			} else {
				ack(previous, "posted", http.StatusNotFound)
				ack(id, terminal, http.StatusNoContent)
				ack(id, "failed", http.StatusNotFound)
			}
			return nil
		}, []time.Duration{0, 0, 0}, time.Second)
		if result != terminal || calls != 2 {
			t.Fatalf("%s delivered %d times, result %s", terminal, calls, result)
		}
	}
}

func TestReceiptTimeoutLegacyAndForceStop(t *testing.T) {
	for _, tc := range []struct {
		ack      bool
		err      error
		want     string
		attempts int
	}{{true, nil, "timeout", 4}, {false, nil, "dispatched", 1}, {true, errTargetStopped, "stopped", 1}} {
		s, _ := deliveryFixture(t)
		s.ackEnabled = tc.ack
		calls := 0
		got := s.sendWithRetry(ntfyMessage{}, func(_ context.Context, _ ntfyMessage, id string) error {
			calls++
			if (id != "") != tc.ack {
				t.Fatal("wrong receipt mode")
			}
			return tc.err
		}, []time.Duration{0, 0, 0, 0}, time.Millisecond)
		if got != tc.want || calls != tc.attempts {
			t.Fatalf("%s: got %s after %d calls", tc.want, got, calls)
		}
	}
}

func TestLongUTF8EnvelopeReachesRendererIntact(t *testing.T) {
	s, _ := deliveryFixture(t)
	body := `{"detail":"` + strings.Repeat("通知", 90) + `"}`
	original := runAMCommand
	t.Cleanup(func() { runAMCommand = original })
	var delivered string
	runAMCommand = func(_ context.Context, args []string, _ bool) error {
		for i, arg := range args {
			if arg == "body" {
				delivered = args[i+1]
			}
		}
		return nil
	}
	if err := s.deliver(context.Background(), ntfyMessage{Message: body}, strings.Repeat("1", 64)); err != nil {
		t.Fatal(err)
	}
	if delivered != body || !json.Valid([]byte(delivered)) {
		t.Fatal("renderer received truncated JSON")
	}
}
