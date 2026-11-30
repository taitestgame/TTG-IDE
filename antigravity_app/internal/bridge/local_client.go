package bridge

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
)

const LocalTokenHeader = "X-TTG-Bridge-Token"

var localBridges = struct {
	sync.RWMutex
	byPort map[string]*Server
}{byPort: map[string]*Server{}}

func registerLocalBridge(s *Server, aliasPort string) {
	_, port, _ := net.SplitHostPort(s.listener.Addr().String())
	localBridges.Lock()
	defer localBridges.Unlock()
	localBridges.byPort[port] = s
	if aliasPort != "" {
		localBridges.byPort[aliasPort] = s
	}
}
func unregisterLocalBridge(s *Server) {
	localBridges.Lock()
	defer localBridges.Unlock()
	for port, v := range localBridges.byPort {
		if v == s {
			delete(localBridges.byPort, port)
		}
	}
}

// WithLocalAuthentication keeps the per-process inbound credential out of model
// settings, Wails responses, logs, and upstream authorization. It only attaches
// credentials to a loopback bridge owned by this process. Redirect destinations
// and all other providers have the private header removed.
func WithLocalAuthentication(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return localClientTransport{base}
}

type localClientTransport struct{ base http.RoundTripper }

func (t localClientTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header = req.Header.Clone()
	r.Header.Del(LocalTokenHeader)
	if r.URL != nil && r.URL.Scheme == "http" && r.URL.User == nil {
		host := strings.TrimSuffix(strings.ToLower(r.URL.Hostname()), ".")
		ip := net.ParseIP(host)
		if host == "localhost" || (ip != nil && ip.IsLoopback()) {
			localBridges.RLock()
			s := localBridges.byPort[r.URL.Port()]
			if s != nil {
				r.URL.Host = s.listener.Addr().String()
				r.Host = r.URL.Host
				r.Header.Set(LocalTokenHeader, s.inboundToken)
			}
			localBridges.RUnlock()
			if s == nil && r.URL.Port() == "5050" {
				return nil, fmt.Errorf("local model bridge is not owned/authenticated by this process")
			}
		}
	}
	return t.base.RoundTrip(r)
}
