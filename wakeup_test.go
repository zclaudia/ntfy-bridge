package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	wakeTestPkg = "com.zclaudia.ompmobile"
	wakeTestUID = 10190
)

var (
	wakeTestListKey     = "cmd package list packages -U --user 0 " + wakeTestPkg
	wakeTestDumpKey     = "dumpsys package " + wakeTestPkg
	wakeTestFrozenKey   = "cmd activity isfrozen " + wakeTestPkg
	wakeTestTempKey     = "cmd deviceidle tempwhitelist -u 0 -d 15000 " + wakeTestPkg
	wakeTestGreezerKey  = "cmd greezer thuid 10190 0"
	wakeTestUnfreezeKey = "cmd activity unfreeze " + wakeTestPkg
)

type wakeCommandReply struct {
	output string
	err    error
}

type wakeFakeRunner struct {
	t       *testing.T
	replies map[string][]wakeCommandReply
	calls   []string
}

func newWakeFakeRunner(t *testing.T) *wakeFakeRunner {
	return &wakeFakeRunner{t: t, replies: make(map[string][]wakeCommandReply)}
}

func (f *wakeFakeRunner) add(key string, replies ...wakeCommandReply) {
	f.replies[key] = append(f.replies[key], replies...)
}

func (f *wakeFakeRunner) run(ctx context.Context, name string, args ...string) (string, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, key)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	queue := f.replies[key]
	if len(queue) == 0 {
		f.t.Errorf("unexpected command: %s", key)
		return "", fmt.Errorf("unexpected command: %s", key)
	}
	reply := queue[0]
	if len(queue) == 1 {
		delete(f.replies, key)
	} else {
		f.replies[key] = queue[1:]
	}
	return reply.output, reply.err
}

type wakeFakeProcess struct {
	running bool
	known   bool
	calls   int
	lastPkg string
	lastUID int
}

func (p *wakeFakeProcess) check(pkg string, uid int) (bool, bool) {
	p.calls++
	p.lastPkg = pkg
	p.lastUID = uid
	return p.running, p.known
}

func wakeFakeEnv(runner *wakeFakeRunner, process *wakeFakeProcess) *wakeEnv {
	if process == nil {
		process = &wakeFakeProcess{}
	}
	return &wakeEnv{
		run:            runner.run,
		processRunning: process.check,
	}
}

func wakeListReplyOK() wakeCommandReply {
	return wakeCommandReply{output: "package:" + wakeTestPkg + " uid:10190\n"}
}

func wakeListReplyFor(pkg string, uid int) wakeCommandReply {
	return wakeCommandReply{output: fmt.Sprintf("package:%s uid:%d\n", pkg, uid)}
}

func wakeDumpReplyWith(uid int, sharedUser, pkgFlags, user0 string) wakeCommandReply {
	if sharedUser == "" {
		sharedUser = "null"
	}
	if pkgFlags == "" {
		pkgFlags = "HAS_CODE ALLOW_CLEAR_USER_DATA ALLOW_BACKUP"
	}
	if user0 == "" {
		user0 = "ceDataInode=123 installed=true hidden=false suspended=false stopped=false notLaunched=false enabled=0 instant=false virtual=false"
	}
	return wakeCommandReply{output: fmt.Sprintf(`DUMP OF SERVICE package:
Packages:
  Package [%s] (abcdef):
    userId=%d
    pkg=Package{123}
    codePath=/data/app/~~abc/com.zclaudia.ompmobile/base.apk
    sharedUser=%s
    pkgFlags=[ %s ]
    User 0: %s
      runtime permissions:
Package Changes:
  Sequence number=42
`, wakeTestPkg, uid, sharedUser, pkgFlags, user0)}
}

func wakeDumpReplyOK() wakeCommandReply {
	return wakeDumpReplyWith(wakeTestUID, "", "", "")
}

func wakeErrReply(message string) wakeCommandReply {
	return wakeCommandReply{err: errors.New(message)}
}

func wakeAssertCalls(t *testing.T, runner *wakeFakeRunner, want ...string) {
	t.Helper()
	if len(runner.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", runner.calls, want)
	}
	for i := range want {
		if runner.calls[i] != want[i] {
			t.Fatalf("calls[%d] = %q, want %q (all=%v)", i, runner.calls[i], want[i], runner.calls)
		}
	}
}

func TestPrepareTargetTrustedColdAppliesTemporaryWhitelist(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey, wakeCommandReply{output: "false\n"})
	runner.add(wakeTestTempKey, wakeCommandReply{})
	process := &wakeFakeProcess{running: false, known: true}

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, process))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "temporary" || result != "cold" {
		t.Fatalf("strategy/result = %q/%q, want temporary/cold", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey)
	if process.calls != 1 || process.lastPkg != wakeTestPkg || process.lastUID != wakeTestUID {
		t.Fatalf("process check = %+v", process)
	}
}

func TestPrepareTargetTrustedAwake(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey, wakeCommandReply{output: "frozen=false\n"})
	runner.add(wakeTestTempKey, wakeCommandReply{})
	process := &wakeFakeProcess{running: true, known: true}

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, process))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "temporary" || result != "awake" {
		t.Fatalf("strategy/result = %q/%q, want temporary/awake", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey)
}

func TestPrepareTargetTrustedFrozenThawsWithGreezer(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey,
		wakeCommandReply{output: "true\n"},
		wakeCommandReply{output: "false\n"},
	)
	runner.add(wakeTestTempKey, wakeCommandReply{})
	runner.add(wakeTestGreezerKey, wakeCommandReply{output: "THAW cmd_thuid caller 0\nfrozen=>false\n"})

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "greezer" || result != "thawed" {
		t.Fatalf("strategy/result = %q/%q, want greezer/thawed", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey, wakeTestGreezerKey, wakeTestFrozenKey)
}

func TestPrepareTargetTrustedFrozenFallsBackToActivityUnfreeze(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey,
		wakeCommandReply{output: "true\n"},
		wakeCommandReply{output: "false\n"},
	)
	runner.add(wakeTestTempKey, wakeCommandReply{})
	runner.add(wakeTestGreezerKey, wakeErrReply("greezer unavailable"))
	runner.add(wakeTestUnfreezeKey, wakeCommandReply{output: "Unfreezing process " + wakeTestPkg})

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "android" || result != "thawed" {
		t.Fatalf("strategy/result = %q/%q, want android/thawed", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey, wakeTestGreezerKey, wakeTestUnfreezeKey, wakeTestFrozenKey)
}

func TestPrepareTargetTrustedFrozenGreezerStillFrozenFallsBack(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey,
		wakeCommandReply{output: "true\n"},
		wakeCommandReply{output: "true\n"},
		wakeCommandReply{output: "false\n"},
	)
	runner.add(wakeTestTempKey, wakeCommandReply{})
	runner.add(wakeTestGreezerKey, wakeCommandReply{})
	runner.add(wakeTestUnfreezeKey, wakeCommandReply{output: "Unfreezing process " + wakeTestPkg})

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "android" || result != "thawed" {
		t.Fatalf("strategy/result = %q/%q, want android/thawed", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey, wakeTestGreezerKey, wakeTestFrozenKey, wakeTestUnfreezeKey, wakeTestFrozenKey)
}

func TestPrepareTargetTrustedFrozenThawFailure(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey, wakeCommandReply{output: "true\n"})
	runner.add(wakeTestTempKey, wakeCommandReply{})
	runner.add(wakeTestGreezerKey, wakeErrReply("greezer failed"))
	runner.add(wakeTestUnfreezeKey, wakeErrReply("unfreeze failed"))

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "failed" {
		t.Fatalf("strategy/result = %q/%q, want none/failed", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey, wakeTestGreezerKey, wakeTestUnfreezeKey)
}

func TestPrepareTargetTrustedTempWhitelistFailureIsBestEffort(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey, wakeCommandReply{output: "false\n"})
	runner.add(wakeTestTempKey, wakeErrReply("deviceidle unsupported"))
	process := &wakeFakeProcess{running: false, known: true}

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, process))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "cold" {
		t.Fatalf("strategy/result = %q/%q, want none/cold", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey)
}

func TestPrepareTargetTrustedFrozenTempWhitelistFailureStillThaws(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey,
		wakeCommandReply{output: "true\n"},
		wakeCommandReply{output: "false\n"},
	)
	runner.add(wakeTestTempKey, wakeErrReply("tempwhitelist failed"))
	runner.add(wakeTestGreezerKey, wakeCommandReply{})

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "greezer" || result != "thawed" {
		t.Fatalf("strategy/result = %q/%q, want greezer/thawed", strategy, result)
	}
}

func TestPrepareTargetTrustedFrozenStateUnsupported(t *testing.T) {
	tests := []struct {
		name      string
		tempReply wakeCommandReply
		wantStrat string
	}{
		{name: "temp whitelist applied", tempReply: wakeCommandReply{}, wantStrat: "temporary"},
		{name: "temp whitelist failed", tempReply: wakeErrReply("unsupported"), wantStrat: "none"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := newWakeFakeRunner(t)
			runner.add(wakeTestListKey, wakeListReplyOK())
			runner.add(wakeTestDumpKey, wakeDumpReplyOK())
			runner.add(wakeTestFrozenKey, wakeErrReply("isfrozen unsupported"))
			runner.add(wakeTestTempKey, tc.tempReply)

			strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
			if err != nil {
				t.Fatalf("prepareTarget error: %v", err)
			}
			if strategy != tc.wantStrat || result != "unsupported" {
				t.Fatalf("strategy/result = %q/%q, want %s/unsupported", strategy, result, tc.wantStrat)
			}
			wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey, wakeTestFrozenKey, wakeTestTempKey)
		})
	}
}

func TestPrepareTargetStoppedDisabledUninstalled(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*wakeFakeRunner)
	}{
		{
			name: "stopped",
			setup: func(r *wakeFakeRunner) {
				r.add(wakeTestListKey, wakeListReplyOK())
				r.add(wakeTestDumpKey, wakeDumpReplyWith(wakeTestUID, "", "", "ceDataInode=123 installed=true hidden=false suspended=false stopped=true notLaunched=false enabled=0 instant=false virtual=false"))
			},
		},
		{
			name: "disabled",
			setup: func(r *wakeFakeRunner) {
				r.add(wakeTestListKey, wakeListReplyOK())
				r.add(wakeTestDumpKey, wakeDumpReplyWith(wakeTestUID, "", "", "ceDataInode=123 installed=true hidden=false suspended=false stopped=false notLaunched=false enabled=3 instant=false virtual=false"))
			},
		},
		{
			name: "installed false for user 0",
			setup: func(r *wakeFakeRunner) {
				r.add(wakeTestListKey, wakeListReplyOK())
				r.add(wakeTestDumpKey, wakeDumpReplyWith(wakeTestUID, "", "", "ceDataInode=0 installed=false hidden=false suspended=false stopped=true notLaunched=false enabled=0 instant=false virtual=false"))
			},
		},
		{
			name: "not installed list only",
			setup: func(r *wakeFakeRunner) {
				r.add(wakeTestListKey, wakeCommandReply{output: ""})
				r.add(wakeTestDumpKey, wakeCommandReply{output: "DUMP OF SERVICE package:\nUnable to find package: " + wakeTestPkg + "\n"})
			},
		},
		{
			name: "not installed dumpsys only",
			setup: func(r *wakeFakeRunner) {
				r.add(wakeTestListKey, wakeErrReply("list failed"))
				r.add(wakeTestDumpKey, wakeCommandReply{output: "DUMP OF SERVICE package:\nUnable to find package: " + wakeTestPkg + "\n"})
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, trusted := range []bool{false, true} {
				runner := newWakeFakeRunner(t)
				tc.setup(runner)
				strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, trusted, wakeFakeEnv(runner, &wakeFakeProcess{}))
				if !errors.Is(err, errTargetStopped) {
					t.Fatalf("trusted=%v err = %v, want errTargetStopped", trusted, err)
				}
				if strategy != "none" || result != "stopped" {
					t.Fatalf("trusted=%v strategy/result = %q/%q, want none/stopped", trusted, strategy, result)
				}
				wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
			}
		})
	}
}

func TestPrepareTargetTrustedRejectsUnsafeTargets(t *testing.T) {
	tests := []struct {
		name string
		list wakeCommandReply
		dump wakeCommandReply
	}{
		{
			name: "shared user",
			list: wakeListReplyOK(),
			dump: wakeDumpReplyWith(wakeTestUID, "SharedUserSetting{abc android.uid.shared}", "", ""),
		},
		{
			name: "system package flag",
			list: wakeListReplyOK(),
			dump: wakeDumpReplyWith(wakeTestUID, "", "SYSTEM HAS_CODE ALLOW_CLEAR_USER_DATA", ""),
		},
		{
			name: "system uid",
			list: wakeListReplyFor(wakeTestPkg, 1000),
			dump: wakeDumpReplyWith(1000, "", "", ""),
		},
		{
			name: "isolated uid",
			list: wakeListReplyFor(wakeTestPkg, 90000),
			dump: wakeDumpReplyWith(90000, "", "", ""),
		},
		{
			name: "uid mismatch",
			list: wakeListReplyOK(),
			dump: wakeDumpReplyWith(10200, "", "", ""),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := newWakeFakeRunner(t)
			runner.add(wakeTestListKey, tc.list)
			runner.add(wakeTestDumpKey, tc.dump)
			strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
			if err != nil {
				t.Fatalf("prepareTarget error: %v", err)
			}
			if strategy != "none" || result != "unsafe" {
				t.Fatalf("strategy/result = %q/%q, want none/unsafe", strategy, result)
			}
			wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
		})
	}
}

func TestPrepareTargetUntrustedNeverUsesPrivilegedWake(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	process := &wakeFakeProcess{}

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, false, wakeFakeEnv(runner, process))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "untrusted" {
		t.Fatalf("strategy/result = %q/%q, want none/untrusted", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
	if process.calls != 0 {
		t.Fatalf("untrusted path checked process %d times", process.calls)
	}
}

func TestPrepareTargetUntrustedOptionalInspectionUnsupported(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeErrReply("cmd package unsupported"))
	runner.add(wakeTestDumpKey, wakeErrReply("dumpsys failed"))

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, false, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "unsupported" {
		t.Fatalf("strategy/result = %q/%q, want none/unsupported", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
}

func TestPrepareTargetTrustedInspectionUnsupported(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeErrReply("cmd package unsupported"))
	runner.add(wakeTestDumpKey, wakeErrReply("dumpsys failed"))

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "unsupported" {
		t.Fatalf("strategy/result = %q/%q, want none/unsupported", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
}

func TestPrepareTargetTrustedDumpsysEmptyOutputIsNotStopped(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeErrReply("list failed"))
	runner.add(wakeTestDumpKey, wakeCommandReply{output: ""})

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "unsupported" {
		t.Fatalf("strategy/result = %q/%q, want none/unsupported", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
}

func TestPrepareTargetTrustedDumpsysFailureSkipsPrivilegedWake(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeListReplyOK())
	runner.add(wakeTestDumpKey, wakeErrReply("dumpsys failed"))

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "none" || result != "unsupported" {
		t.Fatalf("strategy/result = %q/%q, want none/unsupported", strategy, result)
	}
	wakeAssertCalls(t, runner, wakeTestListKey, wakeTestDumpKey)
}

func TestPrepareTargetTrustedUsesDumpsysUIDWhenListUnavailable(t *testing.T) {
	runner := newWakeFakeRunner(t)
	runner.add(wakeTestListKey, wakeErrReply("list failed"))
	runner.add(wakeTestDumpKey, wakeDumpReplyOK())
	runner.add(wakeTestFrozenKey, wakeCommandReply{output: "false\n"})
	runner.add(wakeTestTempKey, wakeCommandReply{})
	process := &wakeFakeProcess{running: true, known: true}

	strategy, result, err := prepareTargetWithEnv(context.Background(), wakeTestPkg, true, wakeFakeEnv(runner, process))
	if err != nil {
		t.Fatalf("prepareTarget error: %v", err)
	}
	if strategy != "temporary" || result != "awake" {
		t.Fatalf("strategy/result = %q/%q, want temporary/awake", strategy, result)
	}
	if process.lastUID != wakeTestUID {
		t.Fatalf("process uid = %d, want %d", process.lastUID, wakeTestUID)
	}
}

func TestPrepareTargetRejectsInvalidPackageWithoutCommands(t *testing.T) {
	for _, pkg := range []string{"", "com.example;rm -rf /", "com.example app", "nodot"} {
		runner := newWakeFakeRunner(t)
		strategy, result, err := prepareTargetWithEnv(context.Background(), pkg, true, wakeFakeEnv(runner, &wakeFakeProcess{}))
		if err != nil {
			t.Fatalf("pkg=%q error: %v", pkg, err)
		}
		if strategy != "none" || result != "invalid" {
			t.Fatalf("pkg=%q strategy/result = %q/%q, want none/invalid", pkg, strategy, result)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("pkg=%q ran commands: %v", pkg, runner.calls)
		}
	}
}

func TestParseWakePackageUIDList(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		pkg      string
		wantUID  int
		wantFind bool
		wantUIDK bool
	}{
		{
			name:     "exact package",
			output:   "package:com.zclaudia.ompmobile uid:10190\n",
			pkg:      wakeTestPkg,
			wantUID:  10190,
			wantFind: true,
			wantUIDK: true,
		},
		{
			name:     "ignores substring packages",
			output:   "package:com.zclaudia.ompmobile.dev uid:10191\npackage:com.zclaudia.ompmobile uid:10190\n",
			pkg:      wakeTestPkg,
			wantUID:  10190,
			wantFind: true,
			wantUIDK: true,
		},
		{
			name:     "missing exact package",
			output:   "package:com.zclaudia.ompmobile.dev uid:10191\n",
			pkg:      wakeTestPkg,
			wantFind: false,
		},
		{
			name:     "found without uid",
			output:   "package:com.zclaudia.ompmobile\n",
			pkg:      wakeTestPkg,
			wantFind: true,
		},
		{
			name:     "bad uid",
			output:   "package:com.zclaudia.ompmobile uid:notanumber\n",
			pkg:      wakeTestPkg,
			wantFind: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			uid, found, uidKnown := parseWakePackageUIDList(tc.output, tc.pkg)
			if uid != tc.wantUID || found != tc.wantFind || uidKnown != tc.wantUIDK {
				t.Fatalf("got uid=%d found=%v uidKnown=%v, want %d/%v/%v", uid, found, uidKnown, tc.wantUID, tc.wantFind, tc.wantUIDK)
			}
		})
	}
}

func TestParseWakePackageDump(t *testing.T) {
	normalUser0 := "ceDataInode=123 installed=true hidden=false suspended=false stopped=false notLaunched=false enabled=0 instant=false virtual=false"
	tests := []struct {
		name       string
		output     string
		wantFound  bool
		wantUID    int
		wantUIDK   bool
		wantShared bool
		wantSystem bool
		wantInst   bool
		wantInstK  bool
		wantStop   bool
		wantDis    bool
	}{
		{
			name:      "normal",
			output:    wakeDumpReplyOK().output,
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  true,
			wantInstK: true,
		},
		{
			name: "shared user",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=SharedUserSetting{abc android.uid.shared}
    pkgFlags=[ HAS_CODE ]
    User 0: %s
`, wakeTestPkg, normalUser0),
			wantFound:  true,
			wantUID:    wakeTestUID,
			wantUIDK:   true,
			wantShared: true,
			wantInst:   true,
			wantInstK:  true,
		},
		{
			name: "system flag",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=null
    pkgFlags=[ SYSTEM HAS_CODE ALLOW_BACKUP ]
    User 0: %s
`, wakeTestPkg, normalUser0),
			wantFound:  true,
			wantUID:    wakeTestUID,
			wantUIDK:   true,
			wantSystem: true,
			wantInst:   true,
			wantInstK:  true,
		},
		{
			name: "system flag in flags line",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    flags=[ SYSTEM HAS_CODE ALLOW_BACKUP ]
    User 0: %s
`, wakeTestPkg, normalUser0),
			wantFound:  true,
			wantUID:    wakeTestUID,
			wantUIDK:   true,
			wantSystem: true,
			wantInst:   true,
			wantInstK:  true,
		},
		{
			name: "wrapped user 0 stopped on continuation",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=null
    User 0: ceDataInode=123 installed=true hidden=false suspended=false
            distractionFlags=0 stopped=true notLaunched=false enabled=0
            instant=false virtual=false
      runtime permissions:
        android.permission.CAMERA: granted=false, flags=[ USER_SET ]
`, wakeTestPkg),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  true,
			wantInstK: true,
			wantStop:  true,
		},
		{
			name: "appId fallback",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    appId=10190
    sharedUser=null
    User 0: %s
`, wakeTestPkg, normalUser0),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  true,
			wantInstK: true,
		},
		{
			name: "stopped",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=null
    User 0: ceDataInode=123 installed=true hidden=false suspended=false stopped=true notLaunched=false enabled=0 instant=false virtual=false
`, wakeTestPkg),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  true,
			wantInstK: true,
			wantStop:  true,
		},
		{
			name: "disabled user",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=null
    User 0: ceDataInode=123 installed=true hidden=false suspended=false stopped=false notLaunched=false enabled=3 instant=false virtual=false
`, wakeTestPkg),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  true,
			wantInstK: true,
			wantDis:   true,
		},
		{
			name: "installed false",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=null
    User 0: ceDataInode=0 installed=false hidden=false suspended=false stopped=true notLaunched=false enabled=0 instant=false virtual=false
`, wakeTestPkg),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  false,
			wantInstK: true,
			wantStop:  true,
		},
		{
			name: "other package only",
			output: fmt.Sprintf(`Packages:
  Package [%s.dev] (abc):
    userId=10191
    sharedUser=null
    User 0: %s
`, wakeTestPkg, normalUser0),
			wantFound: false,
		},
		{
			name: "target after other package",
			output: fmt.Sprintf(`Packages:
  Package [com.other] (abc):
    userId=10191
    User 0: %s
  Package [%s] (def):
    userId=10190
    sharedUser=null
    pkgFlags=[ HAS_CODE ]
    User 0: %s
  Package [com.other2] (ghi):
    userId=10192
`, normalUser0, wakeTestPkg, normalUser0),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
			wantInst:  true,
			wantInstK: true,
		},
		{
			name: "no user 0 block",
			output: fmt.Sprintf(`Packages:
  Package [%s] (abc):
    userId=10190
    sharedUser=null
`, wakeTestPkg),
			wantFound: true,
			wantUID:   wakeTestUID,
			wantUIDK:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseWakePackageDump(tc.output, wakeTestPkg)
			if got.found != tc.wantFound || got.uid != tc.wantUID || got.uidKnown != tc.wantUIDK ||
				got.shared != tc.wantShared || got.system != tc.wantSystem ||
				got.installed != tc.wantInst || got.installedKnown != tc.wantInstK ||
				got.stopped != tc.wantStop || got.disabled != tc.wantDis {
				t.Fatalf("got %+v, want found=%v uid=%d uidKnown=%v shared=%v system=%v installed=%v installedKnown=%v stopped=%v disabled=%v",
					got, tc.wantFound, tc.wantUID, tc.wantUIDK, tc.wantShared, tc.wantSystem, tc.wantInst, tc.wantInstK, tc.wantStop, tc.wantDis)
			}
		})
	}
}

func TestParseWakeFrozenState(t *testing.T) {
	tests := []struct {
		output     string
		wantFrozen bool
		wantKnown  bool
	}{
		{output: "true\n", wantFrozen: true, wantKnown: true},
		{output: "false\n", wantFrozen: false, wantKnown: true},
		{output: "frozen=true\n", wantFrozen: true, wantKnown: true},
		{output: "frozen=false\n", wantFrozen: false, wantKnown: true},
		{output: "frozen=>false\n", wantFrozen: false, wantKnown: true},
		{output: "isfrozen: true", wantFrozen: true, wantKnown: true},
		{output: "Frozen state: false", wantFrozen: false, wantKnown: true},
		{output: "not frozen", wantFrozen: false, wantKnown: true},
		{output: "unfrozen", wantFrozen: false, wantKnown: true},
		{output: "1", wantFrozen: true, wantKnown: true},
		{output: "0", wantFrozen: false, wantKnown: true},
		{output: "unexpected output", wantFrozen: false, wantKnown: false},
		{output: "", wantFrozen: false, wantKnown: false},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%q", tc.output), func(t *testing.T) {
			frozen, known := parseWakeFrozenState(tc.output)
			if frozen != tc.wantFrozen || known != tc.wantKnown {
				t.Fatalf("got frozen=%v known=%v, want %v/%v", frozen, known, tc.wantFrozen, tc.wantKnown)
			}
		})
	}
}

func TestWakeSafeUID(t *testing.T) {
	tests := []struct {
		uid  int
		want bool
	}{
		{uid: 0, want: false},
		{uid: 1000, want: false},
		{uid: 9999, want: false},
		{uid: 10000, want: true},
		{uid: 10190, want: true},
		{uid: 19999, want: true},
		{uid: 20000, want: false},
		{uid: 90000, want: false},
	}
	for _, tc := range tests {
		if got := wakeSafeUID(tc.uid); got != tc.want {
			t.Fatalf("wakeSafeUID(%d) = %v, want %v", tc.uid, got, tc.want)
		}
	}
}

func TestExecWakeCommandIsBoundedByContext(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := execWakeCommand(ctx, "sleep", "5"); err == nil {
		t.Fatal("expected command to fail after context deadline")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("execWakeCommand took %v, expected bounded execution", elapsed)
	}
}

func TestWakeBoundedBuffer(t *testing.T) {
	buf := &wakeBoundedBuffer{limit: 4}
	n, err := buf.Write([]byte("abcdef"))
	if err != nil || n != 6 {
		t.Fatalf("Write = (%d, %v), want (6, nil)", n, err)
	}
	if got := buf.String(); got != "abcd" {
		t.Fatalf("buffer = %q, want abcd", got)
	}
}
