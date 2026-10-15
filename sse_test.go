package main

import (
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
