package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestConnectAndListenUsesBearerAuth(t *testing.T) {
	var authHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sub, err := newSubscription(subscribeRequest{
		ID:        "com.myClaudia.mobile",
		NtfyURL:   server.URL,
		Topic:     "alerts",
		AuthMode:  "bearer",
		AuthToken: "tk_test",
		Package:   "com.myClaudia.mobile",
		Receiver:  ".NtfyReceiver",
	})
	if err != nil {
		t.Fatalf("newSubscription: %v", err)
	}

	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("connectAndListen: %v", err)
	}
	if authHeader != "Bearer tk_test" {
		t.Fatalf("unexpected auth header %q", authHeader)
	}
}

func TestConnectAndListenUsesBasicAuth(t *testing.T) {
	var username, password string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, _ = r.BasicAuth()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sub, err := newSubscription(subscribeRequest{
		ID:       "com.myClaudia.mobile",
		NtfyURL:  server.URL,
		Topic:    "alerts",
		AuthMode: "basic",
		Username: "alice",
		Password: "secret",
		Package:  "com.myClaudia.mobile",
		Receiver: ".NtfyReceiver",
	})
	if err != nil {
		t.Fatalf("newSubscription: %v", err)
	}

	if err := sub.connectAndListen(); err != nil {
		t.Fatalf("connectAndListen: %v", err)
	}
	if username != "alice" || password != "secret" {
		t.Fatalf("unexpected basic auth credentials %q %q", username, password)
	}
}

func TestStopAbortsOpenSSEConnection(t *testing.T) {
	connected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Errorf("response writer cannot flush")
			return
		}
		if _, err := w.Write([]byte("\n")); err != nil {
			return
		}
		flusher.Flush()
		close(connected)
		<-r.Context().Done()
	}))
	defer server.Close()

	sub, err := newSubscription(subscribeRequest{
		ID:       "com.myClaudia.mobile",
		NtfyURL:  server.URL,
		Topic:    "alerts",
		Package:  "com.myClaudia.mobile",
		Receiver: ".NtfyReceiver",
	})
	if err != nil {
		t.Fatalf("newSubscription: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- sub.connectAndListen()
	}()

	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("sse connection was not established")
	}

	sub.Stop()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected connectAndListen to stop when the subscription is removed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sse connection stayed open after the subscription was removed")
	}
}

func TestDeliverForwardsNormalizedExtras(t *testing.T) {
	var invoked []string
	original := runAMCommand
	runAMCommand = func(_ context.Context, args []string, _ bool) error {
		invoked = args
		return nil
	}
	t.Cleanup(func() { runAMCommand = original })

	sub, err := newSubscription(subscribeRequest{
		ID:       "com.example.app",
		NtfyURL:  "https://ntfy.example.com",
		Topic:    "alerts",
		Package:  "com.example.app",
		Receiver: ".NotificationRenderService",
	})
	if err != nil {
		t.Fatalf("newSubscription: %v", err)
	}

	msg := ntfyMessage{
		ID:       "msg-1",
		Event:    "message",
		Title:    "Title",
		Message:  "Body",
		Tags:     []string{"warning", "run_failed"},
		Priority: float64(5),
		Click:    "https://ntfy.example.com/session/42",
		Time:     1713100000,
	}
	if err := sub.deliver(context.Background(), msg, ""); err != nil {
		t.Fatalf("deliver: %v", err)
	}

	if len(invoked) < 3 || invoked[0] != "start-foreground-service" {
		t.Fatalf("unexpected am invocation %v", invoked)
	}
	if invoked[1] != "-n" || invoked[2] != "com.example.app/com.example.app.NotificationRenderService" {
		t.Fatalf("unexpected target %v", invoked)
	}

	extras := map[string]string{}
	for i := 3; i < len(invoked); i++ {
		if invoked[i] != "--es" || i+2 >= len(invoked) {
			t.Fatalf("unexpected args at %d: %v", i, invoked)
		}
		extras[invoked[i+1]] = invoked[i+2]
		i += 2
	}

	wantExtras := map[string]string{
		"bridge_version": "2",
		"title":          "Title",
		"body":           "Body",
		"topic":          "alerts",
		"tags":           "warning,run_failed",
		"priority":       "max",
		"message_id":     "msg-1",
		"click_url":      "https://ntfy.example.com/session/42",
	}
	for key, want := range wantExtras {
		if extras[key] != want {
			t.Fatalf("extra %s = %q, want %q", key, extras[key], want)
		}
	}
	if extras["timestamp"] == "" {
		t.Fatalf("expected non-empty timestamp extra")
	}

	var payload map[string]string
	if err := json.Unmarshal([]byte(extras["open_payload"]), &payload); err != nil {
		t.Fatalf("open_payload is not json: %v", err)
	}
	if payload["click_url"] != "https://ntfy.example.com/session/42" {
		t.Fatalf("open_payload missing click_url: %v", payload)
	}
}
