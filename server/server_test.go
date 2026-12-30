package server

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewServerDynamicProxyProtocolConflicts(t *testing.T) {
	tests := []struct {
		name   string
		config Config
	}{
		{
			name:   "with receive proxy protocol",
			config: Config{DynamicProxyProtocol: true, ReceiveProxyProtocol: true},
		},
		{
			name:   "with use proxy protocol",
			config: Config{DynamicProxyProtocol: true, UseProxyProtocol: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewServer(t.Context(), &test.config)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "--dynamic-proxy-protocol")
		})
	}
}

// Sending SIGHUP (ReloadConfig) without a routes config file must be a
// no-op, not a crash: NewServer leaves routesConfigLoader nil in that case.
func TestServerReloadConfigWithoutRoutesConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s, err := NewServer(ctx, &Config{Port: 0})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run()
	}()

	s.ReloadConfig()
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after context cancellation")
	}
}

func TestServerReloadConfigReloadsAllowDenyFiles(t *testing.T) {
	dir := t.TempDir()
	clientPath := filepath.Join(dir, "clients.txt")
	allowDenyPath := filepath.Join(dir, "allow-deny.json")
	require.NoError(t, os.WriteFile(clientPath, []byte("203.0.113.10\n"), 0600))
	require.NoError(t, os.WriteFile(allowDenyPath, []byte(`{"global":{"denylist":[{"name":"BadPlayer"}]}}`), 0600))

	ctx, cancel := context.WithCancel(t.Context())
	s, err := NewServer(ctx, &Config{
		Port:             0,
		ClientsAllowDeny: clientPath,
		AutoScale:        AutoScale{AllowDeny: allowDenyPath},
	})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run()
	}()

	assert.False(t, s.connector.clientFilter.Allow(netip.MustParseAddrPort("203.0.113.10:25565")))
	assert.True(t, s.connector.clientFilter.Allow(netip.MustParseAddrPort("198.51.100.20:25565")))
	assert.False(t, s.connector.autoScaleUpAllowDenyConfig.ServerAllowsPlayer("mc.example.com", &PlayerInfo{Name: "BadPlayer"}))
	assert.True(t, s.connector.autoScaleUpAllowDenyConfig.ServerAllowsPlayer("mc.example.com", &PlayerInfo{Name: "GoodPlayer"}))

	require.NoError(t, os.WriteFile(clientPath, []byte("198.51.100.20\n"), 0600))
	require.NoError(t, os.WriteFile(allowDenyPath, []byte(`{"global":{"denylist":[{"name":"GoodPlayer"}]}}`), 0600))
	s.ReloadConfig()

	require.Eventually(t, func() bool {
		return !s.connector.clientFilter.Allow(netip.MustParseAddrPort("198.51.100.20:25565")) &&
			s.connector.clientFilter.Allow(netip.MustParseAddrPort("203.0.113.10:25565")) &&
			!s.connector.autoScaleUpAllowDenyConfig.ServerAllowsPlayer("mc.example.com", &PlayerInfo{Name: "GoodPlayer"}) &&
			s.connector.autoScaleUpAllowDenyConfig.ServerAllowsPlayer("mc.example.com", &PlayerInfo{Name: "BadPlayer"})
	}, 2*time.Second, 10*time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after context cancellation")
	}
}

func TestNewServerInvalidClientAllowDenyConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clients.txt")
	require.NoError(t, os.WriteFile(path, []byte("not-an-address\n"), 0600))

	_, err := NewServer(t.Context(), &Config{Port: 0, ClientsAllowDeny: path})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "client allow/deny")
}
