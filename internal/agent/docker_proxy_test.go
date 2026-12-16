//go:build testing

package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readOnlyProxy answers like the socket proxy of examples/docker-compose.yml (CYAG-30): GET and HEAD
// only (POST=0), and only on the sections the example grants — CONTAINERS=1, INFO=1, plus VERSION
// and PING, granted by default. Anything else gets the proxy's 403. It records every request so the
// test can say which one would have been refused.
type readOnlyProxy struct {
	mu      sync.Mutex
	refused []string
}

func (p *readOnlyProxy) allowed(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	path := r.URL.Path
	for _, prefix := range []string{"/containers/", "/info", "/version", "/_ping"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func (p *readOnlyProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.allowed(r) {
		p.mu.Lock()
		p.refused = append(p.refused, r.Method+" "+r.URL.Path)
		p.mu.Unlock()
		http.Error(w, "<html><body><h1>403 Forbidden</h1>Request forbidden by administrative rules.</body></html>", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/containers/json":
		fmt.Fprint(w, `[{"Id":"abcdef123456789","Names":["/web"],"Status":"Up 2 minutes","State":"running","Image":"app:latest","Labels":{}}]`)
	case r.URL.Path == "/version":
		fmt.Fprint(w, `{"Version":"27.3.1","ApiVersion":"1.47"}`)
	case r.URL.Path == "/info":
		fmt.Fprint(w, `{"ServerVersion":"27.3.1","OperatingSystem":"Ubuntu 24.04","NCPU":4,"MemTotal":8589934592}`)
	case strings.HasSuffix(r.URL.Path, "/stats"):
		fmt.Fprint(w, `{"read":"2026-12-02T10:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":100},`+
			`"system_cpu_usage":1000},"memory_stats":{"usage":1048576,"stats":{"cache":0}}}`)
	case strings.HasSuffix(r.URL.Path, "/json"):
		fmt.Fprint(w, `{"State":{"Running":true}}`)
	default:
		http.NotFound(w, r)
	}
}

// The agent reaches the engine through the address configured in CYI_AGENT_DOCKER_HOST — the one
// the compose example sets to the proxy — and everything the monitoring needs passes the proxy's
// read-only rules: container list, per-container state and stats, engine info and version. A request
// the proxy refuses would mean the example silently loses part of the monitoring.
func TestContainerMonitoringWorksThroughTheReadOnlyProxy(t *testing.T) {
	proxy := &readOnlyProxy{}
	server := httptest.NewServer(proxy)
	defer server.Close()
	t.Setenv("CYI_AGENT_DOCKER_HOST", "tcp://"+server.Listener.Addr().String())

	dm := newDockerManager(nil)
	require.NotNil(t, dm)

	stats, err := dm.getDockerStats(defaultCacheTimeMs)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	assert.Equal(t, "web", stats[0].Name)
	assert.True(t, stats[0].Running)

	info, err := dm.GetHostInfo()
	require.NoError(t, err)
	assert.Equal(t, 4, info.NCPU)

	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	assert.Empty(t, proxy.refused, "the monitoring made requests the read-only proxy refuses")
}
