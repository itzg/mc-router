package server

import (
	"context"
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
