package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

func (s *Subscription) dispatch(ctx context.Context, msg ntfyMessage, id string) error {
	if os.Geteuid() == 0 {
		strategy, result, err := prepareTarget(ctx, s.Package, s.trusted)
		s.woke(strategy, result)
		if err != nil {
			return err
		}
	}
	return s.deliver(ctx, msg, id)
}

func (s *Subscription) deliver(ctx context.Context, msg ntfyMessage, id string) error {
	n := normalizeMessage(msg, s.Topic, fallbackTitleForPackage(s.Package))
	// ACK clients validate the entire JSON envelope; never split UTF-8 or JSON.
	if id != "" {
		if len(msg.Message) > 8192 {
			return errors.New("delivery envelope too large")
		}
		n.Body = strings.TrimSpace(msg.Message)
	}
	target := fullyQualifiedReceiver(s.Package, s.Receiver)
	args := []string{
		"start-foreground-service", "-n", target,
		"--es", "bridge_version", "2",
		"--es", "title", n.Title,
		"--es", "body", n.Body,
		"--es", "topic", n.Topic,
		"--es", "tags", n.Tags,
		"--es", "priority", n.Priority,
		"--es", "message_id", n.MessageID,
		"--es", "timestamp", n.Timestamp,
		"--es", "click_url", n.ClickURL,
		"--es", "open_payload", n.OpenPayload,
	}
	if id != "" {
		args = append(args, "--es", "delivery_id", id)
	}
	return runAMCommand(ctx, args, s.trusted)
}

func fullyQualifiedReceiver(pkg string, receiver string) string {
	if strings.HasPrefix(receiver, ".") {
		return pkg + "/" + pkg + receiver
	}
	return pkg + "/" + receiver
}

// Pass the script via stdin instead of a world-readable script in /data/local/tmp.
// Neither a secret receipt nor arbitrary message content belongs in a log.
var runAMCommand = func(ctx context.Context, args []string, trusted bool) error {
	if os.Geteuid() == 0 {
		cmd := exec.CommandContext(ctx, "su", "2000", "-c", "/system/bin/sh")
		var script strings.Builder
		script.WriteString("exec am")
		for _, arg := range args {
			script.WriteString(" '")
			script.WriteString(strings.ReplaceAll(arg, "'", "'\\''"))
			script.WriteByte('\'')
		}
		script.WriteByte('\n')
		cmd.Stdin = strings.NewReader(script.String())
		if err := startService(cmd); err == nil || !trusted || ctx.Err() != nil {
			return err
		}
	}
	return startService(exec.CommandContext(ctx, "am", args...))
}

func startService(cmd *exec.Cmd) error {
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.CombinedOutput()
	if err != nil {
		return err
	}
	text := string(out)
	if strings.Contains(text, "Error:") || strings.Contains(text, "Exception") || !strings.Contains(text, "Starting service:") {
		return errors.New("activity manager rejected service")
	}
	return nil
}
