//go:build linux

package agent

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bussolabs/closeyourit-agent/internal/entities/container"
	"github.com/bussolabs/closeyourit-agent/internal/entities/system"
)

// tcpListenState is the kernel TCP_LISTEN state as printed in /proc/net/tcp.
const tcpListenState = "0A"

// containerIDPattern finds a Docker/Podman container ID in a cgroup path
// (docker-<id>.scope, /docker/<id>, libpod-<id>.scope).
var containerIDPattern = regexp.MustCompile(`[0-9a-f]{64}`)

// ownersRefreshInterval is how long the socket owners found by a /proc scan are reused. The scan
// reads every fd of every process, so it runs again only when a socket nobody looked for appears
// or this interval has passed, not on every push: without root most owners stay unknown, and
// retrying them on each push would make the full scan the norm.
const ownersRefreshInterval = 10 * time.Minute

// portManager reads the listening TCP ports from the kernel tables (/proc/net/tcp and tcp6), with
// no external tool. Each push carries the full list: comparing it with the previous one is the
// server's job, as for containers.
type portManager struct {
	procRoot string
	limit    int
	now      func() time.Time

	// The last owner scan: the owners it found and every inode it looked for, found or not.
	owners    map[uint64]socketOwner
	scanned   map[uint64]struct{}
	scannedAt time.Time
}

// newPortManager honors HOST_PROC like gopsutil, so the agent reads the same /proc the process
// collector reads.
func newPortManager() *portManager {
	procRoot := "/proc"
	if hostProc, ok := os.LookupEnv("HOST_PROC"); ok && hostProc != "" {
		procRoot = hostProc
	}
	return &portManager{procRoot: procRoot, limit: maxListeningPorts}
}

// getStats returns the listening ports, or nil when neither table can be read (the block is then
// omitted instead of reporting every port as gone). Owners that cannot be read (no root, process
// gone) only leave the program name empty.
func (pm *portManager) getStats(containers []*container.Stats) []system.ListeningPort {
	sockets, err := readListenSockets(pm.procRoot)
	if err != nil {
		slog.Debug("Listening ports", "err", err)
		return nil
	}
	return buildListeningPorts(sockets, pm.socketOwners(sockets), containers, pm.limit)
}

// socketOwners returns the owners of the sockets, scanning /proc only when a socket was not part
// of the last scan or the last scan is older than ownersRefreshInterval. A socket inode is unique
// while the socket is open, so a cached owner stays right as long as the inode is listed.
func (pm *portManager) socketOwners(sockets []listenSocket) map[uint64]socketOwner {
	now := time.Now
	if pm.now != nil {
		now = pm.now
	}
	if pm.scanned != nil && now().Sub(pm.scannedAt) < ownersRefreshInterval {
		fresh := true
		for _, socket := range sockets {
			if _, seen := pm.scanned[socket.inode]; !seen && socket.inode != 0 {
				fresh = false
				break
			}
		}
		if fresh {
			return pm.owners
		}
	}

	pm.owners = findSocketOwners(pm.procRoot, sockets)
	pm.scanned = make(map[uint64]struct{}, len(sockets))
	for _, socket := range sockets {
		pm.scanned[socket.inode] = struct{}{}
	}
	pm.scannedAt = now()
	return pm.owners
}

// readListenSockets reads the IPv4 and IPv6 tables. One table missing is fine (IPv6 disabled);
// both missing is an error.
func readListenSockets(procRoot string) ([]listenSocket, error) {
	var sockets []listenSocket
	var errs []error
	for _, table := range []string{"tcp", "tcp6"} {
		file, err := os.Open(filepath.Join(procRoot, "net", table))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		parsed, err := parseProcNetTCP(file)
		file.Close()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sockets = append(sockets, parsed...)
	}
	if len(errs) == 2 {
		return nil, errors.Join(errs...)
	}
	return sockets, nil
}

// parseProcNetTCP keeps the LISTEN rows of a /proc/net/tcp or tcp6 table. Fields:
// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid timeout inode.
// Malformed rows are skipped.
func parseProcNetTCP(r io.Reader) ([]listenSocket, error) {
	var sockets []listenSocket
	scanner := bufio.NewScanner(r)
	scanner.Scan() // header
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[3] != tcpListenState {
			continue
		}
		hexAddr, hexPort, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		address, ok := decodeProcAddress(hexAddr)
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(hexPort, 16, 16)
		if err != nil {
			continue
		}
		inode, err := strconv.ParseUint(fields[9], 10, 64)
		if err != nil {
			continue
		}
		sockets = append(sockets, listenSocket{address: address, port: uint16(port), inode: inode})
	}
	return sockets, scanner.Err()
}

// decodeProcAddress decodes the kernel hex address: 8 (IPv4) or 32 (IPv6) hex digits, printed as
// 32-bit words in host byte order.
func decodeProcAddress(hexAddr string) (string, bool) {
	raw, err := hex.DecodeString(hexAddr)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return "", false
	}
	addr := make([]byte, len(raw))
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(addr[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	ip, ok := netip.AddrFromSlice(addr)
	if !ok {
		return "", false
	}
	return ip.String(), true
}

// findSocketOwners maps socket inodes to the process holding them, scanning /proc/<pid>/fd.
// Processes whose fds cannot be read (another user without root) are skipped: their ports go out
// without a program name. The scan stops once every socket has an owner.
func findSocketOwners(procRoot string, sockets []listenSocket) map[uint64]socketOwner {
	owners := make(map[uint64]socketOwner)
	wanted := make(map[uint64]struct{}, len(sockets))
	for _, socket := range sockets {
		if socket.inode != 0 {
			wanted[socket.inode] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return owners
	}

	entries, err := os.ReadDir(procRoot)
	if err != nil {
		slog.Debug("Listening ports owners", "err", err)
		return owners
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		pidDir := filepath.Join(procRoot, entry.Name())
		fds, err := os.ReadDir(filepath.Join(pidDir, "fd"))
		if err != nil {
			continue
		}
		var found []uint64
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(pidDir, "fd", fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := socketInode(target)
			if !ok {
				continue
			}
			if _, want := wanted[inode]; want {
				found = append(found, inode)
			}
		}
		if len(found) == 0 {
			continue
		}
		owner := processOwner(pidDir)
		if owner.process == "" {
			continue
		}
		for _, inode := range found {
			owners[inode] = owner
			delete(wanted, inode)
		}
		if len(wanted) == 0 {
			break
		}
	}
	return owners
}

// socketInode parses a "socket:[12345]" fd link target.
func socketInode(target string) (uint64, bool) {
	rest, ok := strings.CutPrefix(target, "socket:[")
	if !ok {
		return 0, false
	}
	rest, ok = strings.CutSuffix(rest, "]")
	if !ok {
		return 0, false
	}
	inode, err := strconv.ParseUint(rest, 10, 64)
	return inode, err == nil
}

// processOwner reads the short program name (comm, never cmdline) and the container ID from the
// cgroup of a process.
func processOwner(pidDir string) socketOwner {
	var owner socketOwner
	if comm, err := os.ReadFile(filepath.Join(pidDir, "comm")); err == nil {
		owner.process = strings.TrimSpace(string(comm))
	}
	if cgroup, err := os.ReadFile(filepath.Join(pidDir, "cgroup")); err == nil {
		owner.containerID = containerIDPattern.FindString(string(cgroup))
	}
	return owner
}
