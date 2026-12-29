package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-kit/kit/metrics"

	kitlogrus "github.com/go-kit/kit/log/logrus"
	discardMetrics "github.com/go-kit/kit/metrics/discard"
	expvarMetrics "github.com/go-kit/kit/metrics/expvar"
	kitinflux "github.com/go-kit/kit/metrics/influx"
	prometheusMetrics "github.com/go-kit/kit/metrics/prometheus"
	influx "github.com/influxdata/influxdb1-client/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/sirupsen/logrus"
)

type MetricsBuilder interface {
	BuildConnectorMetrics() ConnectorMetrics
	Start(ctx context.Context) error
}

const (
	MetricsBackendExpvar     = "expvar"
	MetricsBackendPrometheus = "prometheus"
	MetricsBackendInfluxDB   = "influxdb"
	MetricsBackendDiscard    = "discard"
)

type MetricsBackendConfig struct {
	Influxdb struct {
		Interval        time.Duration     `default:"1m"`
		Tags            map[string]string `usage:"any extra tags to be included with all reported metrics"`
		Addr            string
		Username        string
		Password        string
		Database        string
		RetentionPolicy string
	}
}

// NewMetricsBuilder creates a new MetricsBuilder based on the specified backend.
// If the backend is not recognized, a discard builder is returned.
// config can be nil if the backend is not influxdb.
func NewMetricsBuilder(backend string, config *MetricsBackendConfig) MetricsBuilder {
	switch strings.ToLower(backend) {
	case MetricsBackendExpvar:
		return &expvarMetricsBuilder{}
	case MetricsBackendPrometheus:
		return &prometheusMetricsBuilder{}
	case MetricsBackendInfluxDB:
		return &influxMetricsBuilder{config: config}
	case MetricsBackendDiscard:
		return &discardMetricsBuilder{}
	default:
		return &discardMetricsBuilder{}
	}
}

type expvarMetricsBuilder struct {
}

func (b expvarMetricsBuilder) Start(ctx context.Context) error {
	// nothing needed
	return nil
}

// ConnectorMetrics reports the activity of the connector. Every distinct label value adds a time
// series that is kept until restart, so values provided by clients must never be passed as one.
type ConnectorMetrics interface {
	IncrementErrors(errorType string)
	AddBytesTransmitted(amount int64)
	IncrementConnectionsFrontend()
	IncrementConnectionsBackend(route RouteMetricsIdentity)
	SetActiveConnections(count int32)
	AddServerActivePlayers(route RouteMetricsIdentity, delta int)
	IncrementServerLogins(route RouteMetricsIdentity)
	AddServerActiveConnections(route RouteMetricsIdentity, delta int)
	SetRateLimitAvailable(value int64)
	// IncrementWakeHolds counts a login held while its backend wakes up reaching the given
	// event, which is one of the wakeHold constants
	IncrementWakeHolds(event string)
}

// The events of a login held while its backend wakes up, each counted by a wake_hold_ metric
const (
	wakeHoldStarted   = "started"
	wakeHoldConnected = "connected"
	wakeHoldGaveUp    = "gave_up"
	wakeHoldExpired   = "expired"
)

var wakeHoldEventHelp = map[string]string{
	wakeHoldStarted:   "The total number of logins held while their backend wakes up",
	wakeHoldConnected: "The total number of held logins connected to their woken backend",
	wakeHoldGaveUp:    "The total number of held logins whose client disconnected before the backend was ready",
	wakeHoldExpired:   "The total number of held logins disconnected because the backend was not ready in time",
}

// counterCreator creates the counter of an event that is counted by the metric of the given name
type counterCreator func(event string, name string) metrics.Counter

// buildWakeHoldCounters creates the counter of each wake hold event from its metric name
func buildWakeHoldCounters(newCounter counterCreator) map[string]metrics.Counter {
	counters := make(map[string]metrics.Counter, len(wakeHoldEventHelp))
	for event := range wakeHoldEventHelp {
		counters[event] = newCounter(event, "wake_hold_"+event)
	}
	return counters
}

// routeGauge publishes absolute values because InfluxDB gauges forget their value after every
// write. Backends without label support can publish the aggregate across routes instead.
type routeGauge struct {
	mu        sync.Mutex
	gauge     metrics.Gauge
	counts    map[RouteMetricsIdentity]int
	total     int
	aggregate bool
}

func newRouteGauge(gauge metrics.Gauge) *routeGauge {
	return &routeGauge{gauge: gauge, counts: make(map[RouteMetricsIdentity]int)}
}

func newAggregateRouteGauge(gauge metrics.Gauge) *routeGauge {
	return &routeGauge{gauge: gauge, aggregate: true}
}

func (g *routeGauge) Add(route RouteMetricsIdentity, delta int) {
	// also held while publishing, so that values are published in the order they were counted
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.aggregate {
		g.total += delta
		g.gauge.Set(float64(g.total))
		return
	}

	count := g.counts[route] + delta
	if count == 0 {
		delete(g.counts, route)
	} else {
		g.counts[route] = count
	}
	g.gauge.With("server_address", route.Server, "route_type", route.RouteType).Set(float64(count))
}

type goKitConnectorMetrics struct {
	errorsCounter           metrics.Counter
	bytesTransmitted        metrics.Counter
	connectionsFrontend     metrics.Counter
	connectionsBackend      metrics.Counter
	activeConnections       metrics.Gauge
	serverActivePlayer      *routeGauge
	serverLogins            metrics.Counter
	serverActiveConnections *routeGauge
	rateLimitAvailable      metrics.Gauge
	wakeHolds               map[string]metrics.Counter
}

func (cm *goKitConnectorMetrics) IncrementErrors(errorType string) {
	cm.errorsCounter.With("type", errorType).Add(1)
}

func (cm *goKitConnectorMetrics) AddBytesTransmitted(amount int64) {
	cm.bytesTransmitted.Add(float64(amount))
}

func (cm *goKitConnectorMetrics) IncrementConnectionsFrontend() {
	cm.connectionsFrontend.Add(1)
}

// IncrementConnectionsBackend increments the counter of backend connections for the given route
func (cm *goKitConnectorMetrics) IncrementConnectionsBackend(route RouteMetricsIdentity) {
	cm.connectionsBackend.With("host", route.Server, "route_type", route.RouteType).Add(1)
}

func (cm *goKitConnectorMetrics) SetActiveConnections(count int32) {
	cm.activeConnections.Set(float64(count))
}

// AddServerActivePlayers adjusts the count of active players for the given route
func (cm *goKitConnectorMetrics) AddServerActivePlayers(route RouteMetricsIdentity, delta int) {
	cm.serverActivePlayer.Add(route, delta)
}

// IncrementServerLogins increments the count of player logins for the given route
func (cm *goKitConnectorMetrics) IncrementServerLogins(route RouteMetricsIdentity) {
	cm.serverLogins.With("server_address", route.Server, "route_type", route.RouteType).Add(1)
}

// AddServerActiveConnections adjusts the count of active connections for the given route
func (cm *goKitConnectorMetrics) AddServerActiveConnections(route RouteMetricsIdentity, delta int) {
	cm.serverActiveConnections.Add(route, delta)
}

func (cm *goKitConnectorMetrics) SetRateLimitAvailable(value int64) {
	cm.rateLimitAvailable.Set(float64(value))
}

func (cm *goKitConnectorMetrics) IncrementWakeHolds(event string) {
	if counter, ok := cm.wakeHolds[event]; ok {
		counter.Add(1)
	}
}

func (b expvarMetricsBuilder) BuildConnectorMetrics() ConnectorMetrics {
	c := expvarMetrics.NewCounter("connections")
	return &goKitConnectorMetrics{
		errorsCounter:           expvarMetrics.NewCounter("errors").With("subsystem", "connector"),
		bytesTransmitted:        expvarMetrics.NewCounter("bytes"),
		connectionsFrontend:     c,
		connectionsBackend:      c,
		activeConnections:       expvarMetrics.NewGauge("active_connections"),
		serverActivePlayer:      newAggregateRouteGauge(expvarMetrics.NewGauge("server_active_player")),
		serverLogins:            expvarMetrics.NewCounter("server_logins"),
		serverActiveConnections: newAggregateRouteGauge(expvarMetrics.NewGauge("server_active_connections")),
		rateLimitAvailable:      expvarMetrics.NewGauge("rate_limit_available"),
		wakeHolds: buildWakeHoldCounters(func(_ string, name string) metrics.Counter {
			return expvarMetrics.NewCounter(name)
		}),
	}
}

type discardMetricsBuilder struct {
}

func (b discardMetricsBuilder) Start(ctx context.Context) error {
	// nothing needed
	return nil
}

func (b discardMetricsBuilder) BuildConnectorMetrics() ConnectorMetrics {
	return &goKitConnectorMetrics{
		errorsCounter:           discardMetrics.NewCounter(),
		bytesTransmitted:        discardMetrics.NewCounter(),
		connectionsFrontend:     discardMetrics.NewCounter(),
		connectionsBackend:      discardMetrics.NewCounter(),
		activeConnections:       discardMetrics.NewGauge(),
		serverActivePlayer:      newRouteGauge(discardMetrics.NewGauge()),
		serverLogins:            discardMetrics.NewCounter(),
		serverActiveConnections: newRouteGauge(discardMetrics.NewGauge()),
		rateLimitAvailable:      discardMetrics.NewGauge(),
		wakeHolds: buildWakeHoldCounters(func(string, string) metrics.Counter {
			return discardMetrics.NewCounter()
		}),
	}
}

type influxMetricsBuilder struct {
	config  *MetricsBackendConfig
	metrics *kitinflux.Influx
}

func (b *influxMetricsBuilder) Start(ctx context.Context) error {
	influxConfig := &b.config.Influxdb
	if influxConfig.Addr == "" {
		return errors.New("influx addr is required")
	}

	ticker := time.NewTicker(influxConfig.Interval)
	client, err := influx.NewHTTPClient(influx.HTTPConfig{
		Addr:     influxConfig.Addr,
		Username: influxConfig.Username,
		Password: influxConfig.Password,
	})
	if err != nil {
		return fmt.Errorf("failed to create influx http client: %w", err)
	}
	context.AfterFunc(ctx, func() {
		_ = client.Close()
	})

	go b.metrics.WriteLoop(ctx, ticker.C, client)

	logrus.WithField("addr", influxConfig.Addr).
		Debug("reporting metrics to influxdb")

	logrus.Warn("InfluxDB support within mc-router is going to be removed in the future. Refer to https://github.com/itzg/mc-router/issues/615")

	return nil
}

func (b *influxMetricsBuilder) BuildConnectorMetrics() ConnectorMetrics {
	influxConfig := &b.config.Influxdb

	influxClient := kitinflux.New(influxConfig.Tags, influx.BatchPointsConfig{
		Database:        influxConfig.Database,
		RetentionPolicy: influxConfig.RetentionPolicy,
	}, kitlogrus.NewLogger(logrus.StandardLogger()))

	b.metrics = influxClient

	c := influxClient.NewCounter("mc_router_connections")
	return &goKitConnectorMetrics{
		errorsCounter:           influxClient.NewCounter("mc_router_errors"),
		bytesTransmitted:        influxClient.NewCounter("mc_router_transmitted_bytes"),
		connectionsFrontend:     c.With("side", "frontend"),
		connectionsBackend:      c.With("side", "backend"),
		activeConnections:       influxClient.NewGauge("mc_router_connections_active"),
		serverActivePlayer:      newRouteGauge(influxClient.NewGauge("mc_router_server_player_active")),
		serverLogins:            influxClient.NewCounter("mc_router_server_logins"),
		serverActiveConnections: newRouteGauge(influxClient.NewGauge("mc_router_server_active_connections")),
		rateLimitAvailable:      influxClient.NewGauge("mc_router_rate_limit_available"),
		wakeHolds: buildWakeHoldCounters(func(_ string, name string) metrics.Counter {
			return influxClient.NewCounter("mc_router_" + name)
		}),
	}
}

type prometheusMetricsBuilder struct {
}

var pcv *prometheusMetrics.Counter

func (b prometheusMetricsBuilder) Start(ctx context.Context) error {

	// nothing needed
	return nil
}

func (b prometheusMetricsBuilder) BuildConnectorMetrics() ConnectorMetrics {
	pcv = prometheusMetrics.NewCounter(promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "mc_router",
		Name:      "errors",
		Help:      "The total number of errors",
	}, []string{"type"}))
	return &goKitConnectorMetrics{
		errorsCounter: pcv,
		bytesTransmitted: prometheusMetrics.NewCounter(promauto.NewCounterVec(prometheus.CounterOpts{
			Namespace: "mc_router",
			Name:      "bytes",
			Help:      "The total number of bytes transmitted",
		}, nil)),
		connectionsFrontend: prometheusMetrics.NewCounter(promauto.NewCounterVec(prometheus.CounterOpts{
			Namespace:   "mc_router",
			Subsystem:   "frontend",
			Name:        "connections",
			Help:        "The total number of connections",
			ConstLabels: prometheus.Labels{"side": "frontend"},
		}, nil)),
		connectionsBackend: prometheusMetrics.NewCounter(promauto.NewCounterVec(prometheus.CounterOpts{
			Namespace:   "mc_router",
			Subsystem:   "backend",
			Name:        "connections",
			Help:        "The total number of backend connections",
			ConstLabels: prometheus.Labels{"side": "backend"},
		}, []string{"host", "route_type"})),
		activeConnections: prometheusMetrics.NewGauge(promauto.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "mc_router",
			Name:      "active_connections",
			Help:      "The number of active connections",
		}, nil)),
		serverActivePlayer: newRouteGauge(prometheusMetrics.NewGauge(promauto.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "mc_router",
			Name:      "server_active_player",
			Help:      "The number of active players per server",
		}, []string{"server_address", "route_type"}))),
		serverLogins: prometheusMetrics.NewCounter(promauto.NewCounterVec(prometheus.CounterOpts{
			Namespace: "mc_router",
			Name:      "server_logins",
			Help:      "The total number of player logins per server",
		}, []string{"server_address", "route_type"})),
		serverActiveConnections: newRouteGauge(prometheusMetrics.NewGauge(promauto.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "mc_router",
			Name:      "server_active_connections",
			Help:      "The number of active connections per server",
		}, []string{"server_address", "route_type"}))),
		rateLimitAvailable: prometheusMetrics.NewGauge(promauto.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "mc_router",
			Name:      "rate_limit_available",
			Help:      "The number of available tokens in the rate limit bucket",
		}, nil)),
		wakeHolds: buildWakeHoldCounters(func(event string, name string) metrics.Counter {
			return prometheusMetrics.NewCounter(promauto.NewCounterVec(prometheus.CounterOpts{
				Namespace: "mc_router",
				Name:      name,
				Help:      wakeHoldEventHelp[event],
			}, nil))
		}),
	}
}
