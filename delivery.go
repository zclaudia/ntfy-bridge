package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"
)

type queuedMessage struct {
	msg ntfyMessage
	at  time.Time
}

type receipt struct {
	id     string
	result chan string
}

func (a *API) handleAck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var ack struct {
		ID     string `json:"delivery_id"`
		Status string `json:"status"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&ack) != nil || len(ack.ID) != 64 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch ack.Status {
	case "posted", "duplicate", "filtered", "expired", "permission_denied", "invalid", "failed":
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !a.manager.acknowledge(ack.ID, ack.Status) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *Manager) acknowledge(id, status string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.subs {
		s.ackMu.Lock()
		p := s.pending
		if p != nil && p.id == id {
			s.pending = nil
			p.result <- status
			s.ackMu.Unlock()
			return true
		}
		s.ackMu.Unlock()
	}
	return false
}

func (s *Subscription) enqueue(msg ntfyMessage) bool {
	if s.ctx.Err() != nil {
		return false
	}
	select {
	case s.queue <- queuedMessage{msg: msg, at: time.Now()}:
		s.received()
		return true
	default:
		s.completed("queue_full", 0)
		return false
	}
}

func (s *Subscription) processDeliveries() {
	// Independent ordered worker per subscription. No network or Android
	// command runs on the stream reader, and cursors advance in arrival order.
	for {
		select {
		case <-s.ctx.Done():
			return
		case item := <-s.queue:
			result := s.sendWithRetry(item.msg, s.dispatch, []time.Duration{0, 5 * time.Second, 15 * time.Second, 35 * time.Second}, 5*time.Second)
			if s.ctx.Err() != nil {
				return
			}
			s.completed(result, time.Since(item.at))
			log.Printf("[%s] delivery result=%s latency=%s", s.ID, result, time.Since(item.at).Round(time.Millisecond))
			s.commitCursor(item.msg)
		}
	}
}

type dispatchFunc func(context.Context, ntfyMessage, string) error

func (s *Subscription) sendWithRetry(msg ntfyMessage, send dispatchFunc, schedule []time.Duration, timeout time.Duration) string {
	if !s.ackEnabled {
		schedule = schedule[:1]
	}
	start := time.Now()
	result := "failed"
	for i, offset := range schedule {
		if s.ctx.Err() != nil {
			return "stopped"
		}
		if i != 0 {
			select {
			case <-s.ctx.Done():
				return "stopped"
			case <-time.After(time.Until(start.Add(offset))):
			}
			s.retried()
		}
		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		result = s.attempt(ctx, msg, send)
		cancel()
		if result != "failed" && result != "timeout" {
			break
		}
	}
	return result
}

func (s *Subscription) attempt(ctx context.Context, msg ntfyMessage, send dispatchFunc) string {
	var id string
	var reply chan string
	if s.ackEnabled {
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "failed"
		}
		id = hex.EncodeToString(nonce[:])
		reply = make(chan string, 1)
		s.ackMu.Lock()
		s.pending = &receipt{id: id, result: reply}
		s.ackMu.Unlock()
		defer func() {
			s.ackMu.Lock()
			s.pending = nil
			s.ackMu.Unlock()
		}()
	}
	if err := send(ctx, msg, id); err != nil {
		if errors.Is(err, errTargetStopped) {
			return "stopped"
		}
		if ctx.Err() != nil {
			return "timeout"
		}
		return "failed"
	}
	if reply == nil {
		return "dispatched"
	}
	select {
	case status := <-reply:
		return status
	case <-ctx.Done():
		return "timeout"
	}
}
