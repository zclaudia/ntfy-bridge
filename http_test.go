package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleConsole(t *testing.T) {
	api := NewAPI(NewManager(t.TempDir()), log.New(bytes.NewBuffer(nil), "", 0))

	rec := httptest.NewRecorder()
	api.handleConsole(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("unexpected content type %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "<title>ntfy Bridge 控制台</title>") {
		t.Fatalf("console page marker missing")
	}
}

func TestHandleSubscribeValidationError(t *testing.T) {
	manager := NewManager(t.TempDir())
	api := NewAPI(manager, log.New(bytes.NewBuffer(nil), "", 0))

	req := httptest.NewRequest(http.MethodPost, "/subscribe", bytes.NewBufferString(`{"id":"x"}`))
	rec := httptest.NewRecorder()

	api.handleSubscribe(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}

	var body errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if body.Error.Code != "missing_field" {
		t.Fatalf("unexpected error code %q", body.Error.Code)
	}
}

func TestHandleSubscribeAndStatus(t *testing.T) {
	manager := NewManager(t.TempDir())
	api := NewAPI(manager, log.New(bytes.NewBuffer(nil), "", 0))

	payload := subscribeRequest{
		ID:        "com.myClaudia.mobile",
		NtfyURL:   "https://ntfy.sh",
		Topic:     "my-topic",
		AuthMode:  "bearer",
		AuthToken: "tk_subscribe",
		Package:   "com.myClaudia.mobile",
		Receiver:  ".NtfyReceiver",
	}
	data, _ := json.Marshal(payload)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/subscribe", bytes.NewReader(data))
	api.handleSubscribe(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	persisted := filepath.Join(manager.dataDir, "subs.json")
	if _, err := os.Stat(persisted); err != nil {
		t.Fatalf("expected persisted file, got %v", err)
	}

	statusRec := httptest.NewRecorder()
	statusReq := httptest.NewRequest(http.MethodGet, "/status", nil)
	api.handleStatus(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", statusRec.Code)
	}

	var status apiResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatalf("failed to decode status: %v", err)
	}
	if _, ok := status.Subscriptions["com.myClaudia.mobile"]; !ok {
		t.Fatalf("expected subscription in status")
	}
	if status.Subscriptions["com.myClaudia.mobile"].AuthMode != "bearer" {
		t.Fatalf("expected auth mode to be preserved")
	}
	if !status.Subscriptions["com.myClaudia.mobile"].AuthConfigured {
		t.Fatalf("expected auth to be configured")
	}

	manager.Close()
}

func TestHandleSubscribeMultiplePerPackage(t *testing.T) {
	manager := NewManager(t.TempDir())
	api := NewAPI(manager, log.New(bytes.NewBuffer(nil), "", 0))

	subs := []subscribeRequest{
		{
			ID:       "com.example.app:550e8400-e29b-41d4-a716-446655440000",
			NtfyURL:  "https://ntfy.sh",
			Topic:    "alerts-550e8400-e29b-41d4-a716-446655440000",
			Package:  "com.example.app",
			Receiver: ".NotificationRenderService",
		},
		{
			ID:       "com.example.app:6ba7b810-9dad-11d1-80b4-00c04fd430c8",
			NtfyURL:  "https://ntfy.sh",
			Topic:    "alerts-6ba7b810-9dad-11d1-80b4-00c04fd430c8",
			Package:  "com.example.app",
			Receiver: ".NotificationRenderService",
		},
	}
	for _, payload := range subs {
		data, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/subscribe", bytes.NewReader(data))
		api.handleSubscribe(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d", payload.ID, rec.Code)
		}
	}

	statusRec := httptest.NewRecorder()
	api.handleStatus(statusRec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var status apiResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatalf("failed to decode status: %v", err)
	}
	if len(status.Subscriptions) != 2 {
		t.Fatalf("expected 2 subscriptions, got %d", len(status.Subscriptions))
	}
	for _, payload := range subs {
		snapshot, ok := status.Subscriptions[payload.ID]
		if !ok {
			t.Fatalf("expected subscription %s in status", payload.ID)
		}
		if snapshot.Package != "com.example.app" {
			t.Fatalf("unexpected package %q", snapshot.Package)
		}
		if snapshot.Topic != payload.Topic {
			t.Fatalf("unexpected topic %q", snapshot.Topic)
		}
	}

	manager.Close()
}

func TestHandleSubscribeCap(t *testing.T) {
	manager := NewManager(t.TempDir())
	api := NewAPI(manager, log.New(bytes.NewBuffer(nil), "", 0))

	for i := 0; i < maxSubscriptions; i++ {
		sub, err := newSubscription(subscribeRequest{
			ID:       fmt.Sprintf("com.example.app:s%d", i),
			NtfyURL:  "https://ntfy.sh",
			Topic:    fmt.Sprintf("topic-%d", i),
			Package:  "com.example.app",
			Receiver: ".NotificationRenderService",
		})
		if err != nil {
			t.Fatalf("newSubscription: %v", err)
		}
		manager.subs[sub.ID] = sub
	}

	payload := subscribeRequest{
		ID:       "com.example.app:extra",
		NtfyURL:  "https://ntfy.sh",
		Topic:    "topic-extra",
		Package:  "com.example.app",
		Receiver: ".NotificationRenderService",
	}
	data, _ := json.Marshal(payload)
	rec := httptest.NewRecorder()
	api.handleSubscribe(rec, httptest.NewRequest(http.MethodPost, "/subscribe", bytes.NewReader(data)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	var body errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if body.Error.Code != "too_many_subscriptions" {
		t.Fatalf("unexpected error code %q", body.Error.Code)
	}

	// Upserting an existing id must stay allowed at the cap.
	payload.ID = "com.example.app:s0"
	payload.Topic = "topic-replaced"
	data, _ = json.Marshal(payload)
	rec = httptest.NewRecorder()
	api.handleSubscribe(rec, httptest.NewRequest(http.MethodPost, "/subscribe", bytes.NewReader(data)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for upsert at cap, got %d", rec.Code)
	}

	manager.Close()
}
