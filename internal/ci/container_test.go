package ci

// CYAG-30 — the container image: base images pinned by digest, the agent running unprivileged
// after an entrypoint that hands it the data folder and the engine socket, and compose examples
// that reach the engine only through a read-only proxy. Shared: the public copy builds the same
// image and ships the same examples.

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var digestPinned = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$`)

// baseImages returns the images the Dockerfile starts from — every FROM that does not name an
// earlier stage — with their line numbers.
func baseImages(dockerfile string) map[int]string {
	out := map[int]string{}
	stages := map[string]bool{}
	for i, line := range strings.Split(dockerfile, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		args := fields[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			args = args[1:] // --platform=…
		}
		if len(args) == 0 {
			continue
		}
		image := args[0]
		if !stages[strings.ToLower(image)] {
			out[i+1] = image
		}
		if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
			stages[strings.ToLower(args[2])] = true
		}
	}
	return out
}

// The parser is the weak point: a form it does not read is not red, it is invisible.
func TestBaseImageParsingSeesEveryForm(t *testing.T) {
	sample := "FROM golang:1.26-alpine AS build\n" +
		"from --platform=linux/amd64 alpine:3.22\n" +
		"FROM build AS again\n" +
		"FROM scratch@sha256:" + strings.Repeat("a", 64) + "\n"
	got := baseImages(sample)
	expected := map[int]string{1: "golang:1.26-alpine", 2: "alpine:3.22", 4: "scratch@sha256:" + strings.Repeat("a", 64)}
	if len(got) != len(expected) {
		t.Fatalf("parsed %v, expected %v", got, expected)
	}
	for line, image := range expected {
		if got[line] != image {
			t.Errorf("line %d: parsed %q, expected %q", line, got[line], image)
		}
	}
	// A name alone and a digest without the tag it came from are both refused.
	for _, image := range []string{"golang:1.26-alpine", "alpine@sha256:" + strings.Repeat("a", 64), "alpine:3.22@sha256:short"} {
		if digestPinned.MatchString(image) {
			t.Errorf("%q passes as pinned", image)
		}
	}
}

// AC-3: every base image is pinned by digest, next to the tag Dependabot follows to propose updates.
func TestEveryBaseImageIsPinnedByDigest(t *testing.T) {
	images := baseImages(string(readFile(t, "Dockerfile")))
	if len(images) < 2 {
		t.Fatalf("found %d base images in the Dockerfile, expected the build one and the final one: %v", len(images), images)
	}
	for line, image := range images {
		if !digestPinned.MatchString(image) {
			t.Errorf("Dockerfile:%d starts from %q: a name can be moved to other content, pin it as name:tag@sha256:<digest>", line, image)
		}
	}

	watched := dependabotDirectories(t, readFile(t, ".github", "dependabot.yml"))
	if !watched["docker"]["/"] {
		t.Error("no Dependabot docker updates for the Dockerfile: the pinned digests would never move")
	}
	if !watched["docker-compose"]["/examples"] {
		t.Error("no Dependabot docker-compose updates for examples/: the pinned proxy would never move")
	}
}

// dependabotDirectories returns, per ecosystem, the folders a dependabot.yml watches, whether
// written as `directory` or as `directories`.
func dependabotDirectories(t *testing.T, data []byte) map[string]map[string]bool {
	t.Helper()
	var dependabot struct {
		Updates []struct {
			Ecosystem   string   `yaml:"package-ecosystem"`
			Directory   string   `yaml:"directory"`
			Directories []string `yaml:"directories"`
		} `yaml:"updates"`
	}
	if err := yaml.Unmarshal(data, &dependabot); err != nil {
		t.Fatalf("dependabot.yml: %v", err)
	}
	out := map[string]map[string]bool{}
	for _, u := range dependabot.Updates {
		if out[u.Ecosystem] == nil {
			out[u.Ecosystem] = map[string]bool{}
		}
		for _, dir := range append(u.Directories, u.Directory) {
			if dir != "" {
				out[u.Ecosystem][dir] = true
			}
		}
	}
	return out
}

// AC-4/AC-5, the parts readable in the Dockerfile: a dedicated user, the data folder declared and
// owned by it, and an entrypoint that is the only way in — health check included.
func TestTheImageRunsTheAgentThroughTheEntrypoint(t *testing.T) {
	dockerfile := string(readFile(t, "Dockerfile"))
	for _, expected := range []string{
		"adduser -S -D -H -u 10001 -G closeyourit",
		"chown closeyourit:closeyourit /var/lib/closeyourit-agent",
		"ENV CYI_AGENT_DATA_DIR=/var/lib/closeyourit-agent",
		"VOLUME /var/lib/closeyourit-agent",
		"COPY script/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh",
		`ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]`,
		`CMD ["/usr/local/bin/docker-entrypoint.sh", "health"]`,
		"su-exec",
	} {
		if !strings.Contains(dockerfile, expected) {
			t.Errorf("the Dockerfile lacks %q", expected)
		}
	}
	if regexp.MustCompile(`(?m)^USER\s+(root|0)\b`).MatchString(dockerfile) {
		t.Error("the Dockerfile switches back to root")
	}
}

type entrypointRun struct {
	exitCode int
	output   string
	calls    string
}

// The variables the entrypoint reads: the test environment starts with none of them set, as the
// agent reads a set but empty one differently from an unset one.
var entrypointVariables = []string{
	"CYI_AGENT_DATA_DIR", "BESZEL_AGENT_DATA_DIR", "DATA_DIR",
	"CYI_AGENT_DOCKER_HOST", "BESZEL_AGENT_DOCKER_HOST", "DOCKER_HOST",
}

// runEntrypoint runs script/docker-entrypoint.sh with stand-ins for the commands that need root or
// an Alpine image (id, su-exec, find, chown, addgroup), each logging its arguments. stat answers
// FAKE_SOCKET_GID when it is set: a socket owned by group 0 cannot be created without root.
func runEntrypoint(t *testing.T, uid string, env []string, args ...string) entrypointRun {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls.log")
	logged := "#!/bin/sh\nprintf '%s %s\\n' \"$(basename \"$0\")\" \"$*\" >> \"$CALLS_LOG\"\n"
	realStat, err := exec.LookPath("stat")
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(bin, "id"), "#!/bin/sh\ncase \"$1\" in -u) echo \"$FAKE_UID\" ;; -nG) echo closeyourit ;; esac\n")
	writeExecutable(t, filepath.Join(bin, "su-exec"), logged)
	writeExecutable(t, filepath.Join(bin, "chown"), logged)
	writeExecutable(t, filepath.Join(bin, "addgroup"), logged)
	writeExecutable(t, filepath.Join(bin, "find"), logged+"exit \"${FAKE_FIND_EXIT:-0}\"\n")
	writeExecutable(t, filepath.Join(bin, "stat"), "#!/bin/sh\n[ -n \"${FAKE_SOCKET_GID:-}\" ] && { echo \"$FAKE_SOCKET_GID\"; exit 0; }\nexec "+realStat+" \"$@\"\n")

	cmd := exec.Command(filepath.Join(repoRoot(t), "script", "docker-entrypoint.sh"), args...)
	for _, v := range os.Environ() {
		if !slices.Contains(entrypointVariables, strings.SplitN(v, "=", 2)[0]) {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, pathWith(bin), "CALLS_LOG="+log, "FAKE_UID="+uid)
	cmd.Env = append(cmd.Env, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("running the entrypoint: %v", err)
	}
	calls, _ := os.ReadFile(log)
	return entrypointRun{code, out.String(), string(calls)}
}

// AC-4/AC-5: started as root, the entrypoint hands the data folder (a volume written by the old
// image belongs to root) and the engine socket to the agent user, then runs the agent through
// su-exec — never as root.
func TestEntrypointHandsOverDataAndSocketThenDropsRoot(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	// A short path: unix socket names are limited to about 100 bytes.
	sockDir, err := os.MkdirTemp("", "cyag30")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("creating a socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	run := runEntrypoint(t, "0", []string{"CYI_AGENT_DATA_DIR=" + data, "DOCKER_HOST=unix://" + socket})
	if run.exitCode != 0 {
		t.Fatalf("exit %d:\n%s", run.exitCode, run.output)
	}
	if _, err := os.Stat(data); err != nil {
		t.Errorf("the data folder was not created: %v", err)
	}
	for _, expected := range []string{
		"find " + data + " -xdev ! -user closeyourit -exec chown -h closeyourit:closeyourit {} +",
		"addgroup closeyourit ",
		"su-exec closeyourit /usr/local/bin/closeyourit-agent",
	} {
		if !strings.Contains(run.calls, expected) {
			t.Errorf("the entrypoint did not run %q; calls:\n%s", expected, run.calls)
		}
	}
	lines := strings.Split(strings.TrimSpace(run.calls), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "su-exec closeyourit ") {
		t.Errorf("the agent is not started last through su-exec; calls:\n%s", run.calls)
	}
}

// A folder it cannot hand over (read-only or root-squashed mount) stops the container with the
// reason: the agent never starts on a folder it cannot write (R-1).
func TestEntrypointStopsWhenTheDataFolderCannotBeHandedOver(t *testing.T) {
	data := t.TempDir()
	run := runEntrypoint(t, "0", []string{"CYI_AGENT_DATA_DIR=" + data, "FAKE_FIND_EXIT=1"})
	if run.exitCode == 0 {
		t.Fatalf("the entrypoint went on without handing over %s:\n%s", data, run.calls)
	}
	if !strings.Contains(run.output, "cannot hand "+data+" to closeyourit") {
		t.Errorf("the reason is not printed:\n%s", run.output)
	}
	if strings.Contains(run.calls, "su-exec") {
		t.Errorf("the agent was started anyway:\n%s", run.calls)
	}
}

// The data folder is written by the agent: whatever it holds must not make root change a file
// outside it. Links are handed over themselves (chown -h), the walk does not leave the folder's
// filesystem (-xdev), and a data folder that is itself a link is refused before root touches it.
func TestEntrypointNeverFollowsLinksOutOfTheDataFolder(t *testing.T) {
	script := string(readFile(t, "script", "docker-entrypoint.sh"))
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "chown") && !strings.HasPrefix(strings.TrimSpace(line), "#") &&
			!strings.Contains(line, "fail ") && !strings.Contains(line, "chown -h ") {
			t.Errorf("a chown without -h follows the links the agent can plant: %q", strings.TrimSpace(line))
		}
	}

	target := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(target, []byte("root:x:0:0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(filepath.Dir(target), link); err != nil {
		t.Fatal(err)
	}
	run := runEntrypoint(t, "0", []string{"CYI_AGENT_DATA_DIR=" + link})
	if run.exitCode == 0 || !strings.Contains(run.output, link+" is a symbolic link") {
		t.Fatalf("a data folder that is a link was accepted (exit %d):\n%s", run.exitCode, run.output)
	}
	if run.calls != "" {
		t.Errorf("root acted on the link target anyway:\n%s", run.calls)
	}
}

// The entrypoint prepares the folder the agent will use: the first variable set wins, even when
// empty (utils.GetEnv), and an empty one means the default folder, as in agent.GetDataDir.
func TestEntrypointResolvesTheVariablesLikeTheAgent(t *testing.T) {
	for name, empty := range map[string]bool{
		"empty CYI_ name hides the legacy one":   true,
		"legacy name when the CYI_ one is unset": false,
	} {
		t.Run(name, func(t *testing.T) {
			legacy := filepath.Join(t.TempDir(), "legacy")
			env := []string{"BESZEL_AGENT_DATA_DIR=" + legacy}
			prepared := legacy
			if empty {
				env = append(env, "CYI_AGENT_DATA_DIR=")
				prepared = "/var/lib/closeyourit-agent"
			}
			// Run without root, the default folder cannot be created: the error names it, which is
			// enough to know which folder was chosen. Run as root, find is called on it.
			run := runEntrypoint(t, "0", env)
			if !strings.Contains(run.calls, "find "+prepared+" ") && !strings.Contains(run.output, "cannot create the data folder "+prepared) {
				t.Errorf("the entrypoint did not prepare %s, the folder the agent uses:\n%s\n%s", prepared, run.output, run.calls)
			}
			if prepared != legacy {
				if _, err := os.Stat(legacy); err == nil {
					t.Errorf("the entrypoint prepared %s, which the agent does not use", legacy)
				}
			}
		})
	}
}

// A socket owned by group 0 is not granted: the agent would join the root group and read every
// file it can read. The agent still starts, and the reason is printed.
func TestEntrypointNeverAddsTheAgentToTheRootGroup(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "cyag30")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("creating a socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	run := runEntrypoint(t, "0", []string{"CYI_AGENT_DATA_DIR=" + t.TempDir(), "DOCKER_HOST=unix://" + socket, "FAKE_SOCKET_GID=0"})
	if run.exitCode != 0 {
		t.Fatalf("exit %d:\n%s", run.exitCode, run.output)
	}
	if strings.Contains(run.calls, "addgroup") {
		t.Errorf("the agent was added to a group for a root-owned socket:\n%s", run.calls)
	}
	if !strings.Contains(run.output, "belongs to group 0 (root)") {
		t.Errorf("the reason is not printed:\n%s", run.output)
	}
	if !strings.Contains(run.calls, "su-exec closeyourit /usr/local/bin/closeyourit-agent") {
		t.Errorf("the agent was not started:\n%s", run.calls)
	}
}

// The health check changes nothing on disk and also runs as the agent user.
func TestEntrypointRunsTheHealthCheckUnprivileged(t *testing.T) {
	run := runEntrypoint(t, "0", []string{"CYI_AGENT_DATA_DIR=" + t.TempDir()}, "health")
	if run.exitCode != 0 {
		t.Fatalf("exit %d:\n%s", run.exitCode, run.output)
	}
	if strings.TrimSpace(run.calls) != "su-exec closeyourit /usr/local/bin/closeyourit-agent health" {
		t.Errorf("health check calls:\n%s", run.calls)
	}
}

type composeFile struct {
	Services map[string]struct {
		Image       string            `yaml:"image"`
		Volumes     []string          `yaml:"volumes"`
		Ports       []string          `yaml:"ports"`
		Environment map[string]string `yaml:"environment"`
	} `yaml:"services"`
}

// WI-9: the compose example the users copy reaches the engine only through the read-only proxy,
// pinned by digest, published on loopback only. The agent no longer mounts the socket.
func TestTheComposeExampleReachesTheEngineReadOnly(t *testing.T) {
	var compose composeFile
	if err := yaml.Unmarshal(readFile(t, "examples", "docker-compose.yml"), &compose); err != nil {
		t.Fatalf("examples/docker-compose.yml: %v", err)
	}
	agent, ok := compose.Services["closeyourit-agent"]
	if !ok {
		t.Fatal("the example has no closeyourit-agent service")
	}
	proxy, ok := compose.Services["docker-socket-proxy"]
	if !ok {
		t.Fatal("the example has no docker-socket-proxy service")
	}

	for _, v := range agent.Volumes {
		if strings.Contains(v, "docker.sock") {
			t.Errorf("the agent still mounts the engine socket: %q", v)
		}
	}
	if !digestPinned.MatchString(proxy.Image) {
		t.Errorf("the proxy image %q is not pinned by digest", proxy.Image)
	}
	expected := map[string]string{"CONTAINERS": "1", "INFO": "1", "POST": "0", "EVENTS": "0"}
	for key, value := range expected {
		if proxy.Environment[key] != value {
			t.Errorf("proxy %s = %q, expected %q", key, proxy.Environment[key], value)
		}
	}
	for key, value := range proxy.Environment {
		if _, known := expected[key]; !known && value != "0" {
			t.Errorf("proxy grants %s=%s, which the monitoring does not need", key, value)
		}
	}
	if len(proxy.Ports) != 1 || !strings.HasPrefix(proxy.Ports[0], "127.0.0.1:") {
		t.Fatalf("the proxy must be published on loopback only, got %v", proxy.Ports)
	}
	port := strings.Split(proxy.Ports[0], ":")[1]
	if got := agent.Environment["CYI_AGENT_DOCKER_HOST"]; got != "tcp://127.0.0.1:"+port {
		t.Errorf("CYI_AGENT_DOCKER_HOST = %q, expected the proxy on tcp://127.0.0.1:%s", got, port)
	}
}
