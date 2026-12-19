package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errTargetStopped = errors.New("target package stopped")

const (
	wakeCommandTimeout      = 1 * time.Second
	wakeCommandWaitDelay    = 300 * time.Millisecond
	wakeOverallTimeout      = 3 * time.Second
	wakeMaxOutputBytes      = 1 << 20
	wakeDeviceIdleDuration  = "15000"
	wakeFirstApplicationUID = 10000
	wakeLastApplicationUID  = 19999
)

type wakeCommandRunner func(ctx context.Context, name string, args ...string) (string, error)

type wakeEnv struct {
	run            wakeCommandRunner
	processRunning func(pkg string, uid int) (running bool, known bool)
}

var defaultWakeEnv = &wakeEnv{
	run: execWakeCommand,
	processRunning: func(pkg string, _ int) (bool, bool) {
		out, err := execWakeCommand(context.Background(), "pidof", pkg)
		return err == nil && strings.TrimSpace(out) != "", err == nil
	},
}

// prepareTarget checks the target package and, for trusted subscribers,
// attempts a temporary Android wakeup (thaw frozen process + doze temp
// whitelist) before the daemon delivers the foreground service start.
//
// It returns strategy/result strings for logging. The only error callers are
// expected to special-case is errTargetStopped (matched with errors.Is), which
// means delivery should be skipped for a force-stopped, disabled, or
// uninstalled package. Optional commands are best-effort and never return an
// error, so legacy untrusted subscribers are not blocked on unsupported ROMs.
func prepareTarget(ctx context.Context, pkg string, trusted bool) (strategy, result string, err error) {
	return prepareTargetWithEnv(ctx, pkg, trusted, defaultWakeEnv)
}

func prepareTargetWithEnv(ctx context.Context, pkg string, trusted bool, env *wakeEnv) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if env == nil {
		env = defaultWakeEnv
	}
	if env.run == nil {
		env = &wakeEnv{run: execWakeCommand, processRunning: env.processRunning}
	}
	if len(pkg) == 0 || len(pkg) > 255 || !packagePattern.MatchString(pkg) {
		return "none", "invalid", nil
	}

	ctx, cancel := context.WithTimeout(ctx, wakeOverallTimeout)
	defer cancel()

	target, outcome, err := wakeInspectTarget(ctx, env, pkg)
	if outcome != "" || err != nil {
		return "none", outcome, err
	}
	if !trusted {
		return "none", "untrusted", nil
	}
	if !target.dumpKnown || !target.uidKnown {
		return "none", "unsupported", nil
	}
	if target.uidMismatch || target.shared || target.system || !wakeSafeUID(target.uid) {
		return "none", "unsafe", nil
	}

	frozen, frozenKnown := wakeCheckFrozen(ctx, env, pkg)
	if !frozenKnown {
		strategy := "none"
		if wakeApplyTempWhitelist(ctx, env, pkg) {
			strategy = "temporary"
		}
		return strategy, "unsupported", nil
	}
	if !frozen {
		strategy := "none"
		if wakeApplyTempWhitelist(ctx, env, pkg) {
			strategy = "temporary"
		}
		running, known := false, false
		if env.processRunning != nil {
			running, known = env.processRunning(pkg, target.uid)
		}
		if known && running {
			return strategy, "awake", nil
		}
		return strategy, "cold", nil
	}

	// The target is frozen. Apply the temporary Doze whitelist first so the
	// thaw happens as close as possible to the foreground-service start.
	_ = wakeApplyTempWhitelist(ctx, env, pkg)
	if ctx.Err() == nil {
		if _, thawErr := env.run(ctx, "cmd", "greezer", "thuid", strconv.Itoa(target.uid), "0"); thawErr == nil {
			if stillFrozen, known := wakeCheckFrozen(ctx, env, pkg); known && !stillFrozen {
				return "greezer", "thawed", nil
			}
		}
	}
	if ctx.Err() == nil {
		if _, unfreezeErr := env.run(ctx, "cmd", "activity", "unfreeze", pkg); unfreezeErr == nil {
			if stillFrozen, known := wakeCheckFrozen(ctx, env, pkg); known && !stillFrozen {
				return "android", "thawed", nil
			}
		}
	}
	return "none", "failed", nil
}

type wakeTargetState struct {
	uid         int
	uidKnown    bool
	uidMismatch bool
	shared      bool
	system      bool
	dumpKnown   bool
}

func wakeInspectTarget(ctx context.Context, env *wakeEnv, pkg string) (wakeTargetState, string, error) {
	listOut, listErr := env.run(ctx, "cmd", "package", "list", "packages", "-U", "--user", "0", pkg)
	var listUID int
	var listFound, listUIDKnown bool
	if listErr == nil {
		listUID, listFound, listUIDKnown = parseWakePackageUIDList(listOut, pkg)
	}

	var dumpOut string
	var dumpErr error
	if ctx.Err() == nil {
		dumpOut, dumpErr = env.run(ctx, "dumpsys", "package", pkg)
	} else {
		dumpErr = ctx.Err()
	}
	dumpInfo := wakePackageDump{}
	if dumpErr == nil {
		dumpInfo = parseWakePackageDump(dumpOut, pkg)
	}

	listOK := listErr == nil
	dumpResponded := dumpErr == nil
	dumpOK := dumpResponded && dumpInfo.found

	if !listFound && !dumpOK {
		if listOK {
			return wakeTargetState{}, "stopped", fmt.Errorf("%w: package %s is not installed for user 0", errTargetStopped, pkg)
		}
		if dumpResponded && wakeDumpReportsMissing(dumpOut, pkg) {
			return wakeTargetState{}, "stopped", fmt.Errorf("%w: package %s is not installed for user 0", errTargetStopped, pkg)
		}
		return wakeTargetState{}, "unsupported", nil
	}

	if dumpOK && dumpInfo.installedKnown {
		if !dumpInfo.installed {
			return wakeTargetState{}, "stopped", fmt.Errorf("%w: package %s is not installed for user 0", errTargetStopped, pkg)
		}
	} else if listOK && !listFound {
		return wakeTargetState{}, "stopped", fmt.Errorf("%w: package %s is not installed for user 0", errTargetStopped, pkg)
	}

	if dumpOK {
		if dumpInfo.stopped {
			return wakeTargetState{}, "stopped", fmt.Errorf("%w: package %s is stopped", errTargetStopped, pkg)
		}
		if dumpInfo.disabled {
			return wakeTargetState{}, "stopped", fmt.Errorf("%w: package %s is disabled for user 0", errTargetStopped, pkg)
		}
	}

	state := wakeTargetState{
		shared:    dumpOK && dumpInfo.shared,
		system:    dumpOK && dumpInfo.system,
		dumpKnown: dumpOK,
	}
	if listUIDKnown {
		state.uid = listUID
		state.uidKnown = true
	}
	if dumpOK && dumpInfo.uidKnown {
		if state.uidKnown && state.uid != dumpInfo.uid {
			state.uidMismatch = true
		} else if !state.uidKnown {
			state.uid = dumpInfo.uid
			state.uidKnown = true
		}
	}
	return state, "", nil
}

func wakeDumpReportsMissing(output, pkg string) bool {
	lowered := strings.ToLower(output)
	if strings.Contains(lowered, "unable to find package") || strings.Contains(lowered, "unknown package") {
		return true
	}
	return strings.Contains(output, pkg) && strings.Contains(lowered, "not found") && strings.Contains(lowered, "package")
}

func wakeSafeUID(uid int) bool {
	return uid >= wakeFirstApplicationUID && uid <= wakeLastApplicationUID
}

func wakeCheckFrozen(ctx context.Context, env *wakeEnv, pkg string) (bool, bool) {
	if ctx.Err() != nil {
		return false, false
	}
	output, err := env.run(ctx, "cmd", "activity", "isfrozen", pkg)
	if strings.Contains(output, "could not find process") {
		return false, true
	}
	if err != nil {
		return false, false
	}
	return parseWakeFrozenState(output)
}

func wakeApplyTempWhitelist(ctx context.Context, env *wakeEnv, pkg string) bool {
	if ctx.Err() != nil {
		return false
	}
	_, err := env.run(ctx, "cmd", "deviceidle", "tempwhitelist", "-u", "0", "-d", wakeDeviceIdleDuration, pkg)
	return err == nil
}

func parseWakePackageUIDList(output, pkg string) (uid int, found bool, uidKnown bool) {
	prefix := "package:" + pkg
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != prefix {
			continue
		}
		found = true
		for _, field := range fields[1:] {
			if !strings.HasPrefix(field, "uid:") {
				continue
			}
			value, err := strconv.Atoi(strings.TrimPrefix(field, "uid:"))
			if err == nil && value > 0 {
				uid = value
				uidKnown = true
				return uid, found, uidKnown
			}
			break
		}
	}
	return 0, found, false
}

type wakePackageDump struct {
	found          bool
	uid            int
	uidKnown       bool
	shared         bool
	system         bool
	installed      bool
	installedKnown bool
	stopped        bool
	disabled       bool
}

func parseWakePackageDump(output, pkg string) wakePackageDump {
	var info wakePackageDump
	headerPrefix := "Package [" + pkg + "]"
	inPackage := false
	packageIndent := 0
	inUser0 := false
	user0Indent := 0

	for _, raw := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))

		if strings.HasPrefix(trimmed, "Package [") {
			if inPackage {
				break
			}
			if strings.HasPrefix(trimmed, headerPrefix) {
				rest := strings.TrimPrefix(trimmed, headerPrefix)
				if rest == "" || strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "(") || strings.HasPrefix(rest, ":") {
					inPackage = true
					info.found = true
					packageIndent = indent
				}
			}
			continue
		}
		if !inPackage {
			continue
		}
		if indent <= packageIndent {
			break
		}
		if strings.HasPrefix(trimmed, "User ") {
			inUser0 = false
			if strings.HasPrefix(trimmed, "User 0:") {
				inUser0 = true
				user0Indent = indent
				parseWakeUser0State(strings.TrimPrefix(trimmed, "User 0:"), &info)
			}
			continue
		}
		if inUser0 {
			if indent <= user0Indent {
				inUser0 = false
			} else if strings.HasSuffix(trimmed, ":") {
				inUser0 = false
				continue
			} else {
				parseWakeUser0State(trimmed, &info)
				continue
			}
		}

		switch {
		case strings.HasPrefix(trimmed, "userId="):
			if uid, ok := parseWakeInt(strings.TrimPrefix(trimmed, "userId=")); ok && !info.uidKnown {
				info.uid = uid
				info.uidKnown = true
			}
		case strings.HasPrefix(trimmed, "appId="):
			if uid, ok := parseWakeInt(strings.TrimPrefix(trimmed, "appId=")); ok && !info.uidKnown {
				info.uid = uid
				info.uidKnown = true
			}
		case strings.HasPrefix(trimmed, "uid="):
			if uid, ok := parseWakeInt(strings.TrimPrefix(trimmed, "uid=")); ok && !info.uidKnown {
				info.uid = uid
				info.uidKnown = true
			}
		case strings.HasPrefix(trimmed, "sharedUser="):
			value := strings.TrimSpace(strings.TrimPrefix(trimmed, "sharedUser="))
			info.shared = value != "" && !strings.EqualFold(value, "null") && !strings.EqualFold(value, "none")
		case strings.HasPrefix(trimmed, "pkgFlags=["), strings.HasPrefix(trimmed, "flags=["):
			if wakeFlagsContainSystem(trimmed) {
				info.system = true
			}
		}
	}
	return info
}

func parseWakeUser0State(line string, info *wakePackageDump) {
	for _, field := range strings.Fields(line) {
		field = strings.Trim(field, ",;")
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "installed":
			if parsed, ok := parseWakeBool(value); ok {
				info.installed = parsed
				info.installedKnown = true
			}
		case "stopped":
			if parsed, ok := parseWakeBool(value); ok {
				info.stopped = parsed
			}
		case "enabled":
			// Android 0 is COMPONENT_ENABLED_STATE_DEFAULT, not false.
			if value == "2" || value == "3" || value == "4" || value == "false" {
				info.disabled = true
			}
		}
	}
}

func wakeFlagsContainSystem(line string) bool {
	start := strings.IndexByte(line, '[')
	if start < 0 {
		return false
	}
	content := line[start+1:]
	if end := strings.LastIndexByte(content, ']'); end >= 0 {
		content = content[:end]
	}
	for _, token := range strings.Fields(content) {
		token = strings.Trim(token, ",;")
		if token == "SYSTEM" {
			return true
		}
	}
	return false
}

func parseWakeInt(value string) (int, bool) {
	value = strings.Trim(strings.TrimSpace(value), ",;")
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, false
	}
	return parsed, true
}

func parseWakeBool(value string) (bool, bool) {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(value), ",;")) {
	case "true", "1", "yes":
		return true, true
	case "false", "0", "no":
		return false, true
	default:
		return false, false
	}
}

func parseWakeFrozenState(output string) (bool, bool) {
	lowered := strings.ToLower(output)
	for _, rawLine := range strings.Split(lowered, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.Contains(line, "not frozen") || strings.Contains(line, "unfrozen") || strings.Contains(line, "not_frozen") {
			return false, true
		}
		if !strings.Contains(line, "frozen") &&
			line != "true" && line != "false" &&
			line != "1" && line != "0" &&
			line != "yes" && line != "no" {
			continue
		}
		normalized := strings.Map(func(r rune) rune {
			switch r {
			case '=', '>', ':', ',', ';', '[', ']', '(', ')', '{', '}', '"', '\'':
				return ' '
			default:
				return r
			}
		}, line)
		for _, field := range strings.Fields(normalized) {
			switch field {
			case "true", "yes", "1":
				return true, true
			case "false", "no", "0":
				return false, true
			}
		}
	}
	return false, false
}

type wakeBoundedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *wakeBoundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := len(p)
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		_, _ = b.buf.Write(p)
	}
	return total, nil
}

func (b *wakeBoundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func execWakeCommand(ctx context.Context, name string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, wakeCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, name, args...)
	cmd.WaitDelay = wakeCommandWaitDelay
	buf := &wakeBoundedBuffer{limit: wakeMaxOutputBytes}
	cmd.Stdout = buf
	cmd.Stderr = buf

	runErr := cmd.Run()
	output := buf.String()
	if runErr != nil {
		if ctxErr := cmdCtx.Err(); ctxErr != nil {
			return output, ctxErr
		}
		return output, runErr
	}
	return output, nil
}
