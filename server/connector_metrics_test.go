package server

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/go-kit/kit/metrics"
	"github.com/google/uuid"
	influx "github.com/influxdata/influxdb1-client/v2"
	"github.com/itzg/mc-router/mcproto"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gatherByRoute returns the value of each series of the named metric, keyed by the route it is
// attributed to, and fails the test if a series has any other label
func gatherByRoute(t *testing.T, registry *prometheus.Registry, name string, label string) map[RouteMetricsIdentity]float64 {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)

	values := make(map[RouteMetricsIdentity]float64)
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			var route RouteMetricsIdentity
			for _, pair := range metric.GetLabel() {
				switch pair.GetName() {
				case label:
					route.Server = pair.GetValue()
				case "route_type":
					route.RouteType = pair.GetValue()
				case "side": // constant
				default:
					t.Errorf("unexpected label %s on %s", pair.GetName(), name)
				}
			}
			values[route] = metric.GetGauge().GetValue() + metric.GetCounter().GetValue()
		}
	}
	return values
}

// usePrometheusRegistry makes metrics register with a new registry for the duration of the test
func usePrometheusRegistry(t *testing.T) *prometheus.Registry {
	t.Helper()
	registry := prometheus.NewRegistry()
	originalRegisterer := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = registry
	t.Cleanup(func() { prometheus.DefaultRegisterer = originalRegisterer })
	return registry
}

func TestConnectorMetricsLabels(t *testing.T) {
	const configured = "play.example.com"
	configuredRoute := RouteMetricsIdentity{Server: configured, RouteType: "configured"}
	routeNamedDefault := RouteMetricsIdentity{Server: "default", RouteType: "configured"}

	tests := []struct {
		name         string
		addresses    []string
		recordLogins bool
		expected     map[RouteMetricsIdentity]float64
	}{
		{
			name:         "configured route in any spelling",
			addresses:    []string{configured, "Play.Example.com.", configured + "\x00FML3\x00", configured + "///1.2.3.4:5///6"},
			recordLogins: true,
			expected:     map[RouteMetricsIdentity]float64{configuredRoute: 4},
		},
		{
			name:         "addresses falling back to the default route share a label",
			addresses:    []string{"a.example.org", "b.example.org", "", "\xff\xfe"},
			recordLogins: true,
			expected:     map[RouteMetricsIdentity]float64{defaultRouteMetricsIdentity: 4},
		},
		{
			name: "addresses that only match a route when normalized again",
			addresses: []string{
				"_minecraft._tcp.a._tcp." + configured,
				"_minecraft._tcp.b._tcp." + configured,
				configured + "...",
			},
			recordLogins: true,
			expected:     map[RouteMetricsIdentity]float64{defaultRouteMetricsIdentity: 3},
		},
		{
			name:         "both",
			addresses:    []string{configured, "a.example.org", "b.example.org"},
			recordLogins: true,
			expected:     map[RouteMetricsIdentity]float64{configuredRoute: 1, defaultRouteMetricsIdentity: 2},
		},
		{
			name:         "configured route named default",
			addresses:    []string{"default", "a.example.org"},
			recordLogins: true,
			expected:     map[RouteMetricsIdentity]float64{routeNamedDefault: 1, defaultRouteMetricsIdentity: 1},
		},
		{
			name:      "logins not recorded",
			addresses: []string{configured, "a.example.org"},
			expected:  map[RouteMetricsIdentity]float64{configuredRoute: 1, defaultRouteMetricsIdentity: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := usePrometheusRegistry(t)

			backend, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = backend.Close() })

			routes := NewRoutes(t.Context())
			routes.SimplifySRV(true)
			routes.CreateMapping(configured, backend.Addr().String(), nil, RouteOptions{})
			routes.CreateMapping("default", backend.Addr().String(), nil, RouteOptions{})
			routes.SetDefaultRoute(backend.Addr().String(), nil, RouteOptions{})
			metrics := NewMetricsBuilder(MetricsBackendPrometheus, nil).BuildConnectorMetrics()
			c := NewConnector(t.Context(), routes, nil, metrics, false, tt.recordLogins, nil, false)

			var connections sync.WaitGroup
			var clients []net.Conn
			for _, address := range tt.addresses {
				client, frontend := net.Pipe()
				clients = append(clients, client)
				player := &PlayerInfo{Name: "player" + address, Uuid: uuid.New()}
				connections.Go(func() {
					defer func() { _ = frontend.Close() }()
					c.findAndConnectBackend(frontend, frontend.RemoteAddr(), frontendBuffers{preReadContent: new(bytes.Buffer)},
						address, player, mcproto.StateLogin, false, 767)
				})
			}

			expectedLogins := tt.expected
			if !tt.recordLogins {
				expectedLogins = map[RouteMetricsIdentity]float64{}
			}
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				assert.Equal(collect, tt.expected, gatherByRoute(t, registry, "mc_router_backend_connections", "host"))
				assert.Equal(collect, tt.expected, gatherByRoute(t, registry, "mc_router_server_active_connections", "server_address"))
				assert.Equal(collect, expectedLogins, gatherByRoute(t, registry, "mc_router_server_active_player", "server_address"))
				assert.Equal(collect, expectedLogins, gatherByRoute(t, registry, "mc_router_server_logins", "server_address"))
			}, 5*time.Second, 10*time.Millisecond)

			for _, client := range clients {
				_ = client.Close()
			}
			connections.Wait()

			for route, active := range gatherByRoute(t, registry, "mc_router_server_active_player", "server_address") {
				assert.Zero(t, active, "active players of %v", route)
			}
			assert.Equal(t, expectedLogins, gatherByRoute(t, registry, "mc_router_server_logins", "server_address"))
			assert.Len(t, gatherByRoute(t, registry, "mc_router_server_active_connections", "server_address"), len(tt.expected))
		})
	}
}

// A connection must be counted against the route it was accepted on until it ends, even if that
// route is replaced or removed in the meantime.
func TestConnectorMetricsRouteChangeDuringConnection(t *testing.T) {
	const configured = "play.example.com"
	configuredRoute := RouteMetricsIdentity{Server: configured, RouteType: "configured"}

	registry := usePrometheusRegistry(t)
	newBackend := func() string {
		backend, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = backend.Close() })
		return backend.Addr().String()
	}
	first, second := newBackend(), newBackend()

	routes := NewRoutes(t.Context())
	routes.CreateMapping(configured, first, nil, RouteOptions{})
	routes.SetDefaultRoute(second, nil, RouteOptions{})
	metrics := NewMetricsBuilder(MetricsBackendPrometheus, nil).BuildConnectorMetrics()
	c := NewConnector(t.Context(), routes, nil, metrics, false, true, nil, false)

	connect := func() (disconnect func()) {
		client, frontend := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = frontend.Close() }()
			c.findAndConnectBackend(frontend, frontend.RemoteAddr(), frontendBuffers{preReadContent: new(bytes.Buffer)},
				configured, &PlayerInfo{Name: "player", Uuid: uuid.New()}, mcproto.StateLogin, false, 767)
		}()
		return func() {
			_ = client.Close()
			<-done
		}
	}
	requireActive := func(expected map[RouteMetricsIdentity]float64) {
		t.Helper()
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			for _, name := range []string{"mc_router_server_active_connections", "mc_router_server_active_player"} {
				assert.Equal(collect, expected, gatherByRoute(t, registry, name, "server_address"), name)
			}
		}, 5*time.Second, 10*time.Millisecond)
	}

	disconnectFirst := connect()
	requireActive(map[RouteMetricsIdentity]float64{configuredRoute: 1})

	// same address, other backend
	routes.CreateMapping(configured, second, nil, RouteOptions{})
	disconnectSecond := connect()
	requireActive(map[RouteMetricsIdentity]float64{configuredRoute: 2})

	// the address now falls back to the default route
	require.True(t, routes.RemoveMapping(configured))
	disconnectThird := connect()
	requireActive(map[RouteMetricsIdentity]float64{configuredRoute: 2, defaultRouteMetricsIdentity: 1})

	disconnectFirst()
	requireActive(map[RouteMetricsIdentity]float64{configuredRoute: 1, defaultRouteMetricsIdentity: 1})
	disconnectSecond()
	requireActive(map[RouteMetricsIdentity]float64{configuredRoute: 0, defaultRouteMetricsIdentity: 1})
	disconnectThird()
	requireActive(map[RouteMetricsIdentity]float64{configuredRoute: 0, defaultRouteMetricsIdentity: 0})
}

type influxWriterFunc func(influx.BatchPoints) error

func (f influxWriterFunc) Write(bp influx.BatchPoints) error { return f(bp) }

type labelIgnoringGauge struct {
	value float64
}

func (g *labelIgnoringGauge) With(...string) metrics.Gauge { return g }
func (g *labelIgnoringGauge) Set(value float64)            { g.value = value }
func (g *labelIgnoringGauge) Add(delta float64)            { g.value += delta }

func TestAggregateRouteGauge(t *testing.T) {
	gauge := &labelIgnoringGauge{}
	routeGauge := newAggregateRouteGauge(gauge)
	first := RouteMetricsIdentity{Server: "first", RouteType: "configured"}
	second := RouteMetricsIdentity{Server: "second", RouteType: "configured"}

	routeGauge.Add(first, 1)
	assert.Equal(t, float64(1), gauge.value)
	routeGauge.Add(second, 1)
	assert.Equal(t, float64(2), gauge.value)
	routeGauge.Add(first, -1)
	assert.Equal(t, float64(1), gauge.value)
	routeGauge.Add(second, -1)
	assert.Zero(t, gauge.value)
}

// The InfluxDB gauges start over after each write, which must not affect the count of the
// connections that were already open.
func TestInfluxActiveGaugesAcrossWrites(t *testing.T) {
	configuredRoute := RouteMetricsIdentity{Server: "play.example.com", RouteType: "configured"}

	builder := &influxMetricsBuilder{config: &MetricsBackendConfig{}}
	metrics := builder.BuildConnectorMetrics()

	write := func() map[string]map[RouteMetricsIdentity]float64 {
		t.Helper()
		values := make(map[string]map[RouteMetricsIdentity]float64)
		require.NoError(t, builder.metrics.WriteTo(influxWriterFunc(func(bp influx.BatchPoints) error {
			for _, point := range bp.Points() {
				fields, err := point.Fields()
				require.NoError(t, err)
				tags := point.Tags()
				if values[point.Name()] == nil {
					values[point.Name()] = make(map[RouteMetricsIdentity]float64)
				}
				values[point.Name()][RouteMetricsIdentity{Server: tags["server_address"], RouteType: tags["route_type"]}] = fields["value"].(float64)
			}
			return nil
		})))
		return values
	}
	add := func(route RouteMetricsIdentity, delta int) {
		metrics.AddServerActiveConnections(route, delta)
		metrics.AddServerActivePlayers(route, delta)
	}
	requireWritten := func(expected map[RouteMetricsIdentity]float64) {
		t.Helper()
		require.Equal(t, map[string]map[RouteMetricsIdentity]float64{
			"mc_router_server_active_connections": expected,
			"mc_router_server_player_active":      expected,
		}, write())
	}

	add(configuredRoute, 1)
	add(configuredRoute, 1)
	add(defaultRouteMetricsIdentity, 1)
	requireWritten(map[RouteMetricsIdentity]float64{configuredRoute: 2, defaultRouteMetricsIdentity: 1})

	add(configuredRoute, -1)
	add(defaultRouteMetricsIdentity, -1)
	requireWritten(map[RouteMetricsIdentity]float64{configuredRoute: 1, defaultRouteMetricsIdentity: 0})

	add(configuredRoute, -1)
	requireWritten(map[RouteMetricsIdentity]float64{configuredRoute: 0})
}
