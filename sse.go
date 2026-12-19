package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	neturl "net/url"
	"strings"
	"sync/atomic"
	"time"
)

var (
	sseReconnectInitial = time.Second
	sseReconnectMax     = 30 * time.Second
	sseIdleTimeout      = 120 * time.Second
)

var (
	errStreamIdleTimeout = errors.New("stream idle timeout")
	errDeliveryQueueFull = errors.New("delivery queue full")
)

func (s *Subscription) StartSSE() {
	backoff := sseReconnectInitial

	for {
		select {
		case <-s.ctx.Done():
			s.setStatus("stopped", false, "", 0)
			return
		default:
		}

		s.setStatus("connecting", false, "", 0)
		s.beginAttempt()
		err := s.connectAndListen()
		opened := s.attemptOpened()
		if opened || err == nil {
			backoff = sseReconnectInitial
		}

		waitFor := backoff
		if err != nil {
			if s.ctx.Err() != nil {
				s.setStatus("stopped", false, "", 0)
				return
			}
			s.setStatus("backoff", false, err.Error(), waitFor.Milliseconds())
			log.Printf("[%s] sse disconnected err=%v retry_in=%dms", s.ID, err, waitFor.Milliseconds())
		} else if opened {
			s.setStatus("backoff", false, "", waitFor.Milliseconds())
		}

		timer := time.NewTimer(waitFor)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			s.setStatus("stopped", false, "", 0)
			return
		case <-timer.C:
		}

		if err != nil && !opened {
			backoff = nextReconnectBackoff(backoff)
		}
	}
}

func nextReconnectBackoff(current time.Duration) time.Duration {
	if current < sseReconnectInitial {
		return sseReconnectInitial
	}
	next := current * 2
	if next > sseReconnectMax {
		return sseReconnectMax
	}
	return next
}

func (s *Subscription) connectAndListen() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}

	cursor, unsupported := s.replayCursor()
	since := ""
	if cursor != "" && !unsupported {
		since = cursor
		s.setReplay("replaying")
	} else if cursor != "" {
		s.setReplay("unsupported")
	} else {
		s.setReplay("live")
	}

	var attempt *streamAttempt
	var resp *http.Response
	for {
		next, response, err := s.openStream(since)
		if err != nil {
			return err
		}
		if response.StatusCode < 400 {
			attempt, resp = next, response
			break
		}
		status := response.StatusCode
		next.close(response)
		if since != "" && gatewayRejectsSince(status) {
			if permanentReplayUnsupported(status) {
				s.markReplayUnsupported()
			}
			log.Printf("[%s] sse since rejected status=%d; retrying live", s.ID, status)
			since = ""
			s.setReplay("unsupported")
			continue
		}
		return fmt.Errorf("unexpected status: %d", status)
	}
	defer attempt.close(resp)

	s.markAttemptOpened()
	s.markConnected()
	streamURL := fmt.Sprintf("%s/%s/json", s.NtfyURL, s.Topic)
	log.Printf("[%s] sse connected url=%s replay=%t", s.ID, streamURL, since != "")

	reader := bufio.NewReader(&watchdogReader{reader: resp.Body, watchdog: attempt.watchdog})
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			if len(line) > 0 && errors.Is(readErr, io.EOF) {
				if err := s.handleStreamLine(line); err != nil {
					return err
				}
			}
			if err := s.ctx.Err(); err != nil {
				return err
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return s.attemptError(attempt, readErr)
		}
		if err := s.handleStreamLine(line); err != nil {
			return err
		}
	}
}

func (s *Subscription) handleStreamLine(raw string) error {
	line := strings.TrimSpace(raw)
	if line == "" {
		return nil
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}

	var msg ntfyMessage
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		log.Printf("[%s] failed to decode message: %v", s.ID, err)
		return nil
	}
	switch msg.Event {
	case "open", "keepalive", "message":
		s.heartbeat()
	default:
		log.Printf("[%s] ignoring event=%s", s.ID, msg.Event)
		return nil
	}
	if msg.Event != "message" {
		return nil
	}

	s.markMessageReceived()
	tracked := msg.ID != ""
	if tracked && !s.beginMessage(msg.ID) {
		log.Printf("[%s] skipping duplicate message_id=%s", s.ID, msg.ID)
		return nil
	}
	if !s.enqueue(msg) {
		if tracked {
			s.abortMessage(msg.ID)
		}
		if err := s.ctx.Err(); err != nil {
			return err
		}
		return errDeliveryQueueFull
	}
	log.Printf("[%s] queued message_id=%s", s.ID, msg.ID)
	return nil
}

type streamAttempt struct {
	cancel    context.CancelFunc
	watchdog  *idleTimer
	transport *http.Transport
}

func (a *streamAttempt) close(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if a.transport != nil {
		a.transport.CloseIdleConnections()
	}
	if a.watchdog != nil {
		a.watchdog.stop()
	}
	if a.cancel != nil {
		a.cancel()
	}
}

func (s *Subscription) openStream(since string) (*streamAttempt, *http.Response, error) {
	attemptCtx, cancel := context.WithCancel(s.ctx)
	attempt := &streamAttempt{
		cancel:   cancel,
		watchdog: newIdleTimer(cancel, sseIdleTimeout),
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs: loadAndroidCertPool(),
		},
		DisableKeepAlives: true,
	}
	attempt.transport = transport
	client := &http.Client{
		Timeout:   0,
		Transport: transport,
	}

	endpoint := fmt.Sprintf("%s/%s/json", s.NtfyURL, s.Topic)
	if since != "" {
		endpoint += "?since=" + neturl.QueryEscape(since)
	}
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		attempt.close(nil)
		return nil, nil, err
	}
	if s.AuthMode == "bearer" && s.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.AuthToken)
	} else if s.AuthMode == "basic" && s.Username != "" && s.Password != "" {
		req.SetBasicAuth(s.Username, s.Password)
	}

	resp, err := client.Do(req)
	if err != nil {
		mapped := s.attemptError(attempt, err)
		attempt.close(nil)
		return nil, nil, mapped
	}
	// The handshake is bounded by the watchdog; receiving response headers is
	// activity and starts a fresh idle window for the stream body.
	attempt.watchdog.touch()
	return attempt, resp, nil
}

func (s *Subscription) attemptError(attempt *streamAttempt, err error) error {
	if parentErr := s.ctx.Err(); parentErr != nil {
		return parentErr
	}
	if attempt.watchdog != nil && attempt.watchdog.expired.Load() {
		return fmt.Errorf("%w after %s", errStreamIdleTimeout, attempt.watchdog.timeout)
	}
	return err
}

type idleTimer struct {
	timeout time.Duration
	timer   *time.Timer
	expired atomic.Bool
}

func newIdleTimer(cancel context.CancelFunc, timeout time.Duration) *idleTimer {
	w := &idleTimer{timeout: timeout}
	w.timer = time.AfterFunc(timeout, func() {
		w.expired.Store(true)
		cancel()
	})
	return w
}

func (w *idleTimer) touch() {
	if w == nil || w.timer == nil || w.expired.Load() {
		return
	}
	w.timer.Reset(w.timeout)
}

func (w *idleTimer) stop() {
	if w != nil && w.timer != nil {
		w.timer.Stop()
	}
}

type watchdogReader struct {
	reader   io.Reader
	watchdog *idleTimer
}

func (r *watchdogReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.watchdog.touch()
	}
	return n, err
}

func gatewayRejectsSince(status int) bool {
	switch status {
	case http.StatusBadRequest,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusGone,
		http.StatusUnprocessableEntity,
		http.StatusNotImplemented,
		http.StatusBadGateway:
		return true
	default:
		return false
	}
}

func permanentReplayUnsupported(status int) bool {
	switch status {
	case http.StatusBadRequest,
		http.StatusMethodNotAllowed,
		http.StatusGone,
		http.StatusUnprocessableEntity,
		http.StatusNotImplemented:
		return true
	default:
		return false
	}
}
