package actions

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// exitError stands for *exec.ExitError, which cannot be built outside os/exec: the executor only
// needs its ExitCode.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitError) ExitCode() int { return int(e) }

type reply struct {
	out string
	err error
}

type call struct {
	name    string
	args    []string
	timeout time.Duration
}

// scriptedRunner answers each command with the next reply, in order, and records what ran.
type scriptedRunner struct {
	replies []reply
	calls   []call
}

func (s *scriptedRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	deadline, _ := ctx.Deadline()
	s.calls = append(s.calls, call{name: name, args: args, timeout: time.Until(deadline).Round(time.Minute)})
	if len(s.calls) > len(s.replies) {
		return nil, errors.New("no reply scripted")
	}
	r := s.replies[len(s.calls)-1]
	return []byte(r.out), r.err
}

func (s *scriptedRunner) commands() []string {
	var commands []string
	for _, c := range s.calls {
		commands = append(commands, c.args[len(c.args)-1])
	}
	return commands
}

const (
	fetchFailure = "Err:1 http://archive.ubuntu.com/ubuntu jammy-updates/main amd64 libssl3 3.0.2-0ubuntu1.15\n" +
		"  404  Not Found [IP: 185.125.190.36 80]\n" +
		"E: Failed to fetch http://archive.ubuntu.com/ubuntu/pool/main/o/openssl/libssl3_3.0.2-0ubuntu1.15_amd64.deb  404  Not Found\n" +
		"E: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?\n"
	refreshIncomplete = "Hit:1 http://archive.ubuntu.com/ubuntu jammy InRelease\n" +
		"W: Failed to fetch http://archive.ubuntu.com/ubuntu/dists/jammy-updates/InRelease  Temporary failure resolving 'archive.ubuntu.com'\n" +
		"W: Some index files failed to download. They have been ignored, or old ones used instead.\n"
)

func TestAllUpdatesRefreshesAndRetriesOnceAfterFailedDownload(t *testing.T) {
	r := &scriptedRunner{replies: []reply{
		{out: fetchFailure, err: exitError(100)},
		{out: "Reading package lists... Done\n"},
		{out: "3 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n"},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "succeeded" || result.ExitCode != 0 || result.Error != "" {
		t.Fatalf("result=%+v", result)
	}
	if got := r.commands(); !reflect.DeepEqual(got, []string{"upgrade", "update", "upgrade"}) {
		t.Fatalf("commands=%v", got)
	}
	if !reflect.DeepEqual(r.calls[1].args, []string{"LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "apt-get", "update"}) {
		t.Fatalf("refresh=%#v", r.calls[1].args)
	}
	if r.calls[0].timeout != 30*time.Minute || r.calls[1].timeout != 10*time.Minute || r.calls[2].timeout != 30*time.Minute {
		t.Fatalf("timeouts=%v %v %v", r.calls[0].timeout, r.calls[1].timeout, r.calls[2].timeout)
	}
	if !strings.Contains(result.Output, "Unable to fetch some archives") || !strings.HasSuffix(result.Output, "0 not upgraded.\n") {
		t.Fatalf("output must keep every attempt: %q", result.Output)
	}
}

func TestAllUpdatesReportsTheRetryWhenBothAttemptsFail(t *testing.T) {
	r := &scriptedRunner{replies: []reply{
		{out: fetchFailure, err: exitError(100)},
		{out: "Reading package lists... Done\n"},
		{out: "E: Sub-process /usr/bin/dpkg returned an error code (1)\n", err: exitError(100)},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "failed" || result.ExitCode != 100 || len(r.calls) != 3 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
	if !strings.Contains(result.Error, "failed again after refreshing") || !strings.Contains(result.Error, "dpkg returned an error code (1)") {
		t.Fatalf("reason=%q", result.Error)
	}
}

func TestAllUpdatesStopsWhenTheRefreshFails(t *testing.T) {
	r := &scriptedRunner{replies: []reply{
		{out: fetchFailure, err: exitError(100)},
		{out: "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 812 (apt-get)\n", err: exitError(100)},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "failed" || result.ExitCode != 100 {
		t.Fatalf("result=%+v", result)
	}
	if got := r.commands(); !reflect.DeepEqual(got, []string{"upgrade", "update"}) {
		t.Fatalf("the upgrade must not be retried: commands=%v", got)
	}
	if !strings.Contains(result.Error, "could not download some packages") ||
		!strings.Contains(result.Error, "refreshing the package lists (apt-get update) failed") ||
		!strings.Contains(result.Error, "Could not get lock") {
		t.Fatalf("reason=%q", result.Error)
	}
}

// apt-get update exits with 0 even when some index files were not downloaded: that refresh did
// not do its job, and retrying the upgrade on those lists would fail the same way.
func TestAllUpdatesStopsWhenTheRefreshIsIncomplete(t *testing.T) {
	r := &scriptedRunner{replies: []reply{
		{out: fetchFailure, err: exitError(100)},
		{out: refreshIncomplete},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "failed" || result.ExitCode != 100 {
		t.Fatalf("result=%+v", result)
	}
	if got := r.commands(); !reflect.DeepEqual(got, []string{"upgrade", "update"}) {
		t.Fatalf("the upgrade must not be retried: commands=%v", got)
	}
	if !strings.Contains(result.Error, "was incomplete") || !strings.Contains(result.Error, "Some index files failed to download") {
		t.Fatalf("reason=%q", result.Error)
	}
}

func TestAllUpdatesReportsARefreshThatTimesOut(t *testing.T) {
	r := &scriptedRunner{replies: []reply{
		{out: fetchFailure, err: exitError(100)},
		{out: "Ign:1 http://archive.ubuntu.com/ubuntu jammy InRelease\n", err: context.DeadlineExceeded},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "failed" || result.ExitCode != -1 || len(r.calls) != 2 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
	if !strings.Contains(result.Error, "timed out after 10m0s") {
		t.Fatalf("reason=%q", result.Error)
	}
}

func TestAllUpdatesNeverRefreshesWithoutTheDownloadPhrases(t *testing.T) {
	r := &scriptedRunner{replies: []reply{
		{out: "E: dpkg was interrupted, you must manually run 'dpkg --configure -a' to correct the problem.\n", err: exitError(100)},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "failed" || result.ExitCode != 100 || len(r.calls) != 1 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
	if !strings.HasPrefix(result.Error, "apt-get upgrade failed (exit code 100):\n") || !strings.Contains(result.Error, "dpkg --configure -a") {
		t.Fatalf("reason=%q", result.Error)
	}
}

func TestAllUpdatesNeverRefreshesOnAnotherExitCode(t *testing.T) {
	for _, err := range []error{exitError(1), context.DeadlineExceeded, errors.New("fork/exec /usr/bin/env: no such file or directory")} {
		r := &scriptedRunner{replies: []reply{{out: fetchFailure, err: err}}}
		result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

		if result.Status != "failed" || len(r.calls) != 1 {
			t.Fatalf("err=%v result=%+v calls=%d", err, result, len(r.calls))
		}
		if !strings.Contains(result.Error, "Unable to fetch some archives") {
			t.Fatalf("err=%v reason=%q", err, result.Error)
		}
	}
}

// The phrases are looked for in the whole output, not in what is left after the cap: apt prints
// them at the end, after a long list of packages.
func TestAllUpdatesFindsTheDownloadPhrasesPastTheOutputCap(t *testing.T) {
	long := strings.Repeat("Get:1 http://archive.ubuntu.com/ubuntu jammy-updates/main amd64 pkg 1.0 [1 kB]\n", maxOutput/40) + fetchFailure
	r := &scriptedRunner{replies: []reply{
		{out: long, err: exitError(100)},
		{out: "Reading package lists... Done\n"},
		{out: "1 upgraded\n"},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if result.Status != "succeeded" || len(r.calls) != 3 {
		t.Fatalf("result status=%s calls=%d", result.Status, len(r.calls))
	}
}

// The output sent to the server keeps its end, where apt writes the errors, and the reason holds
// at most maxReason bytes of them starting on a whole line.
func TestAllUpdatesCapKeepsTheEndOfTheOutput(t *testing.T) {
	long := strings.Repeat("Setting up pkg (1.0) ... è\n", maxOutput/10) + "E: Sub-process /usr/bin/dpkg returned an error code (1)\n"
	r := &scriptedRunner{replies: []reply{{out: long, err: exitError(100)}}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_all_updates"})

	if len(result.Output) > maxOutput || !utf8.ValidString(result.Output) || !strings.HasSuffix(result.Output, "error code (1)\n") {
		t.Fatalf("output len=%d tail=%q", len(result.Output), result.Output[len(result.Output)-60:])
	}
	header := "apt-get upgrade failed (exit code 100):\n"
	lines := strings.TrimPrefix(result.Error, header)
	if lines == result.Error || len(lines) > maxReason || !strings.HasPrefix(lines, "Setting up pkg") || !strings.HasSuffix(lines, "error code (1)") {
		t.Fatalf("reason len=%d: %q", len(lines), result.Error)
	}
}

// A failed upgrade is not retried, and the reason stays the error of the command.
func TestSecurityUpdatesFailureIsUnchanged(t *testing.T) {
	r := &scriptedRunner{replies: []reply{{out: "Hit:1"}, {out: fetchFailure, err: exitError(100)}}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

	if result.Status != "failed" || result.ExitCode != 100 || result.Error != "exit status 100" || len(r.calls) != 2 || r.calls[1].name != "unattended-upgrade" {
		t.Fatalf("result=%+v calls=%+v", result, r.calls)
	}
}

const lockTaken = "2026-12-29 00:25:59,290 ERROR Lock file is already taken, exiting\n"

func withoutLockWait(t *testing.T) {
	t.Helper()
	previous := lockRetryWait
	lockRetryWait = 0
	t.Cleanup(func() { lockRetryWait = previous })
}

// Ubuntu's own apt timers can hold the lock for a few seconds in the night window (CYAG-33).
func TestSecurityUpdatesRetryWhileAptIsBusy(t *testing.T) {
	withoutLockWait(t)
	r := &scriptedRunner{replies: []reply{
		{out: "Hit:1"},
		{out: lockTaken, err: exitError(1)},
		{out: "Lock could not be acquired (another package manager running?)\n", err: exitError(1)},
		{out: "All upgrades installed"},
	}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

	if result.Status != "succeeded" || result.Output != "All upgrades installed" || len(r.calls) != 4 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
}

func TestSecurityUpdatesSayAptWasBusyWhenItNeverFrees(t *testing.T) {
	withoutLockWait(t)
	r := &scriptedRunner{replies: []reply{{out: "Hit:1"}}}
	for range lockRetries + 1 {
		r.replies = append(r.replies, reply{out: lockTaken, err: exitError(1)})
	}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

	if result.Status != "failed" || result.ExitCode != 1 || !strings.Contains(result.Error, "apt is in use by another program") || len(r.calls) != lockRetries+2 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
}

func TestSecurityUpdatesDoNotRetryOtherFailures(t *testing.T) {
	withoutLockWait(t)
	r := &scriptedRunner{replies: []reply{{out: "Hit:1"}, {out: "dpkg was interrupted", err: exitError(1)}}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

	if result.Status != "failed" || result.Error != "exit status 1" || len(r.calls) != 2 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
}

const listsLocked = "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 812 (apt-get)\n"

// With yesterday's lists unattended-upgrade finds nothing and still succeeds (CYAG-35).
func TestSecurityUpdatesRefreshThePackageListsFirst(t *testing.T) {
	r := &scriptedRunner{replies: []reply{{out: "Hit:1"}, {out: "All upgrades installed"}}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

	if result.Status != "succeeded" || result.Output != "All upgrades installed" || len(r.calls) != 2 {
		t.Fatalf("result=%+v calls=%+v", result, r.calls)
	}
	if r.calls[0].name != "env" || !reflect.DeepEqual(r.calls[0].args, []string{"LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "apt-get", "update"}) || r.calls[1].name != "unattended-upgrade" {
		t.Fatalf("calls=%+v", r.calls)
	}
}

func TestSecurityUpdatesWaitForTheListsLock(t *testing.T) {
	withoutLockWait(t)
	r := &scriptedRunner{replies: []reply{{out: listsLocked, err: exitError(100)}, {out: "Hit:1"}, {out: "All upgrades installed"}}}
	result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

	if result.Status != "succeeded" || result.Output != "All upgrades installed" || len(r.calls) != 3 {
		t.Fatalf("result=%+v calls=%d", result, len(r.calls))
	}
}

func TestSecurityUpdatesInstallWithTheOldListsWhenTheRefreshFails(t *testing.T) {
	for name, refresh := range map[string]reply{
		"failed":     {out: "E: The repository is not signed.\n", err: exitError(100)},
		"incomplete": {out: refreshIncomplete},
	} {
		t.Run(name, func(t *testing.T) {
			r := &scriptedRunner{replies: []reply{refresh, {out: "All upgrades installed"}}}
			result := NewExecutorWithRunner(r).Execute(Action{Kind: "apply_security_updates"})

			if result.Status != "succeeded" || len(r.calls) != 2 || !strings.HasPrefix(result.Output, "Package lists not refreshed") || !strings.HasSuffix(result.Output, "All upgrades installed") {
				t.Fatalf("result=%+v calls=%d", result, len(r.calls))
			}
		})
	}
}
