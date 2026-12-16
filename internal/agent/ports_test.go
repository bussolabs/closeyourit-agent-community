//go:build testing

package agent

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/bussolabs/closeyourit-agent/internal/entities/container"
	"github.com/bussolabs/closeyourit-agent/internal/entities/system"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const postgresContainerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestBuildListeningPortsNamesTheProgram(t *testing.T) {
	sockets := []listenSocket{{address: "0.0.0.0", port: 443, inode: 10}}
	owners := map[uint64]socketOwner{10: {process: "nginx"}}

	ports := buildListeningPorts(sockets, owners, nil, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{{Address: "0.0.0.0", Port: 443, Process: "nginx"}}, ports)
}

func TestBuildListeningPortsKeepsAPortWithoutOwner(t *testing.T) {
	sockets := []listenSocket{{address: "127.0.0.1", port: 5000, inode: 99}}

	ports := buildListeningPorts(sockets, map[uint64]socketOwner{}, nil, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{{Address: "127.0.0.1", Port: 5000}}, ports)
}

func TestBuildListeningPortsDeduplicatesAddressAndPort(t *testing.T) {
	sockets := []listenSocket{
		{address: "0.0.0.0", port: 80, inode: 1},
		{address: "0.0.0.0", port: 80, inode: 2}, // SO_REUSEPORT: a second socket, same port
		{address: "::", port: 80, inode: 3},
	}
	owners := map[uint64]socketOwner{2: {process: "caddy"}, 3: {process: "caddy"}}

	ports := buildListeningPorts(sockets, owners, nil, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 80, Process: "caddy"},
		{Address: "::", Port: 80, Process: "caddy"},
	}, ports)
}

func TestBuildListeningPortsNamesTheContainerOfTheProcess(t *testing.T) {
	sockets := []listenSocket{{address: "0.0.0.0", port: 5432, inode: 7}}
	owners := map[uint64]socketOwner{7: {process: "postgres", containerID: postgresContainerID}}
	containers := []*container.Stats{{Name: "db", Id: postgresContainerID[:12], Running: true}}

	ports := buildListeningPorts(sockets, owners, containers, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{{Address: "0.0.0.0", Port: 5432, Process: "postgres", Container: "db"}}, ports)
}

func TestBuildListeningPortsAttributesTheDockerProxyToThePublishingContainer(t *testing.T) {
	sockets := []listenSocket{
		{address: "0.0.0.0", port: 5432, inode: 7},
		{address: "::", port: 5432, inode: 8},
	}
	owners := map[uint64]socketOwner{7: {process: "docker-proxy"}, 8: {process: "docker-proxy"}}
	containers := []*container.Stats{{
		Name: "db", Id: "aaaaaaaaaaaa", Running: true,
		PublishedPorts: []container.PublishedPort{{IP: "0.0.0.0", Port: 5432}, {IP: "::", Port: 5432}},
	}}

	ports := buildListeningPorts(sockets, owners, containers, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 5432, Process: "docker-proxy", Container: "db"},
		{Address: "::", Port: 5432, Process: "docker-proxy", Container: "db"},
	}, ports)
}

// Older Docker publishes on 0.0.0.0 only and docker-proxy holds a single dual-stack :: socket.
func TestBuildListeningPortsAttributesADualStackProxyAcrossFamilies(t *testing.T) {
	sockets := []listenSocket{{address: "::", port: 5432, inode: 8}}
	owners := map[uint64]socketOwner{8: {process: "docker-proxy"}}
	containers := []*container.Stats{{
		Name: "db", Id: "aaaaaaaaaaaa", Running: true,
		PublishedPorts: []container.PublishedPort{{IP: "0.0.0.0", Port: 5432}},
	}}

	ports := buildListeningPorts(sockets, owners, containers, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{{Address: "::", Port: 5432, Process: "docker-proxy", Container: "db"}}, ports)
}

// A host program on loopback or on the other family is not the container's port, even when the
// container publishes the same port number on the wildcard.
func TestBuildListeningPortsDoesNotNameAHostProgramAfterAContainer(t *testing.T) {
	sockets := []listenSocket{
		{address: "127.0.0.1", port: 5432, inode: 1},
		{address: "::1", port: 5432, inode: 2},
		{address: "::", port: 5432, inode: 3},
		{address: "0.0.0.0", port: 5432, inode: 4},
	}
	owners := map[uint64]socketOwner{1: {process: "postgres"}, 2: {process: "postgres"}, 3: {process: "postgres"}}
	containers := []*container.Stats{{
		Name: "db", Id: "aaaaaaaaaaaa", Running: true,
		PublishedPorts: []container.PublishedPort{{IP: "0.0.0.0", Port: 5432}},
	}}

	ports := buildListeningPorts(sockets, owners, containers, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 5432, Container: "db"}, // owner not visible: the published one
		{Address: "127.0.0.1", Port: 5432, Process: "postgres"},
		{Address: "::", Port: 5432, Process: "postgres"},
		{Address: "::1", Port: 5432, Process: "postgres"},
	}, ports)
}

func TestBuildListeningPortsKeepsAHostProgramOnThePublishedAddress(t *testing.T) {
	sockets := []listenSocket{{address: "0.0.0.0", port: 8080, inode: 1}}
	owners := map[uint64]socketOwner{1: {process: "java"}}
	containers := []*container.Stats{{
		Name: "app", Id: "aaaaaaaaaaaa", Running: true,
		PublishedPorts: []container.PublishedPort{{IP: "0.0.0.0", Port: 8080}},
	}}

	ports := buildListeningPorts(sockets, owners, containers, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{{Address: "0.0.0.0", Port: 8080, Process: "java"}}, ports,
		"the listener is a host program: neither renamed nor doubled by a published entry")
}

func TestBuildListeningPortsAddsPublishedPortsNobodyListensOn(t *testing.T) {
	containers := []*container.Stats{
		{Name: "db", Id: "aaaaaaaaaaaa", Running: true, PublishedPorts: []container.PublishedPort{{IP: "0.0.0.0", Port: 5432}}},
		{Name: "admin", Id: "bbbbbbbbbbbb", Running: true, PublishedPorts: []container.PublishedPort{{IP: "127.0.0.1", Port: 8080}}},
		{Name: "stopped", Id: "cccccccccccc", Running: false, PublishedPorts: []container.PublishedPort{{IP: "0.0.0.0", Port: 9000}}},
	}

	ports := buildListeningPorts(nil, nil, containers, maxListeningPorts)

	assert.Equal(t, []system.ListeningPort{
		{Address: "0.0.0.0", Port: 5432, Container: "db", Published: true},
		{Address: "127.0.0.1", Port: 8080, Container: "admin", Published: true},
	}, ports)
}

func TestBuildListeningPortsSortsAndCaps(t *testing.T) {
	sockets := []listenSocket{
		{address: "0.0.0.0", port: 8080},
		{address: "0.0.0.0", port: 22},
		{address: "::", port: 22},
		{address: "0.0.0.0", port: 443},
	}

	ports := buildListeningPorts(sockets, nil, nil, 3)

	require.Len(t, ports, 3)
	assert.Equal(t, uint16(22), ports[0].Port)
	assert.Equal(t, "0.0.0.0", ports[0].Address)
	assert.Equal(t, "::", ports[1].Address)
	assert.Equal(t, uint16(443), ports[2].Port)
}

func TestBuildListeningPortsWithNothingListeningIsEmptyNotNil(t *testing.T) {
	ports := buildListeningPorts(nil, nil, nil, maxListeningPorts)

	assert.NotNil(t, ports)
	assert.Empty(t, ports)
}

// The block is omitted when not collected (disabled, non-Linux) and sent as [] when collected with
// nothing listening: the server must be able to tell "every port is gone" from "unknown".
func TestListeningPortsWireShape(t *testing.T) {
	notCollected, err := json.Marshal(system.CombinedData{})
	require.NoError(t, err)
	assert.NotContains(t, string(notCollected), `"ports"`)

	none, err := json.Marshal(system.CombinedData{ListeningPorts: []system.ListeningPort{}})
	require.NoError(t, err)
	assert.Contains(t, string(none), `"ports":[]`)

	// The agent has no CBOR encoder today, but the tag must not lose the distinction either if one
	// comes back: omitempty would drop the empty list, omitzero keeps it.
	field, ok := reflect.TypeFor[system.CombinedData]().FieldByName("ListeningPorts")
	require.True(t, ok)
	assert.Equal(t, "5,keyasint,omitzero", field.Tag.Get("cbor"))

	one, err := json.Marshal(system.ListeningPort{Address: "0.0.0.0", Port: 443, Process: "nginx", Container: "web"})
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(one, &keys))
	// Only the program name travels: no key can carry a command line.
	assert.Equal(t, map[string]any{"a": "0.0.0.0", "p": float64(443), "n": "nginx", "c": "web"}, keys)
}

func TestPortsCanBeTurnedOff(t *testing.T) {
	assert.True(t, portsEnabled(), "on by default")

	t.Setenv("CYI_AGENT_SKIP_PORTS", "true")
	assert.False(t, portsEnabled())

	t.Setenv("CYI_AGENT_SKIP_PORTS", "false")
	assert.True(t, portsEnabled())
}

func TestPublishedTCPPortsKeepsTCPAndTheAddressFamily(t *testing.T) {
	ctr := &container.ApiInfo{Ports: []container.ApiPort{
		{PublicPort: 5432, IP: "0.0.0.0", Type: "tcp"},
		{PublicPort: 5432, IP: "::", Type: "tcp"},
		{PublicPort: 5432, IP: "0.0.0.0", Type: "tcp"}, // same mapping to two container ports
		{PublicPort: 53, IP: "0.0.0.0", Type: "udp"},
		{PublicPort: 8080, IP: "127.0.0.1", Type: "tcp"},
		{PublicPort: 9090, Type: "tcp"},
		{PublicPort: 0, Type: "tcp"},
	}}

	assert.Equal(t, []container.PublishedPort{
		{IP: "0.0.0.0", Port: 5432},
		{IP: "::", Port: 5432},
		{IP: "127.0.0.1", Port: 8080},
		{IP: "0.0.0.0", Port: 9090},
	}, publishedTCPPorts(ctr))
}
