//go:build testing && linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bussolabs/closeyourit-agent/internal/entities/container"
	"github.com/bussolabs/closeyourit-agent/internal/entities/system"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const procNetTCPHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

// 0.0.0.0:443 LISTEN (inode 1001), 127.0.0.1:5000 LISTEN (inode 1002), an ESTABLISHED connection.
const procNetTCP = procNetTCPHeader +
	"   0: 00000000:01BB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1001 1 0000000000000000 100 0 0 10 0\n" +
	"   1: 0100007F:1388 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1002 1 0000000000000000 100 0 0 10 0\n" +
	"   2: 0100007F:1388 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1000        0 1003 1 0000000000000000 20 4 30 10 -1\n"

// :::443 LISTEN (inode 2001) and ::1:631 LISTEN (inode 2002).
const procNetTCP6 = procNetTCPHeader +
	"   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2001 1 0000000000000000 100 0 0 10 0\n" +
	"   1: 00000000000000000000000001000000:0277 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2002 1 0000000000000000 100 0 0 10 0\n"

func TestParseProcNetTCPKeepsOnlyListeningSockets(t *testing.T) {
	sockets, err := parseProcNetTCP(strings.NewReader(procNetTCP))
	require.NoError(t, err)

	assert.Equal(t, []listenSocket{
		{address: "0.0.0.0", port: 443, inode: 1001},
		{address: "127.0.0.1", port: 5000, inode: 1002},
	}, sockets)
}

func TestParseProcNetTCP6DecodesIPv6Addresses(t *testing.T) {
	sockets, err := parseProcNetTCP(strings.NewReader(procNetTCP6))
	require.NoError(t, err)

	assert.Equal(t, []listenSocket{
		{address: "::", port: 443, inode: 2001},
		{address: "::1", port: 631, inode: 2002},
	}, sockets)
}

func TestParseProcNetTCPSkipsMalformedRows(t *testing.T) {
	sockets, err := parseProcNetTCP(strings.NewReader(procNetTCPHeader +
		"   0: ZZZZ:01BB 00000000:0000 0A 0 0 0 0 0 1\n" +
		"   1: 00000000:01BB short row\n"))
	require.NoError(t, err)
	assert.Empty(t, sockets)
}

// fakeProc lays out a minimal /proc: the two tcp tables and the processes holding sockets.
type fakeProc struct {
	t    *testing.T
	root string
}

func newFakeProc(t *testing.T) *fakeProc {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "net"), 0o755))
	return &fakeProc{t: t, root: root}
}

func (p *fakeProc) tables(tcp, tcp6 string) {
	p.t.Helper()
	require.NoError(p.t, os.WriteFile(filepath.Join(p.root, "net", "tcp"), []byte(tcp), 0o644))
	require.NoError(p.t, os.WriteFile(filepath.Join(p.root, "net", "tcp6"), []byte(tcp6), 0o644))
}

func (p *fakeProc) process(pid, comm, cmdline, cgroup string, socketInodes ...string) {
	p.t.Helper()
	dir := filepath.Join(p.root, pid)
	require.NoError(p.t, os.MkdirAll(filepath.Join(dir, "fd"), 0o755))
	require.NoError(p.t, os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644))
	require.NoError(p.t, os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o644))
	require.NoError(p.t, os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup), 0o644))
	require.NoError(p.t, os.Symlink("/dev/null", filepath.Join(dir, "fd", "0")))
	for i, inode := range socketInodes {
		require.NoError(p.t, os.Symlink("socket:["+inode+"]", filepath.Join(dir, "fd", string(rune('3'+i)))))
	}
}

func TestPortManagerReportsProgramNameWithoutCommandLine(t *testing.T) {
	proc := newFakeProc(t)
	proc.tables(procNetTCP, procNetTCP6)
	proc.process("120", "nginx", "nginx: master process --password=s3cret", "0::/system.slice/nginx.service\n", "1001", "2001")

	ports := (&portManager{procRoot: proc.root, limit: maxListeningPorts}).getStats(nil)

	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 443, Process: "nginx"},
		{Address: "::", Port: 443, Process: "nginx"},
		{Address: "::1", Port: 631},
		{Address: "127.0.0.1", Port: 5000},
	}, ports)
	for _, port := range ports {
		assert.NotContains(t, port.Process, "s3cret")
	}
}

func TestPortManagerDropsAPortThatStoppedListening(t *testing.T) {
	proc := newFakeProc(t)
	proc.tables(procNetTCP, procNetTCPHeader)
	manager := &portManager{procRoot: proc.root, limit: maxListeningPorts}
	require.Contains(t, ports443(manager.getStats(nil)), "0.0.0.0")

	proc.tables(procNetTCPHeader+
		"   1: 0100007F:1388 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1002 1 0000000000000000 100 0 0 10 0\n",
		procNetTCPHeader)

	assert.Empty(t, ports443(manager.getStats(nil)))
}

func TestPortManagerNamesTheContainerFromTheCgroup(t *testing.T) {
	proc := newFakeProc(t)
	proc.tables(procNetTCPHeader+
		"   0: 00000000:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000   999        0 3001 1 0000000000000000 100 0 0 10 0\n",
		procNetTCPHeader)
	proc.process("300", "postgres", "postgres", "0::/system.slice/docker-"+postgresContainerID+".scope\n", "3001")

	manager := &portManager{procRoot: proc.root, limit: maxListeningPorts}
	containers := []*container.Stats{{Name: "db", Id: postgresContainerID[:12], Running: true}}

	assert.Equal(t, []system.ListeningPort{{Address: "0.0.0.0", Port: 5432, Process: "postgres", Container: "db"}},
		manager.getStats(containers))
	assert.Equal(t, []system.ListeningPort{{Address: "0.0.0.0", Port: 5432, Process: "postgres"}},
		manager.getStats(nil), "without the container in the stats the name stays unknown")
}

// The /proc scan is not repeated on every push: an owner nobody can see (no root) is retried only
// when the refresh interval has passed, and a socket that was not there before triggers a scan.
func TestPortManagerReusesTheOwnerScan(t *testing.T) {
	proc := newFakeProc(t)
	proc.tables(procNetTCP, procNetTCPHeader)
	clock := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	manager := &portManager{procRoot: proc.root, limit: maxListeningPorts, now: func() time.Time { return clock }}

	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 443},
		{Address: "127.0.0.1", Port: 5000},
	}, manager.getStats(nil), "owners not visible yet")

	proc.process("120", "nginx", "nginx", "0::/system.slice/nginx.service\n", "1001")
	clock = clock.Add(ownersRefreshInterval - time.Second)
	assert.Empty(t, manager.getStats(nil)[0].Process, "same sockets within the interval: no new scan")

	clock = clock.Add(time.Second)
	assert.Equal(t, "nginx", manager.getStats(nil)[0].Process, "interval passed: scanned again")

	proc.process("130", "redis-server", "redis-server", "0::/system.slice/redis.service\n", "1004")
	proc.tables(procNetTCP+
		"   3: 0100007F:18EB 00000000:0000 0A 00000000:00000000 00:00000000 00000000   999        0 1004 1 0000000000000000 100 0 0 10 0\n",
		procNetTCPHeader)
	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 443, Process: "nginx"},
		{Address: "127.0.0.1", Port: 5000},
		{Address: "127.0.0.1", Port: 6379, Process: "redis-server"},
	}, manager.getStats(nil), "a new socket is scanned for right away")
}

func TestPortManagerWithoutTablesOmitsTheBlock(t *testing.T) {
	manager := &portManager{procRoot: t.TempDir(), limit: maxListeningPorts}

	assert.Nil(t, manager.getStats(nil))
}

func TestPortManagerWithNothingListeningSendsAnEmptyList(t *testing.T) {
	proc := newFakeProc(t)
	proc.tables(procNetTCPHeader, procNetTCPHeader)

	ports := (&portManager{procRoot: proc.root, limit: maxListeningPorts}).getStats(nil)

	assert.NotNil(t, ports)
	assert.Empty(t, ports)
}

func TestSocketInode(t *testing.T) {
	inode, ok := socketInode("socket:[12345]")
	assert.True(t, ok)
	assert.Equal(t, uint64(12345), inode)

	for _, target := range []string{"pipe:[12]", "/dev/null", "socket:[abc]", "socket:[12"} {
		_, ok := socketInode(target)
		assert.False(t, ok, target)
	}
}

// The real host tables parse: at least the format matches what the kernel prints.
func TestPortManagerReadsTheRealHost(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp in this environment")
	}
	ports := newPortManager().getStats(nil)
	assert.NotNil(t, ports)
	assert.LessOrEqual(t, len(ports), maxListeningPorts)
}

func ports443(ports []system.ListeningPort) []string {
	var addresses []string
	for _, port := range ports {
		if port.Port == 443 {
			addresses = append(addresses, port.Address)
		}
	}
	return addresses
}
