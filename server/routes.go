package server

import (
	"context"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// TODO make sure WakerFunc and SleeperFunc are guarded by ScalingTarget.StartScaling and EndScaling-
// WakerFunc is a function that wakes up a server and returns its address.
type WakerFunc func(ctx context.Context) (string, error)

// SleeperFunc is a function that puts a server to sleep.
type SleeperFunc func(ctx context.Context) error

// RouteOptions contains optional autoscaling callbacks and per-route settings.
// The zero value disables the callbacks and inherits the global settings.
type RouteOptions struct {
	Waker         WakerFunc
	Sleeper       SleeperFunc
	AsleepMOTD    string
	LoadingMOTD   string
	ProxyProtocol *bool
}

// The kinds of route that a connection can be attributed to in metrics
const (
	routeTypeConfigured = "configured"
	routeTypeDefault    = "default"
)

// RouteMetricsIdentity identifies a route in metrics. Each distinct identity adds time series,
// so it is only ever built from what the administrator configured.
type RouteMetricsIdentity struct {
	// Server is the external address of a configured route or "default" for the default route
	Server string
	// RouteType tells the default route from a configured route that is named "default"
	RouteType string
}

var defaultRouteMetricsIdentity = RouteMetricsIdentity{Server: "default", RouteType: routeTypeDefault}

var tcpShieldPattern = regexp.MustCompile("///.*")

// RouteFinder implementations find new routes in the system that can be tracked by a RoutesHandler
type RouteFinder interface {
	Start(ctx context.Context, handler RoutesHandler) error
	String() string
}

type RoutesHandler interface {
	CreateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions)
	// UpdateMapping atomically replaces the backend for an existing route without touching the
	// scale-down timer. Use this instead of RemoveMapping+CreateMapping when the server address
	// itself has not changed, so the timer bounce (cancel-on-remove, start-on-create) is avoided.
	// If backend is empty the timer is cancelled (container stopped externally).
	UpdateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions)
	SetDefaultRoute(backend string, scalingTarget ScalingTarget, options RouteOptions)
	RemoveDefaultRoute()
	// RemoveMapping requests that the serverAddress be removed from routes.
	// Returns true if the route existed.
	RemoveMapping(serverAddress string) bool
}

// RoutesListener receives route lifecycle notifications.
// Callbacks are invoked while the routes lock is held and must not synchronously call back into IRoutes.
type RoutesListener interface {
	// OnRouteAdded is called when a new route is added.
	OnRouteAdded(serverAddress string, backend string)
	// OnDefaultRouteSet is called when a default route is set.
	OnDefaultRouteSet(backend string)
	// OnRouteRemoved is called when a route is removed.
	OnRouteRemoved(serverAddress string)
	// OnDefaultRouteRemoved is called when a default route is removed (or un-set).
	OnDefaultRouteRemoved()
}

type IRoutes interface {
	RoutesHandler

	Reset()
	// FindBackendForServerAddress returns the host:port for the external server address, if registered.
	// Otherwise, an empty string is returned. Also returns the normalized version of the given serverAddress.
	// The 3rd value returned is the scalingTarget which indicates what endpoint to scale (may differ from backend when using proxy).
	// The 4th value returned is an (optional) "waker" function which a caller must invoke to wake up serverAddress.
	// The 5th value returned is an (optional) "sleeper" function which a caller must invoke to shut down serverAddress.
	// The 6th value is the selected route's PROXY override (nil inherits global settings),
	// captured under the same read lock as its backend and scaling callbacks.
	// The 7th value identifies the selected route in metrics, captured under that same lock.
	FindBackendForServerAddress(ctx context.Context, serverAddress string) (string, string, ScalingTarget, WakerFunc, SleeperFunc, *bool, RouteMetricsIdentity)
	HasRoute(serverAddress string) bool
	GetSleeper(scalingTarget ScalingTarget) SleeperFunc
	GetMappings() map[string]RouteConfig
	GetDefaultRoute() (string, ScalingTarget, WakerFunc, SleeperFunc)
	GetAsleepMOTD(serverAddress string) string
	GetLoadingMOTD(serverAddress string) string
	// GetProxyProtocol returns the override for the matching route, including default-route fallback.
	// nil means to inherit the global PROXY protocol settings.
	GetProxyProtocol(serverAddress string) *bool
	SetCountdownDeadline(serverAddress string, deadline time.Time)
	SimplifySRV(srvEnabled bool)
	// BulkRegister registers a set of static mappings, attaching the scaler's waker/sleeper pair. nil-safe: a nil scaler registers without autoscaling.
	// Reset must be called separately and previous to this if you want to clear existing mappings.
	BulkRegister(scaler *WebhookScaler, mappings map[string]RouteConfig)

	WithDownScaler(downScaler IDownScaler) IRoutes
	WithListener(listener RoutesListener) IRoutes
}

func NewRoutes(ctx context.Context) IRoutes {
	r := &routesImpl{
		ctx:      ctx,
		mappings: make(map[string]mapping),
	}
	return r
}

type mapping struct {
	backend           string
	waker             WakerFunc
	sleeper           SleeperFunc
	asleepMOTD        string
	loadingMOTD       string
	proxyProtocol     *bool
	scalingTarget     ScalingTarget // The endpoint to scale (may differ from backend when using proxy)
	countdownDeadline time.Time
}

type routesImpl struct {
	sync.RWMutex
	ctx             context.Context
	mappings        map[string]mapping // key is serverAddress
	defaultRoute    *mapping
	simplifySRV     bool
	downScaler      IDownScaler
	routesListeners []RoutesListener
}

// WithDownScaler sets the optional down scaler for the routes. The down scaler is used to scale down servers when they are no longer needed.
// TODO this is a code smell because it creates a circular dependency between routes and down scaler. The down scaler needs to know about the routes to scale down servers, but the routes also need to know about the down scaler to start scaling down servers when they are no longer needed. This should be refactored in the future.
func (r *routesImpl) WithDownScaler(downScaler IDownScaler) IRoutes {
	r.downScaler = downScaler
	return r
}

// WithListener adds a listener to the routes. The listener will be notified of route changes.
// It will also be notified of existing routes when added. This ensures listeners get a consistent and complete view of routes.
func (r *routesImpl) WithListener(listener RoutesListener) IRoutes {
	r.Lock()
	defer r.Unlock()

	r.routesListeners = append(r.routesListeners, listener)
	for server, backend := range r.mappings {
		listener.OnRouteAdded(server, backend.backend)
	}
	if r.defaultRoute != nil && r.defaultRoute.backend != "" {
		listener.OnDefaultRouteSet(r.defaultRoute.backend)
	}
	return r
}

func (r *routesImpl) Reset() {
	r.Lock()
	defer r.Unlock()

	for serverAddress := range r.mappings {
		for _, listener := range r.routesListeners {
			listener.OnRouteRemoved(serverAddress)
		}
	}

	r.mappings = make(map[string]mapping)
	r.defaultRoute = nil

	for _, listener := range r.routesListeners {
		listener.OnDefaultRouteRemoved()
	}

	if r.downScaler != nil {
		r.downScaler.Reset()
	}
}

func (r *routesImpl) hasRoutableRouteForScalingKeyLocked(key string) bool {
	for _, m := range r.mappings {
		if m.backend != "" && m.scalingTarget != nil && m.scalingTarget.ScalingKey() == key {
			return true
		}
	}
	if r.defaultRoute != nil && r.defaultRoute.backend != "" &&
		r.defaultRoute.scalingTarget != nil && r.defaultRoute.scalingTarget.ScalingKey() == key {
		return true
	}
	return false
}

func (r *routesImpl) SetDefaultRoute(backend string, scalingTarget ScalingTarget, options RouteOptions) {
	r.Lock()
	defer r.Unlock()
	scalingTarget = r.sharedTarget(scalingTarget)

	prev := r.defaultRoute
	r.defaultRoute = &mapping{
		backend:       backend,
		scalingTarget: scalingTarget,
		waker:         options.Waker,
		sleeper:       options.Sleeper,
		asleepMOTD:    options.AsleepMOTD,
		loadingMOTD:   options.LoadingMOTD,
		proxyProtocol: options.ProxyProtocol,
	}

	if r.downScaler != nil && prev != nil && prev.scalingTarget != nil {
		prevKey := prev.scalingTarget.ScalingKey()
		replacedOrCleared := backend == "" || scalingTarget == nil || prevKey != scalingTarget.ScalingKey()
		if replacedOrCleared && !r.hasRoutableRouteForScalingKeyLocked(prevKey) {
			r.downScaler.Cancel(prev.scalingTarget)
		}
	}

	logrus.WithFields(logrus.Fields{
		"backend": backend,
	}).Info("Using default route")

	for _, listener := range r.routesListeners {
		listener.OnDefaultRouteSet(backend)
	}

	// Trigger auto-scale down for default route on creation, same as CreateMapping.
	if r.downScaler != nil && scalingTarget != nil && scalingTarget.ScaleDownPolicy().pendingDiscovery {
		r.downScaler.Cancel(scalingTarget)
	} else if r.downScaler != nil && scalingTarget != nil && backend != "" {
		r.downScaler.Start(r.ctx, scalingTarget, r)
	}
}

func (r *routesImpl) GetDefaultRoute() (string, ScalingTarget, WakerFunc, SleeperFunc) {
	r.RLock()
	defer r.RUnlock()

	if r.defaultRoute == nil {
		return "", nil, nil, nil
	}
	return r.defaultRoute.backend, r.defaultRoute.scalingTarget, r.defaultRoute.waker, r.defaultRoute.sleeper
}

func (r *routesImpl) RemoveDefaultRoute() {
	r.Lock()
	defer r.Unlock()

	if r.defaultRoute == nil {
		return
	}

	target := r.defaultRoute.scalingTarget
	r.defaultRoute = nil

	if r.downScaler != nil && target != nil && !r.hasRoutableRouteForScalingKeyLocked(target.ScalingKey()) {
		r.downScaler.Cancel(target)
	}

	for _, listener := range r.routesListeners {
		listener.OnDefaultRouteRemoved()
	}
}

func formatMOTD(motd string, deadline time.Time) string {
	if !strings.Contains(motd, "{duration}") {
		return motd
	}
	if deadline.IsZero() {
		return strings.ReplaceAll(motd, "{duration}", "now")
	}
	now := time.Now()
	if now.Before(deadline) {
		remaining := deadline.Sub(now)
		durationStr := remaining.Round(time.Second).String()
		return strings.ReplaceAll(motd, "{duration}", durationStr)
	}
	return strings.ReplaceAll(motd, "{duration}", "now")
}

//goland:noinspection DuplicatedCode
func (r *routesImpl) GetAsleepMOTD(serverAddress string) string {
	r.RLock()
	defer r.RUnlock()

	if serverAddress == "" {
		if r.defaultRoute == nil {
			return ""
		}
		return formatMOTD(r.defaultRoute.asleepMOTD, r.defaultRoute.countdownDeadline)
	}

	serverAddress = r.normalizeServerAddress(serverAddress)
	if m, ok := r.mappings[serverAddress]; ok {
		return formatMOTD(m.asleepMOTD, m.countdownDeadline)
	}
	return ""
}

//goland:noinspection DuplicatedCode
func (r *routesImpl) GetLoadingMOTD(serverAddress string) string {
	r.RLock()
	defer r.RUnlock()

	if serverAddress == "" {
		if r.defaultRoute == nil {
			return ""
		}
		return formatMOTD(r.defaultRoute.loadingMOTD, r.defaultRoute.countdownDeadline)
	}

	serverAddress = r.normalizeServerAddress(serverAddress)
	if m, ok := r.mappings[serverAddress]; ok {
		return formatMOTD(m.loadingMOTD, m.countdownDeadline)
	}
	return ""
}

func (r *routesImpl) SetCountdownDeadline(serverAddress string, deadline time.Time) {
	r.Lock()
	defer r.Unlock()

	if serverAddress == "" {
		if r.defaultRoute != nil {
			r.defaultRoute.countdownDeadline = deadline
		}
		return
	}

	serverAddress = strings.ToLower(serverAddress)
	if m, ok := r.mappings[serverAddress]; ok {
		m.countdownDeadline = deadline
		r.mappings[serverAddress] = m
	}
}

func (r *routesImpl) GetProxyProtocol(serverAddress string) *bool {
	r.RLock()
	defer r.RUnlock()

	serverAddress = r.normalizeServerAddress(serverAddress)
	if m, ok := r.mappings[serverAddress]; ok {
		return m.proxyProtocol
	}
	if r.defaultRoute != nil {
		return r.defaultRoute.proxyProtocol
	}
	return nil
}

func (r *routesImpl) SimplifySRV(srvEnabled bool) {
	r.simplifySRV = srvEnabled
}

func (r *routesImpl) HasRoute(serverAddress string) bool {
	r.RLock()
	defer r.RUnlock()

	serverAddress = r.normalizeServerAddress(serverAddress)
	_, exists := r.mappings[serverAddress]
	return exists
}

// NormalizeServerAddress reduces a handshake server address to the form route keys use.
// Clients reaching the router via an SRV record send the SRV target as a fully qualified
// name with a trailing dot, so every lookup keyed by server address (routes, MOTDs and
// wake-in-progress tracking) must use the same normalized form.
func NormalizeServerAddress(serverAddress string) string {
	// Trim off Forge null-delimited address parts like \x00FML3\x00
	serverAddress = strings.Split(serverAddress, "\x00")[0]

	// Trim off infinity-filter backslash address parts like \\GUID\\CLIENT_IP...
	serverAddress = strings.Split(serverAddress, "\\")[0]

	// Since 26.4 the host field may carry URI-query-style properties, e.g.
	// "resolved.example.com?_o=mc.example.com:25565&_id=abc". When the client
	// followed an SRV record, "_o" holds the address the player typed, which is
	// what routes are keyed on.
	if host, query, found := strings.Cut(serverAddress, "?"); found {
		serverAddress = host
		if values, err := url.ParseQuery(query); err == nil {
			if origin := values.Get("_o"); origin != "" {
				if originHost, _, err := net.SplitHostPort(origin); err == nil {
					origin = originHost
				}
				serverAddress = origin
			}
		}
	}

	return strings.ToLower(
		// trim the root zone indicator, see https://en.wikipedia.org/wiki/Fully_qualified_domain_name
		strings.TrimSuffix(serverAddress, "."))
}

func (r *routesImpl) FindBackendForServerAddress(_ context.Context, serverAddress string) (string, string, ScalingTarget, WakerFunc, SleeperFunc, *bool, RouteMetricsIdentity) {
	r.RLock()
	defer r.RUnlock()

	serverAddress = r.normalizeServerAddress(serverAddress)

	logrus.WithFields(logrus.Fields{
		"serverAddress": serverAddress,
	}).Debug("Finding backend for server address")

	if r.mappings != nil {
		if mapping, exists := r.mappings[serverAddress]; exists {
			return mapping.backend, serverAddress, mapping.scalingTarget, mapping.waker, mapping.sleeper, mapping.proxyProtocol,
				RouteMetricsIdentity{Server: sanitizeUTF8(serverAddress), RouteType: routeTypeConfigured}
		}
	}
	if r.defaultRoute != nil {
		return r.defaultRoute.backend, serverAddress, r.defaultRoute.scalingTarget, r.defaultRoute.waker, r.defaultRoute.sleeper, r.defaultRoute.proxyProtocol,
			defaultRouteMetricsIdentity
	}
	return "", serverAddress, nil, nil, nil, nil, RouteMetricsIdentity{}
}

// normalizeServerAddress applies the same hostname rules to all route lookups.
// Caller must hold at least the read lock.
func (r *routesImpl) normalizeServerAddress(serverAddress string) string {
	serverAddress = NormalizeServerAddress(serverAddress)
	if r.simplifySRV {
		parts := strings.Split(serverAddress, ".")
		tcpIndex := -1
		for i, part := range parts {
			if part == "_tcp" {
				tcpIndex = i
				break
			}
		}
		if tcpIndex != -1 {
			parts = parts[tcpIndex+1:]
		}

		serverAddress = strings.Join(parts, ".")
	}

	// Strip suffix of TCP Shield
	return tcpShieldPattern.ReplaceAllString(serverAddress, "")
}

func (r *routesImpl) GetSleeper(scalingTarget ScalingTarget) SleeperFunc {
	if scalingTarget == nil {
		return nil
	}

	r.RLock()
	defer r.RUnlock()

	for _, m := range r.mappings {
		if m.scalingTarget != nil && m.scalingTarget.ScalingKey() == scalingTarget.ScalingKey() && m.sleeper != nil {
			return m.sleeper
		}
	}
	if r.defaultRoute != nil && r.defaultRoute.scalingTarget != nil && r.defaultRoute.scalingTarget.ScalingKey() == scalingTarget.ScalingKey() && r.defaultRoute.sleeper != nil {
		return r.defaultRoute.sleeper
	}
	return nil
}

func (r *routesImpl) GetMappings() map[string]RouteConfig {
	r.RLock()
	defer r.RUnlock()

	result := make(map[string]RouteConfig, len(r.mappings))
	for k, v := range r.mappings {
		result[k] = RouteConfig{Backend: v.backend, ProxyProtocol: v.proxyProtocol}
	}
	return result
}

func (r *routesImpl) RemoveMapping(serverAddress string) bool {
	r.Lock()
	defer r.Unlock()
	logrus.WithField("serverAddress", serverAddress).Info("Deleting route")

	serverAddress = strings.ToLower(serverAddress)
	if m, ok := r.mappings[serverAddress]; ok {
		delete(r.mappings, serverAddress)

		if r.downScaler != nil && m.scalingTarget != nil &&
			!r.hasRoutableRouteForScalingKeyLocked(m.scalingTarget.ScalingKey()) {
			r.downScaler.Cancel(m.scalingTarget)
		}

		for _, listener := range r.routesListeners {
			listener.OnRouteRemoved(serverAddress)
		}

		return true
	}

	return false
}

// sharedTarget returns the already-registered target with the same ScalingKey, if any,
// so that rebuilt targets (e.g. from a Service/container update) share the in-flight scaling flag.
// Caller must hold the write lock.
func (r *routesImpl) sharedTarget(scalingTarget ScalingTarget) ScalingTarget {
	if scalingTarget == nil {
		return nil
	}
	key := scalingTarget.ScalingKey()
	for _, m := range r.mappings {
		if m.scalingTarget != nil && m.scalingTarget.ScalingKey() == key {
			m.scalingTarget.SetScaleDownPolicy(scalingTarget.ScaleDownPolicy())
			return m.scalingTarget
		}
	}
	if r.defaultRoute != nil && r.defaultRoute.scalingTarget != nil && r.defaultRoute.scalingTarget.ScalingKey() == key {
		r.defaultRoute.scalingTarget.SetScaleDownPolicy(scalingTarget.ScaleDownPolicy())
		return r.defaultRoute.scalingTarget
	}
	return scalingTarget
}

func (r *routesImpl) CreateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions) {
	r.Lock()
	defer r.Unlock()

	serverAddress = strings.ToLower(serverAddress)
	// Capture the old state before sharedTarget updates the policy in place.
	// Completing discovery can start the idle timer even if the backend was already routable.
	previousPendingDiscovery := false
	if previous, ok := r.mappings[serverAddress]; ok && previous.scalingTarget != nil {
		previousPendingDiscovery = previous.scalingTarget.ScaleDownPolicy().pendingDiscovery
	}
	scalingTarget = r.sharedTarget(scalingTarget)

	logrus.WithFields(logrus.Fields{
		"serverAddress": serverAddress,
		"backend":       backend,
	}).Info("Created route mapping")
	previous, hasPrevious := r.mappings[serverAddress]
	r.mappings[serverAddress] = mapping{
		backend:       backend,
		scalingTarget: scalingTarget,
		waker:         options.Waker,
		sleeper:       options.Sleeper,
		asleepMOTD:    options.AsleepMOTD,
		loadingMOTD:   options.LoadingMOTD,
		proxyProtocol: options.ProxyProtocol,
	}

	for _, listener := range r.routesListeners {
		listener.OnRouteAdded(serverAddress, backend)
	}

	// Trigger auto-scale down when a mapping first makes a scaling target routable to ensure servers
	// are shut down if the router restarts. Re-registering an already-routable target must preserve
	// its timer state since an active connection may have cancelled the timer in the meantime.
	shouldStartDownTimer := scalingTarget != nil && (previousPendingDiscovery || !hasPrevious || previous.backend == "" || previous.scalingTarget == nil ||
		previous.scalingTarget.ScalingKey() != scalingTarget.ScalingKey())
	if r.downScaler != nil && scalingTarget != nil && scalingTarget.ScaleDownPolicy().pendingDiscovery {
		r.downScaler.Cancel(scalingTarget)
	} else if r.downScaler != nil && backend != "" && shouldStartDownTimer {
		r.downScaler.Start(r.ctx, scalingTarget, r)
	}
}

// UpdateMapping atomically replaces the backend for an existing route.
// It will also cancel the down scaler if backend is now "down" and start the down scaler timer
// if the backend is now routable but previous mapping entry wasn't, much like CreateMapping
func (r *routesImpl) UpdateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions) {
	r.Lock()
	defer r.Unlock()

	serverAddress = strings.ToLower(serverAddress)
	// Capture the old state before sharedTarget updates the policy in place.
	// Completing discovery can start the idle timer even if the backend was already routable.
	previousPendingDiscovery := false
	if previous, ok := r.mappings[serverAddress]; ok && previous.scalingTarget != nil {
		previousPendingDiscovery = previous.scalingTarget.ScaleDownPolicy().pendingDiscovery
	}
	scalingTarget = r.sharedTarget(scalingTarget)

	logrus.WithFields(logrus.Fields{
		"serverAddress": serverAddress,
		"backend":       backend,
	}).Info("Updated route mapping")
	prev, hasPrevious := r.mappings[serverAddress]
	r.mappings[serverAddress] = mapping{
		backend:       backend,
		scalingTarget: scalingTarget,
		waker:         options.Waker,
		sleeper:       options.Sleeper,
		asleepMOTD:    options.AsleepMOTD,
		loadingMOTD:   options.LoadingMOTD,
		proxyProtocol: options.ProxyProtocol,
	}

	for _, listener := range r.routesListeners {
		listener.OnRouteRemoved(serverAddress)
		listener.OnRouteAdded(serverAddress, backend)
	}

	if r.downScaler != nil && scalingTarget != nil {
		// Cancel the timer when the backend disappears (container stopped externally).
		if scalingTarget.ScaleDownPolicy().pendingDiscovery ||
			(backend == "" && !r.hasRoutableRouteForScalingKeyLocked(scalingTarget.ScalingKey())) {
			r.downScaler.Cancel(scalingTarget)
			// start timer on a backend transition from down/waking to ready
		} else if hasPrevious && (prev.backend == "" || previousPendingDiscovery) && !scalingTarget.IsScaling() {
			r.downScaler.Start(r.ctx, scalingTarget, r)
		}
	}
}

func (r *routesImpl) BulkRegister(scaler *WebhookScaler, mappings map[string]RouteConfig) {
	for k, v := range mappings {
		waker, sleeper, scalingTarget := scaler.routeFuncs(k, v.Backend)
		r.CreateMapping(k, v.Backend, scalingTarget, RouteOptions{Waker: waker, Sleeper: sleeper, ProxyProtocol: v.ProxyProtocol})
	}
}
