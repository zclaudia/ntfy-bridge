package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateSubscribeRequest(t *testing.T) {
	valid := subscribeRequest{
		ID:        "com.myClaudia.mobile",
		NtfyURL:   "https://ntfy.sh",
		Topic:     "my-claudia-alerts",
		AuthMode:  "bearer",
		AuthToken: "tk_valid",
		Package:   "com.myClaudia.mobile",
		Receiver:  ".NtfyReceiver",
	}

	if err := validateSubscribeRequest(valid); err != nil {
		t.Fatalf("expected valid request, got %v", err)
	}

	multiTopic := valid
	multiTopic.ID = "com.myClaudia.mobile:550e8400-e29b-41d4-a716-446655440000"
	multiTopic.Topic = "my-claudia-alerts-550e8400-e29b-41d4-a716-446655440000"
	if err := validateSubscribeRequest(multiTopic); err != nil {
		t.Fatalf("expected valid per-backend subscription, got %v", err)
	}

	tests := []struct {
		name string
		req  subscribeRequest
		code string
	}{
		{
			name: "id with unsupported characters",
			req: subscribeRequest{
				ID:       "has space",
				NtfyURL:  "https://ntfy.sh",
				Topic:    "my-topic",
				Package:  "com.myClaudia.mobile",
				Receiver: ".NtfyReceiver",
			},
			code: "invalid_id",
		},
		{
			name: "invalid topic",
			req: subscribeRequest{
				ID:       "com.myClaudia.mobile",
				NtfyURL:  "https://ntfy.sh",
				Topic:    "bad topic",
				Package:  "com.myClaudia.mobile",
				Receiver: ".NtfyReceiver",
			},
			code: "invalid_topic",
		},
		{
			name: "invalid url with path",
			req: subscribeRequest{
				ID:       "com.myClaudia.mobile",
				NtfyURL:  "https://ntfy.sh/root",
				Topic:    "my-topic",
				Package:  "com.myClaudia.mobile",
				Receiver: ".NtfyReceiver",
			},
			code: "invalid_ntfy_url",
		},
		{
			name: "missing bearer token",
			req: subscribeRequest{
				ID:       "com.myClaudia.mobile",
				NtfyURL:  "https://ntfy.sh",
				Topic:    "my-topic",
				AuthMode: "bearer",
				Package:  "com.myClaudia.mobile",
				Receiver: ".NtfyReceiver",
			},
			code: "missing_auth_token",
		},
		{
			name: "invalid auth mode",
			req: subscribeRequest{
				ID:       "com.myClaudia.mobile",
				NtfyURL:  "https://ntfy.sh",
				Topic:    "my-topic",
				AuthMode: "digest",
				Package:  "com.myClaudia.mobile",
				Receiver: ".NtfyReceiver",
			},
			code: "invalid_auth_mode",
		},
		{
			name: "missing basic auth credentials",
			req: subscribeRequest{
				ID:       "com.myClaudia.mobile",
				NtfyURL:  "https://ntfy.sh",
				Topic:    "my-topic",
				AuthMode: "basic",
				Username: "alice",
				Package:  "com.myClaudia.mobile",
				Receiver: ".NtfyReceiver",
			},
			code: "missing_basic_auth",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSubscribeRequest(tc.req)
			if err == nil {
				t.Fatalf("expected error")
			}
			validation, ok := err.(validationError)
			if !ok {
				t.Fatalf("expected validationError, got %T", err)
			}
			if validation.code != tc.code {
				t.Fatalf("expected code %s, got %s", tc.code, validation.code)
			}
		})
	}
}

func TestNormalizeMessage(t *testing.T) {
	msg := ntfyMessage{
		ID:       "msg-1",
		Title:    "",
		Message:  "hello",
		Tags:     []string{"permission_request", "warning"},
		Priority: float64(4),
		Click:    "https://ntfy.example.com/session/42",
		Time:     1713100000,
	}

	normalized := normalizeMessage(msg, "topic-1", "MyClaudia")
	if normalized.Title != "MyClaudia" {
		t.Fatalf("expected fallback title, got %q", normalized.Title)
	}
	if normalized.Tags != "permission_request,warning" {
		t.Fatalf("unexpected tags %q", normalized.Tags)
	}
	if normalized.Priority != "high" {
		t.Fatalf("unexpected priority %q", normalized.Priority)
	}
	if normalized.MessageID != "msg-1" {
		t.Fatalf("unexpected message id %q", normalized.MessageID)
	}
	if normalized.ClickURL != "https://ntfy.example.com/session/42" {
		t.Fatalf("unexpected click url %q", normalized.ClickURL)
	}
	if normalized.OpenPayload == "" {
		t.Fatalf("expected open payload")
	}

	var payload map[string]string
	if err := json.Unmarshal([]byte(normalized.OpenPayload), &payload); err != nil {
		t.Fatalf("open payload is not json: %v", err)
	}
	if payload["click_url"] != "https://ntfy.example.com/session/42" {
		t.Fatalf("open payload missing click_url: %v", payload)
	}
}

func TestNormalizeClickURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   ", ""},
		{"valid https with surrounding space", " https://ntfy.example.com/s/42 ", "https://ntfy.example.com/s/42"},
		{"valid http with port", "http://10.0.0.2:8080/session", "http://10.0.0.2:8080/session"},
		{"non-http scheme", "intent://app/session/42", ""},
		{"host only", "example.com/session", ""},
		{"scheme without host", "https://", ""},
		{"too long", "https://ntfy.example.com/" + strings.Repeat("a", 2100), ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeClickURL(tc.raw); got != tc.want {
				t.Fatalf("normalizeClickURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestFallbackTitleForPackage(t *testing.T) {
	if got := fallbackTitleForPackage("com.example.app"); got != "app" {
		t.Fatalf("unexpected fallback title %q", got)
	}
	if got := fallbackTitleForPackage("app"); got != "app" {
		t.Fatalf("unexpected fallback title %q", got)
	}
}

func TestFullyQualifiedReceiver(t *testing.T) {
	if got := fullyQualifiedReceiver("com.myClaudia.mobile", ".NtfyReceiver"); got != "com.myClaudia.mobile/com.myClaudia.mobile.NtfyReceiver" {
		t.Fatalf("unexpected relative receiver %q", got)
	}
	if got := fullyQualifiedReceiver("com.myClaudia.mobile", "com.myClaudia.mobile.NtfyReceiver"); got != "com.myClaudia.mobile/com.myClaudia.mobile.NtfyReceiver" {
		t.Fatalf("unexpected absolute receiver %q", got)
	}
}
