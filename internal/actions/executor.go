package actions

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

const maxOutput = 20_000

// maxReason caps the tail of the command output appended to the failure reason of
// apply_all_updates: the reason is what the panel shows first, and apt prints its errors last.
const maxReason = 2_000

const (
	upgradeTimeout = 30 * time.Minute
	refreshTimeout = 10 * time.Minute
)

// aptExitFailure is the exit code apt-get uses for every error, a failed download included.
const aptExitFailure = 100

// fetchFailures are the messages apt-get upgrade prints when a package could not be downloaded,
// typically because the package lists point to versions the mirror no longer has. The commands run
// with LC_ALL=C, so these phrases do not change with the language of the server.
var fetchFailures = []string{"Failed to fetch", "Unable to fetch some archives"}

// refreshFailures are the messages apt-get update prints when some index files were not downloaded.
// It still exits with 0 in that case ("They have been ignored, or old ones used instead"), so the
// exit code alone does not say whether the package lists were really refreshed.
var refreshFailures = []string{"Failed to fetch", "Some index files failed to download"}

// lockFailures are the messages unattended-upgrade prints when another program holds the apt lock,
// usually Ubuntu's own apt timers, which hold it for seconds or a few minutes.
var lockFailures = []string{"Lock file is already taken", "Lock could not be acquired"}

// listsLockFailures is what apt-get update prints when another program is refreshing the package lists.
var listsLockFailures = []string{"Could not get lock"}

// lockRetries and lockRetryWait give the other program about ten minutes to finish. The wait is a
// variable so the tests do not sleep.
const lockRetries = 20

var lockRetryWait = 30 * time.Second

// aptEnv runs apt in a fixed English locale and without interactive prompts: Runner has no
// environment variables, so the commands go through `env`.
var aptEnv = []string{"LC_ALL=C", "DEBIAN_FRONTEND=noninteractive"}

var (
	upgradeArgs = append(append([]string{}, aptEnv...), "apt-get", "-y", "-o", "Dpkg::Options::=--force-confold", "upgrade")
	refreshArgs = append(append([]string{}, aptEnv...), "apt-get", "update")
)

type Runner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}
type commandRunner struct{}

func (commandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type Executor struct{ runner Runner }

func NewExecutor() Executor                   { return Executor{runner: commandRunner{}} }
func NewExecutorWithRunner(r Runner) Executor { return Executor{runner: r} }

func (e Executor) Execute(action Action) Result {
	var name string
	var args []string
	var timeout time.Duration
	var note string
	switch action.Kind {
	case "apply_security_updates":
		note = e.refreshLists()
		name, args, timeout = "unattended-upgrade", []string{"--verbose"}, 30*time.Minute
	case "apply_all_updates":
		return e.applyAllUpdates()
	case "reboot":
		name, args, timeout = "systemctl", []string{"reboot"}, 30*time.Second
	default:
		return Result{Status: "failed", ExitCode: -1, Error: "unsupported action kind"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := e.runner.Run(ctx, name, args...)
	for retry := 0; retry < lockRetries && aptBusy(action.Kind, out, err) && ctx.Err() == nil; retry++ {
		time.Sleep(lockRetryWait)
		out, err = e.runner.Run(ctx, name, args...)
	}
	if aptBusy(action.Kind, out, err) {
		err = fmt.Errorf("apt is in use by another program, still busy after %d attempts: %w", lockRetries+1, err)
	}
	out = append([]byte(note), out...)
	if len(out) > maxOutput {
		out = out[:maxOutput]
	}
	if err != nil {
		return Result{Status: "failed", ExitCode: exitCode(err), Output: string(out), Error: err.Error()}
	}
	return Result{Status: "succeeded", ExitCode: 0, Output: string(out)}
}

// refreshLists runs apt-get update before the security updates: unattended-upgrade only reads the
// lists already on disk, so with yesterday's lists it finds nothing and still succeeds. A failed
// refresh does not stop the upgrade, which can still install what the old lists know: the returned
// note says so at the top of the output. It is empty when the lists were refreshed.
func (e Executor) refreshLists() string {
	p := e.run(refreshTimeout, refreshArgs)
	for retry := 0; retry < lockRetries && p.err != nil && containsAny(p.out, listsLockFailures); retry++ {
		time.Sleep(lockRetryWait)
		p = e.run(refreshTimeout, refreshArgs)
	}
	if p.err == nil && !containsAny(p.out, refreshFailures) {
		return ""
	}
	return "Package lists not refreshed, using the ones already on the server:\n" + lastLines(p.out, maxReason) + "\n---\n"
}

// applyAllUpdates upgrades ALL installed packages, not only the security origins: it is the only
// action that brings the `updates_available` counter down to zero (apt-check counts everything,
// while unattended-upgrade only touches -security).
//
// `upgrade` and not `dist-upgrade`: it upgrades what is already installed without installing or
// removing packages, so it does not pull in new kernels nor change the configuration.
// --force-confold keeps the configuration files already on the host instead of asking.
//
// No `apt-get update` first: it installs exactly what apt-check counted on the same cache, so the
// number shown on the page and the effect of the action match. The package lists are refreshed
// only when the upgrade fails because a package could not be downloaded (exit code 100 and one of
// fetchFailures), which is what stale lists produce; then the upgrade is retried once and its
// outcome is the outcome of the action. If the refresh fails or is incomplete, the upgrade is not
// retried: it would fail the same way. Every failure carries the tail of apt's output in Error,
// which is the text the panel shows.
func (e Executor) applyAllUpdates() Result {
	first := e.run(upgradeTimeout, upgradeArgs)
	if first.err == nil {
		return Result{Status: "succeeded", ExitCode: 0, Output: capTail(first.out)}
	}
	if !fetchFailed(first) {
		return first.failed(first.out, "apt-get upgrade failed")
	}

	refresh := e.run(refreshTimeout, refreshArgs)
	output := first.out + "\n--- apt-get update ---\n" + refresh.out
	if refresh.err != nil {
		return refresh.failed(output, "apt-get upgrade could not download some packages and refreshing the package lists (apt-get update) failed")
	}
	if containsAny(refresh.out, refreshFailures) {
		// apt-get update exited with 0, so there is no exit code of its own to report: the action
		// keeps the code of the failed download.
		return first.failedWithTail(output, refresh.out, "apt-get upgrade could not download some packages and refreshing the package lists (apt-get update) was incomplete: some index files failed to download")
	}

	second := e.run(upgradeTimeout, upgradeArgs)
	output += "\n--- apt-get upgrade (retry) ---\n" + second.out
	if second.err != nil {
		return second.failed(output, "apt-get upgrade failed again after refreshing the package lists")
	}
	return Result{Status: "succeeded", ExitCode: 0, Output: capTail(output)}
}

// run is one phase of apply_all_updates, each with its own timeout. The output is kept whole
// here, so the failure phrases are found even past maxOutput; it is capped only in the Result.
func (e Executor) run(timeout time.Duration, args []string) phase {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := e.runner.Run(ctx, "env", args...)
	p := phase{out: string(out), err: err}
	if err != nil {
		p.code = exitCode(err)
		p.timedOut = errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)
		p.timeout = timeout
	}
	return p
}

type phase struct {
	out      string
	err      error
	code     int
	timedOut bool
	timeout  time.Duration
}

func fetchFailed(p phase) bool {
	return !p.timedOut && p.code == aptExitFailure && containsAny(p.out, fetchFailures)
}

func (p phase) failed(output, what string) Result {
	return p.failedWithTail(output, p.out, what)
}

// failedWithTail reports the action as failed with this phase's exit code, the whole output
// (capped keeping the end) and a reason made of what happened, how the command ended and the
// last lines of the given text.
func (p phase) failedWithTail(output, tail, what string) Result {
	var ending string
	switch {
	case p.timedOut:
		ending = fmt.Sprintf("timed out after %s", p.timeout)
	case p.err != nil && p.code == -1:
		ending = "no exit code: " + p.err.Error()
	default:
		ending = fmt.Sprintf("exit code %d", p.code)
	}
	reason := what + " (" + ending + ")"
	if last := lastLines(tail, maxReason); last != "" {
		reason += ":\n" + last
	}
	return Result{Status: "failed", ExitCode: p.code, Output: capTail(output), Error: reason}
}

func aptBusy(kind string, out []byte, err error) bool {
	return kind == "apply_security_updates" && err != nil && containsAny(string(out), lockFailures)
}

func containsAny(text string, phrases []string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// capTail keeps the end of the output, where apt prints its errors.
func capTail(text string) string { return tail(text, maxOutput) }

// lastLines is the end of the text, at most limit bytes, starting on a whole line when possible.
func lastLines(text string, limit int) string {
	text = strings.TrimRight(text, "\n")
	if len(text) <= limit {
		return strings.TrimLeft(text, "\n")
	}
	cut := tail(text, limit)
	if i := strings.IndexByte(cut, '\n'); i >= 0 && i < len(cut)-1 {
		cut = cut[i+1:]
	}
	return cut
}

// tail is the last limit bytes of the text, never starting in the middle of a UTF-8 character.
func tail(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	start := len(text) - limit
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}

// exitCode is the exit code of the command, -1 when it has none (not started, killed by a signal
// or by the timeout).
func exitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	return -1
}

func (e Executor) String() string { return fmt.Sprintf("Executor(%T)", e.runner) }
