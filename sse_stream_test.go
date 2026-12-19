package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newStreamTestSubscription(t *testing.T, ntfyURL, dataDir string, queueSize int) *Subscription {
	t.Helper()
	sub, err := newSubscription(subscribeRequest{
		ID:       "com.example.stream",
		NtfyURL:  ntfyURL,
		Topic:    "alerts",
		Package:  "com.example.app",
		Receiver: ".NotificationRenderService",
	})
	if err != nil {
		t.Fatalf("newSubscription: %v", err)
	}
	sub.dataDir = dataDir
	if queueSize > 0 {
		sub.queue = make(chan queuedMessage, queueSize)
	}
	t.Cleanup(func() { sub.Stop() })
	return sub
}

func writeStreamFrames(t *testing.T, w http.ResponseWriter, frames ...ntfyMessage) {
	t.Helper()
	for _, frame := range frames {
		data, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := fmt.Fprintf(w, "%s\n", data); err != nil {
			return
		}
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func drainQueue(sub *Subscription) []ntfyMessage {
	var messages []ntfyMessage
	for {
		select {
		case item := <-sub.queue:
			messages = append(messages, item.msg)
		default:
			return messages
		}
	}
}

func messageFrame(id string) ntfyMessage {
	return ntfyMessage{ID: id, Event: "message", Message: "hello", Time: 1713100000}
}

func openFrame() ntfyMessage {
	return ntfyMessage{ID: "open-id", Event: "open", Time: 1713100000}
}

func keepaliveFrame() ntfyMessage {
	return ntfyMessage{ID: "keepalive-id", Event: "keepalive", Time: 1713100000}
}

func TestStreamFirstConnectionHasNoSinceAndCursorWaitsForCommit(t *testing.T) {
	dir := t.TempDir()
	sinceSeen := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinceSeen <- r.URL.Query().Get("since")
		writeStreamFrames(t, w, openFrame(), messageFrame("msg-A"))
	}))
	defer server.Close()

	sub := newStreamTestSubscription(t, server.URL, dir, 4)
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("connectAndListen: %v", err)
	}
	if since := <-sinceSeen; since != "" {
		t.Fatalf("first connection sent since=%q, want none", since)
	}

	queued := drainQueue(sub)
	if len(queued) != 1 || queued[0].ID != "msg-A" {
		t.Fatalf("queued = %#v, want msg-A", queued)
	}
	if cursor, _ := sub.replayCursor(); cursor != "" {
		t.Fatalf("cursor advanced before worker completion: %q", cursor)
	}
	if files, err := filepath.Glob(filepath.Join(dir, "cursor-*.json")); err != nil || len(files) != 0 {
		t.Fatalf("cursor file written before commit: files=%v err=%v", files, err)
	}

	sub.commitCursor(queued[0])
	if cursor, _ := sub.replayCursor(); cursor != "msg-A" {
		t.Fatalf("cursor after commit = %q, want msg-A", cursor)
	}
	path := sub.cursorPath()
	if !strings.Contains(filepath.Base(path), sub.fingerprint()) {
		t.Fatalf("cursor path %q is not keyed by fingerprint", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat cursor file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cursor file mode = %o, want 600", info.Mode().Perm())
	}

	reloaded := newStreamTestSubscription(t, server.URL, dir, 4)
	if cursor, _ := reloaded.replayCursor(); cursor != "msg-A" {
		t.Fatalf("reloaded cursor = %q, want msg-A", cursor)
	}
}

func TestStreamReplaySinceSkipsCommittedAndPendingDuplicates(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") == "msg-A" {
			writeStreamFrames(t, w,
				openFrame(),
				messageFrame("msg-A"),
				messageFrame("msg-B"),
				messageFrame("msg-B"),
				messageFrame("msg-C"),
			)
			return
		}
		if r.URL.Query().Get("since") == "msg-B" {
			writeStreamFrames(t, w,
				openFrame(),
				messageFrame("msg-C"),
				messageFrame("msg-D"),
				messageFrame("msg-D"),
			)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	sub := newStreamTestSubscription(t, server.URL, dir, 8)
	sub.commitCursor(messageFrame("msg-A"))

	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("first replay connect: %v", err)
	}
	got := drainQueue(sub)
	if len(got) != 2 || got[0].ID != "msg-B" || got[1].ID != "msg-C" {
		t.Fatalf("first replay queued = %#v, want msg-B, msg-C", got)
	}
	if cursor, _ := sub.replayCursor(); cursor != "msg-A" {
		t.Fatalf("cursor changed before worker completion: %q", cursor)
	}

	// Reconnect while msg-B/msg-C are still pending; replay must not enqueue them again.
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("overlap reconnect: %v", err)
	}
	if extra := drainQueue(sub); len(extra) != 0 {
		t.Fatalf("pending replay duplicated messages: %#v", extra)
	}

	sub.commitCursor(messageFrame("msg-B"))
	if cursor, _ := sub.replayCursor(); cursor != "msg-B" {
		t.Fatalf("cursor after committing msg-B = %q", cursor)
	}
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("reconnect after commit: %v", err)
	}
	// msg-C is still pending and must be skipped; msg-D is new.
	if extra := drainQueue(sub); len(extra) != 1 || extra[0].ID != "msg-D" {
		t.Fatalf("replay after commit = %#v, want only msg-D", extra)
	}

	sub.commitCursor(messageFrame("msg-C"))
	sub.commitCursor(messageFrame("msg-D"))
	if cursor, _ := sub.replayCursor(); cursor != "msg-D" {
		t.Fatalf("cursor after ordered commits = %q, want msg-D", cursor)
	}
	sub.clearCursor()
	if cursor, _ := sub.replayCursor(); cursor != "" {
		t.Fatalf("cursor after clear = %q", cursor)
	}
	if _, err := os.Stat(sub.cursorPath()); !os.IsNotExist(err) {
		t.Fatalf("cursor file still exists after clear: %v", err)
	}
}

func TestStreamUnsupportedGatewayFallsBackWithoutSince(t *testing.T) {
	dir := t.TempDir()
	sinceSeen := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		since := r.URL.Query().Get("since")
		sinceSeen <- since
		if since != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeStreamFrames(t, w, openFrame())
	}))
	defer server.Close()

	sub := newStreamTestSubscription(t, server.URL, dir, 4)
	sub.commitCursor(messageFrame("msg-A"))
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("connectAndListen fallback: %v", err)
	}
	if first, second := <-sinceSeen, <-sinceSeen; first != "msg-A" || second != "" {
		t.Fatalf("requests = %q, %q, want since then live fallback", first, second)
	}
	if cursor, unsupported := sub.replayCursor(); cursor != "msg-A" || !unsupported {
		t.Fatalf("replay state = %q unsupported=%t", cursor, unsupported)
	}

	// A permanently unsupported gateway is not sent since again in this process.
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("second connectAndListen: %v", err)
	}
	if third := <-sinceSeen; third != "" {
		t.Fatalf("requests after unsupported = %q, want live only", third)
	}
}

func TestStreamGatewayBadGatewayFallsBackWithoutDisablingReplay(t *testing.T) {
	dir := t.TempDir()
	sinceSeen := make(chan string, 8)
	var seenCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		since := r.URL.Query().Get("since")
		seenCount.Add(1)
		sinceSeen <- since
		if since != "" && seenCount.Load() == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		writeStreamFrames(t, w, openFrame())
	}))
	defer server.Close()

	sub := newStreamTestSubscription(t, server.URL, dir, 4)
	sub.commitCursor(messageFrame("msg-A"))
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("connectAndListen fallback: %v", err)
	}
	if first, second := <-sinceSeen, <-sinceSeen; first != "msg-A" || second != "" {
		t.Fatalf("requests = %q, %q, want since then fallback", first, second)
	}
	if cursor, unsupported := sub.replayCursor(); cursor != "msg-A" || unsupported {
		t.Fatalf("transient 502 disabled replay: cursor=%q unsupported=%t", cursor, unsupported)
	}
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("second connectAndListen: %v", err)
	}
	if third := <-sinceSeen; third != "msg-A" {
		t.Fatalf("requests after transient 502 = %q, want since msg-A", third)
	}
}

func TestStreamQueueFullReturnsReconnectErrorWithoutAdvancingCursor(t *testing.T) {
	dir := t.TempDir()
	sinceSeen := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinceSeen <- r.URL.Query().Get("since")
		writeStreamFrames(t, w, openFrame(), messageFrame("msg-B"), messageFrame("msg-C"))
	}))
	defer server.Close()

	sub := newStreamTestSubscription(t, server.URL, dir, 1)
	sub.commitCursor(messageFrame("msg-A"))
	if err := sub.connectAndListen(); !errors.Is(err, errDeliveryQueueFull) {
		t.Fatalf("connectAndListen error = %v, want queue full", err)
	}
	if since := <-sinceSeen; since != "msg-A" {
		t.Fatalf("first request since=%q, want msg-A", since)
	}
	queued := drainQueue(sub)
	if len(queued) != 1 || queued[0].ID != "msg-B" {
		t.Fatalf("queued = %#v, want msg-B", queued)
	}
	if cursor, _ := sub.replayCursor(); cursor != "msg-A" {
		t.Fatalf("cursor advanced after queue full: %q", cursor)
	}

	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("reconnect after draining: %v", err)
	}
	if since := <-sinceSeen; since != "msg-A" {
		t.Fatalf("reconnect since=%q, want msg-A", since)
	}
	queued = drainQueue(sub)
	if len(queued) != 1 || queued[0].ID != "msg-C" {
		t.Fatalf("replayed queued = %#v, want only msg-C", queued)
	}
}

func TestStreamIdleTimeoutCoversHandshakeAndBody(t *testing.T) {
	original := sseIdleTimeout
	sseIdleTimeout = 80 * time.Millisecond
	t.Cleanup(func() { sseIdleTimeout = original })

	t.Run("handshake", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()

		sub := newStreamTestSubscription(t, server.URL, t.TempDir(), 2)
		start := time.Now()
		err := sub.connectAndListen()
		if !errorsIsIdle(err) {
			t.Fatalf("connectAndListen error = %v, want idle timeout", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("handshake timeout took %s", elapsed)
		}
	})

	t.Run("body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeStreamFrames(t, w, openFrame())
			<-r.Context().Done()
		}))
		defer server.Close()

		sub := newStreamTestSubscription(t, server.URL, t.TempDir(), 2)
		err := sub.connectAndListen()
		if !errorsIsIdle(err) {
			t.Fatalf("connectAndListen error = %v, want idle timeout", err)
		}
	})
}

func TestStreamKeepaliveRefreshesIdleWatchdog(t *testing.T) {
	original := sseIdleTimeout
	sseIdleTimeout = 400 * time.Millisecond
	t.Cleanup(func() { sseIdleTimeout = original })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeStreamFrames(t, w, openFrame())
		time.Sleep(220 * time.Millisecond)
		writeStreamFrames(t, w, keepaliveFrame())
		time.Sleep(220 * time.Millisecond)
		writeStreamFrames(t, w, messageFrame("msg-A"))
	}))
	defer server.Close()

	sub := newStreamTestSubscription(t, server.URL, t.TempDir(), 2)
	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("connectAndListen: %v", err)
	}
	queued := drainQueue(sub)
	if len(queued) != 1 || queued[0].ID != "msg-A" {
		t.Fatalf("queued = %#v, want msg-A", queued)
	}
}

func errorsIsIdle(err error) bool {
	return errors.Is(err, errStreamIdleTimeout)
}

func TestNextReconnectBackoffBounds(t *testing.T) {
	originalInitial, originalMax := sseReconnectInitial, sseReconnectMax
	sseReconnectInitial = time.Second
	sseReconnectMax = 30 * time.Second
	t.Cleanup(func() {
		sseReconnectInitial, sseReconnectMax = originalInitial, originalMax
	})

	cases := []struct {
		current time.Duration
		want    time.Duration
	}{
		{0, time.Second},
		{time.Second, 2 * time.Second},
		{2 * time.Second, 4 * time.Second},
		{16 * time.Second, 30 * time.Second},
		{30 * time.Second, 30 * time.Second},
	}
	for _, tc := range cases {
		if got := nextReconnectBackoff(tc.current); got != tc.want {
			t.Fatalf("nextReconnectBackoff(%s) = %s, want %s", tc.current, got, tc.want)
		}
	}
}
