package agent

import (
	"cmp"
	"slices"

	"github.com/bussolabs/closeyourit-agent/internal/agent/utils"
	"github.com/bussolabs/closeyourit-agent/internal/entities/container"
	"github.com/bussolabs/closeyourit-agent/internal/entities/system"
)

// maxListeningPorts caps the list sent on each push: a host with hundreds of listeners must not
// push the payload past the server size limit. The list is sorted by port before the cut, so the
// same ports are kept on every push.
const maxListeningPorts = 200

// anyAddress and anyAddress6 are the wildcard address of each family, as the kernel tables and
// Docker print them.
const (
	anyAddress  = "0.0.0.0"
	anyAddress6 = "::"
)

// listenSocket is a TCP socket in LISTEN state as read from the kernel tables.
type listenSocket struct {
	address string
	port    uint16
	inode   uint64
}

// socketOwner is the process holding a socket open: only the short name, never the command line.
// containerID is the full container ID taken from the process cgroup, empty for host processes.
type socketOwner struct {
	process     string
	containerID string
}

// portsEnabled reports whether the listening ports are collected: SKIP_PORTS=true turns it off,
// like SKIP_PROCESSES for processes.
func portsEnabled() bool {
	skip, _ := utils.GetEnv("SKIP_PORTS")
	return skip != "true"
}

type portKey struct {
	address string
	port    uint16
}

// buildListeningPorts turns the raw sockets into the wire list: one entry per address and port,
// with the owning program and container when known. Containers' published ports nobody is seen
// listening on are added as Published, so a container port is reported even without a host
// listener (Docker with the userland proxy disabled). The result is never nil: an empty list
// means "collected, nothing listening".
func buildListeningPorts(sockets []listenSocket, owners map[uint64]socketOwner, containers []*container.Stats, limit int) []system.ListeningPort {
	byID := make(map[string]string)
	var running []*container.Stats
	for _, ctr := range containers {
		if ctr == nil || !ctr.Running {
			continue
		}
		running = append(running, ctr)
		if ctr.Id != "" {
			byID[ctr.Id] = ctr.Name
		}
	}

	ports := make([]system.ListeningPort, 0, len(sockets))
	index := make(map[portKey]int, len(sockets))
	for _, socket := range sockets {
		owner := owners[socket.inode]
		key := portKey{socket.address, socket.port}
		if at, dup := index[key]; dup {
			// The same address and port can be held by several sockets (SO_REUSEPORT, IPv4 and
			// IPv6 on the same table): keep one entry and fill in what the first one lacked.
			if ports[at].Process == "" {
				ports[at].Process = owner.process
			}
			if ports[at].Container == "" {
				ports[at].Container = containerName(byID, owner.containerID)
			}
			continue
		}
		index[key] = len(ports)
		ports = append(ports, system.ListeningPort{
			Address:   socket.address,
			Port:      socket.port,
			Process:   owner.process,
			Container: containerName(byID, owner.containerID),
		})
	}

	for _, ctr := range running {
		for _, published := range ctr.PublishedPorts {
			matched := false
			for i := range ports {
				served, owned := publishedOn(published, ports[i])
				if !served {
					continue
				}
				matched = true
				if owned && ports[i].Container == "" {
					ports[i].Container = ctr.Name
				}
			}
			if matched {
				continue
			}
			key := portKey{published.IP, published.Port}
			if _, dup := index[key]; dup {
				continue
			}
			index[key] = len(ports)
			ports = append(ports, system.ListeningPort{
				Address: published.IP, Port: published.Port, Container: ctr.Name, Published: true,
			})
		}
	}

	slices.SortFunc(ports, func(a, b system.ListeningPort) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.Address, b.Address))
	})
	if limit > 0 && len(ports) > limit {
		ports = ports[:limit]
	}
	return ports
}

// containerName resolves a full container ID to the name Docker reports. Container stats carry
// the 12-character short ID.
func containerName(byID map[string]string, containerID string) string {
	if len(containerID) < 12 {
		return ""
	}
	return byID[containerID[:12]]
}

// portProxies are the programs a container engine runs on the host to hold a published port open
// for a container (comm names, so cut at 15 characters).
var portProxies = map[string]bool{
	"docker-proxy":    true,
	"conmon":          true,
	"rootlessport":    true,
	"rootlessport-ch": true,
	"pasta":           true,
	"pasta.avx2":      true,
	"slirp4netns":     true,
}

// publishedOn reports whether a listener serves a port a container publishes (served) and whether
// the listener may be named after that container (owned). The address must be the published one,
// family included: a port published on 0.0.0.0 is not served by a host process on 127.0.0.1, ::1
// or ::. The one exception is a proxy holding the other wildcard: older docker-proxy binds a
// single dual-stack :: socket for a port published on 0.0.0.0. Only a proxy, or a listener whose
// owner is not visible, is named after the container: a host program keeps its own identity.
func publishedOn(published container.PublishedPort, listener system.ListeningPort) (served, owned bool) {
	if listener.Port != published.Port {
		return false, false
	}
	proxy := portProxies[listener.Process]
	switch {
	case listener.Address == published.IP:
	case proxy && isWildcard(listener.Address) && isWildcard(published.IP):
	default:
		return false, false
	}
	return true, proxy || listener.Process == ""
}

func isWildcard(address string) bool {
	return address == anyAddress || address == anyAddress6
}
