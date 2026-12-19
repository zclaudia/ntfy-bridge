package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	cursorFileVersion     = 1
	maxCursorIDByteLength = 64
)

type streamState struct {
	mu                sync.Mutex
	loaded            bool
	cursor            string
	pending           map[string]struct{}
	replayUnsupported bool
	attemptOpened     bool
}

type cursorFile struct {
	Version   int       `json:"version"`
	MessageID string    `json:"message_id"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

func validCursorID(id string) bool {
	if len(id) == 0 || len(id) > maxCursorIDByteLength {
		return false
	}
	for i := range len(id) {
		ch := id[i]
		switch {
		case ch >= 'a' && ch <= 'z':
		case ch >= 'A' && ch <= 'Z':
		case ch >= '0' && ch <= '9':
		case ch == '-', ch == '_', ch == '.', ch == ':':
		default:
			return false
		}
	}
	return true
}

func (s *Subscription) cursorPath() string {
	if s.dataDir == "" {
		return ""
	}
	return filepath.Join(s.dataDir, "cursor-"+s.fingerprint()+".json")
}

func (s *Subscription) ensureCursorLoadedLocked() {
	if s.stream.loaded {
		return
	}
	s.stream.loaded = true
	path := s.cursorPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var saved cursorFile
	if err := json.Unmarshal(data, &saved); err != nil {
		return
	}
	if saved.Version != cursorFileVersion || !validCursorID(saved.MessageID) {
		return
	}
	s.stream.cursor = saved.MessageID
}

func (s *Subscription) replayCursor() (string, bool) {
	s.stream.mu.Lock()
	defer s.stream.mu.Unlock()
	s.ensureCursorLoadedLocked()
	return s.stream.cursor, s.stream.replayUnsupported
}

func (s *Subscription) markReplayUnsupported() {
	s.stream.mu.Lock()
	s.stream.replayUnsupported = true
	s.stream.mu.Unlock()
}

func (s *Subscription) beginMessage(id string) bool {
	if id == "" {
		return true
	}
	s.stream.mu.Lock()
	defer s.stream.mu.Unlock()
	s.ensureCursorLoadedLocked()
	if id == s.stream.cursor {
		return false
	}
	if s.stream.pending == nil {
		s.stream.pending = make(map[string]struct{})
	}
	if _, exists := s.stream.pending[id]; exists {
		return false
	}
	s.stream.pending[id] = struct{}{}
	return true
}

func (s *Subscription) abortMessage(id string) {
	if id == "" {
		return
	}
	s.stream.mu.Lock()
	delete(s.stream.pending, id)
	s.stream.mu.Unlock()
}

// commitCursor advances the durable replay cursor only after the ordered
// delivery worker has finished with the message.
func (s *Subscription) commitCursor(msg ntfyMessage) {
	id := msg.ID
	if id == "" {
		return
	}
	s.stream.mu.Lock()
	defer s.stream.mu.Unlock()
	delete(s.stream.pending, id)
	if !validCursorID(id) {
		return
	}
	if s.stream.cursor == id {
		return
	}
	s.stream.loaded = true
	s.stream.cursor = id
	s.persistCursorLocked(id)
}

func (s *Subscription) persistCursorLocked(id string) {
	path := s.cursorPath()
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[%s] cursor persist mkdir failed: %v", s.ID, err)
		return
	}
	payload, err := json.Marshal(cursorFile{
		Version:   cursorFileVersion,
		MessageID: id,
		UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		log.Printf("[%s] cursor persist encode failed: %v", s.ID, err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".cursor-*.tmp")
	if err != nil {
		log.Printf("[%s] cursor persist create failed: %v", s.ID, err)
		return
	}
	tmpPath := tmp.Name()
	removeTmp := true
	defer func() {
		if removeTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		log.Printf("[%s] cursor persist chmod failed: %v", s.ID, err)
		return
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		log.Printf("[%s] cursor persist write failed: %v", s.ID, err)
		return
	}
	if err := tmp.Close(); err != nil {
		log.Printf("[%s] cursor persist close failed: %v", s.ID, err)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		log.Printf("[%s] cursor persist rename failed: %v", s.ID, err)
		return
	}
	removeTmp = false
}

func (s *Subscription) clearCursor() {
	s.stream.mu.Lock()
	defer s.stream.mu.Unlock()
	s.stream.loaded = true
	s.stream.cursor = ""
	s.stream.pending = make(map[string]struct{})
	s.stream.replayUnsupported = false
	path := s.cursorPath()
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("[%s] cursor remove failed: %v", s.ID, err)
	}
}

func (s *Subscription) beginAttempt() {
	s.stream.mu.Lock()
	s.stream.attemptOpened = false
	s.stream.mu.Unlock()
}

func (s *Subscription) markAttemptOpened() {
	s.stream.mu.Lock()
	s.stream.attemptOpened = true
	s.stream.mu.Unlock()
}

func (s *Subscription) attemptOpened() bool {
	s.stream.mu.Lock()
	defer s.stream.mu.Unlock()
	return s.stream.attemptOpened
}
