package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// The public loopback registration API is not an authority. Pin the entire
// source, credentials and destination, never just the client-supplied ID.
func (s *Subscription) fingerprint() string {
	data, _ := json.Marshal(s.persisted())
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func privateDir(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0 &&
		info.Sys().(*syscall.Stat_t).Uid == 0 && os.Geteuid() == 0
}

func (s *Subscription) authorization(dir string) (bool, bool) {
	if !privateDir(dir) || !idPattern.MatchString(s.ID) {
		return false, false
	}
	path := filepath.Join(dir, "grant-"+s.ID)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return false, false
	}
	grant, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return s.matchGrant(string(grant))
}

func (s *Subscription) matchGrant(grant string) (bool, bool) {
	digest := s.fingerprint()
	ack := grant == "ack:"+digest
	return ack || grant == "wake:"+digest, ack
}

func pinSubscription(dir, id, target, mode string) error {
	if !privateDir(dir) || !idPattern.MatchString(id) {
		return errors.New("requires root, a private root-owned directory and valid ID")
	}
	path := filepath.Join(dir, "grant-"+id)
	if mode == "off" {
		return os.Remove(path)
	}
	if mode != "wake" && mode != "ack" {
		return errors.New("choose -mode wake, ack or off")
	}
	data, err := os.ReadFile(filepath.Join(dir, "subs.json"))
	if err != nil {
		return err
	}
	var saved persistedSubscriptions
	if json.Unmarshal(data, &saved) != nil {
		return errors.New("invalid subscription store")
	}
	item, ok := saved.Subscriptions[id]
	if !ok || fullyQualifiedReceiver(item.Package, item.Receiver) != target {
		return errors.New("no matching subscription and target")
	}
	input := subscribeRequest{ID: id, NtfyURL: item.NtfyURL, Topic: item.Topic, AuthMode: item.AuthMode,
		AuthToken: item.AuthToken, Username: item.Username, Password: item.Password, Package: item.Package, Receiver: item.Receiver}
	sub, err := newSubscription(input)
	if err != nil {
		return err
	}
	defer sub.Stop()
	file, err := os.CreateTemp(dir, ".grant-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(mode + ":" + sub.fingerprint())
	if err := file.Close(); err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	return os.Rename(file.Name(), path)
}
