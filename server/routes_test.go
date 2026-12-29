package server

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func Test_routesImpl_FindBackendForServerAddress(t *testing.T) {
	type args struct {
		serverAddress string
	}
	type mapping struct {
		serverAddress string
		backend       string
	}
	tests := []struct {
		name    string
		mapping mapping
		args    args
		want    string
	}{
		{
			name: "typical",
			mapping: mapping{
				serverAddress: "typical.my.domain", backend: "backend:25565",
			},
			args: args{
				serverAddress: `typical.my.domain`,
			},
			want: "backend:25565",
		},
		{
			name: "forge",
			mapping: mapping{
				serverAddress: "forge.my.domain", backend: "backend:25566",
			},
			args: args{
				serverAddress: "forge.my.domain\x00FML2\x00",
			},
			want: "backend:25566",
		},
		{
			name: "root zone indicator",
			mapping: mapping{
				serverAddress: "my.domain", backend: "backend:25566",
			},
			args: args{
				serverAddress: "my.domain.",
			},
			want: "backend:25566",
		},
		{
			name: "root zone indicator and forge",
			mapping: mapping{
				serverAddress: "forge.my.domain", backend: "backend:25566",
			},
			args: args{
				serverAddress: "forge.my.domain.\x00FML2\x00",
			},
			want: "backend:25566",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRoutes(t.Context())

			r.CreateMapping(tt.mapping.serverAddress, tt.mapping.backend, nil, RouteOptions{})

			if got, server, _, _, _, _, _ := r.FindBackendForServerAddress(context.Background(), tt.args.serverAddress); got != tt.want {
				t.Errorf("routesImpl.FindBackendForServerAddress() = %v, want %v", got, tt.want)
			} else {
				assert.Equal(t, tt.mapping.serverAddress, server)
			}
		})
	}
}

type testingScalingTarget struct {
	ScalingIndicator
	name string
}

func TestingScalingTarget(name string) ScalingTarget {
	return &testingScalingTarget{name: name, ScalingIndicator: ScalingIndicator{scaling: &atomic.Bool{}}}
}

func (n *testingScalingTarget) String() string {
	if n == nil {
		return ""
	}
	return n.name
}

func (n *testingScalingTarget) ScalingKey() string {
	return n.name
}

func Test_routesImpl_ScaleKey(t *testing.T) {
	downScaler := NewDownScaler(false, 1*time.Second)

	addressProxy := "proxy:25577"
	targetProxy := TestingScalingTarget(addressProxy)
	target5 := TestingScalingTarget("10.0.0.5:25565")
	t.Run("scaleKey is set when provided", func(t *testing.T) {
		r := NewRoutes(t.Context())
		r.WithDownScaler(downScaler)
		r.CreateMapping("mc.example.com", addressProxy, target5, RouteOptions{})

		backend, _, scalingTarget, _, _, _, _ := r.FindBackendForServerAddress(context.Background(), "mc.example.com")
		assert.Equal(t, addressProxy, backend)
		assert.Equal(t, "10.0.0.5:25565", scalingTarget.ScalingKey())
	})

	t.Run("GetSleepers matches on scaleKey not backend", func(t *testing.T) {
		r := NewRoutes(t.Context())
		r.WithDownScaler(downScaler)
		called := false
		sleeper := func(ctx context.Context) error {
			called = true
			return nil
		}

		// Two routes with same proxy backend but different scaleKeys
		target1 := TestingScalingTarget("10.0.0.1:25565")
		r.CreateMapping("mc1.example.com", addressProxy, target1, RouteOptions{Sleeper: sleeper})
		target2 := TestingScalingTarget("10.0.0.2:25565")
		r.CreateMapping("mc2.example.com", addressProxy, target2, RouteOptions{})

		s := r.GetSleeper(target1)
		require.NotNil(t, s)
		// call the sleeper to ensure it's the one registered
		_ = s(context.Background())
		assert.True(t, called)

		// No sleeper for the second scaleKey since it has nil sleeper
		s = r.GetSleeper(target2)
		assert.Nil(t, s)

		// No sleeper when querying by proxy backend address
		s = r.GetSleeper(targetProxy)
		assert.Nil(t, s)
	})

	t.Run("default route scaleKey", func(t *testing.T) {
		r := NewRoutes(t.Context())
		r.WithDownScaler(downScaler)
		r.SetDefaultRoute(addressProxy, target5, RouteOptions{})

		backend, scalingTarget, _, _ := r.GetDefaultRoute()
		assert.Equal(t, addressProxy, backend)
		assert.Equal(t, target5.ScalingKey(), scalingTarget.ScalingKey())
	})

	t.Run("default route scaleKey defaults to backend", func(t *testing.T) {
		r := NewRoutes(t.Context())
		r.WithDownScaler(downScaler)
		r.SetDefaultRoute("backend:25565", nil, RouteOptions{})

		backend, scalingTarget, _, _ := r.GetDefaultRoute()
		assert.Equal(t, "backend:25565", backend)
		assert.Nil(t, scalingTarget)
	})
}

func Test_routesImpl_LoadingMOTD(t *testing.T) {
	r := NewRoutes(t.Context())
	r.CreateMapping("mc.example.com", "backend:25565", nil, RouteOptions{AsleepMOTD: "asleep", LoadingMOTD: "loading"})

	assert.Equal(t, "loading", r.GetLoadingMOTD("mc.example.com"))
	assert.Equal(t, "", r.GetLoadingMOTD("other.example.com"))

	r.SetDefaultRoute("default:25565", nil, RouteOptions{AsleepMOTD: "default asleep", LoadingMOTD: "default loading"})
	assert.Equal(t, "default loading", r.GetLoadingMOTD(""))
}

// HasRoute and the per-route MOTD lookups must normalize the address the same
// way FindBackendForServerAddress does, otherwise a status ping that arrives
// via an SRV record or TCP Shield finds its backend route but misses the
// route's MOTDs (and HasRoute reports no route at all).
func Test_routesImpl_LookupsNormalizeServerAddress(t *testing.T) {
	r := NewRoutes(t.Context())
	r.SimplifySRV(true)
	r.CreateMapping("mc.example.com", "", nil, RouteOptions{AsleepMOTD: "asleep", LoadingMOTD: "loading"})

	for _, host := range []string{
		"mc.example.com",
		"MC.Example.com.",
		"mc.example.com///shield",
		"_minecraft._tcp.mc.example.com",
	} {
		t.Run(host, func(t *testing.T) {
			assert.True(t, r.HasRoute(host))
			assert.Equal(t, "asleep", r.GetAsleepMOTD(host))
			assert.Equal(t, "loading", r.GetLoadingMOTD(host))
		})
	}
	assert.False(t, r.HasRoute("other.example.com"))
	assert.Equal(t, "", r.GetAsleepMOTD("other.example.com"))
}

type mockRoutesListener struct {
	mock.Mock
}

func (m *mockRoutesListener) OnRouteAdded(serverAddress string, backend string) {
	m.Called(serverAddress, backend)
}

func (m *mockRoutesListener) OnDefaultRouteSet(backend string) {
	m.Called(backend)
}

func (m *mockRoutesListener) OnRouteRemoved(serverAddress string) {
	m.Called(serverAddress)
}

func (m *mockRoutesListener) OnDefaultRouteRemoved() {
	m.Called()
}

func TestRoutesListener_OnRouteAdded(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnRouteAdded", "mc.example.com", "backend:25565").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)

	r.CreateMapping("mc.example.com", "backend:25565", nil, RouteOptions{AsleepMOTD: "asleep", LoadingMOTD: "loading"})

	listener.AssertCalled(t, "OnRouteAdded", "mc.example.com", "backend:25565")
}

func TestRoutesListener_OnRouteRemoved(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnRouteAdded", "mc.example.com", "backend:25565").Return()
	listener.On("OnRouteRemoved", "mc.example.com").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)
	r.WithDownScaler(NewDownScaler(false, 5*time.Second))

	r.CreateMapping("mc.example.com", "backend:25565", nil, RouteOptions{AsleepMOTD: "asleep", LoadingMOTD: "loading"})
	listener.AssertCalled(t, "OnRouteAdded", "mc.example.com", "backend:25565")

	r.RemoveMapping("mc.example.com")
	listener.AssertCalled(t, "OnRouteRemoved", "mc.example.com")
}

func TestRoutesListener_OnRouteRemoved_withoutDownScaler(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnRouteAdded", "mc.example.com", "backend:25565").Return()
	listener.On("OnRouteRemoved", "mc.example.com").Return()

	r := NewRoutes(t.Context()).
		WithListener(listener)
	r.WithDownScaler(nil)

	r.CreateMapping("mc.example.com", "backend:25565", TestingScalingTarget("mc.example.com"), RouteOptions{})

	assert.True(t, r.RemoveMapping("mc.example.com"))
	listener.AssertCalled(t, "OnRouteRemoved", "mc.example.com")
	assert.False(t, r.HasRoute("mc.example.com"))
}

func TestRoutesListener_OnDefaultRouteAdded(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnDefaultRouteSet", "default:25565").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)

	r.SetDefaultRoute("default:25565", nil, RouteOptions{})

	listener.AssertCalled(t, "OnDefaultRouteSet", "default:25565")
}

func TestRoutesListener_OnDefaultRouteRemoved_dueToReset(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnDefaultRouteSet", "default:25565").Return()
	listener.On("OnDefaultRouteRemoved").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)
	r.WithDownScaler(NewDownScaler(false, 5*time.Second))

	r.SetDefaultRoute("default:25565", nil, RouteOptions{})
	listener.AssertCalled(t, "OnDefaultRouteSet", "default:25565")

	r.Reset()
	listener.AssertCalled(t, "OnDefaultRouteRemoved")
}

func TestRoutesListener_OnDefaultRouteRemoved_dueToDeleteDefaultRoute(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnDefaultRouteSet", "default:25565").Return()
	listener.On("OnDefaultRouteRemoved").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)

	r.SetDefaultRoute("default:25565", nil, RouteOptions{})
	listener.AssertCalled(t, "OnDefaultRouteSet", "default:25565")

	r.RemoveDefaultRoute()
	listener.AssertCalled(t, "OnDefaultRouteRemoved")
}

func TestRoutesListener_MultipleListeners(t *testing.T) {
	listener1 := &mockRoutesListener{}
	listener2 := &mockRoutesListener{}
	listener1.On("OnRouteAdded", "mc.example.com", "backend:25565").Return()
	listener2.On("OnRouteAdded", "mc.example.com", "backend:25565").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener1).
		WithListener(listener2)

	r.CreateMapping("mc.example.com", "backend:25565", nil, RouteOptions{AsleepMOTD: "asleep", LoadingMOTD: "loading"})

	listener1.AssertCalled(t, "OnRouteAdded", "mc.example.com", "backend:25565")
	listener2.AssertCalled(t, "OnRouteAdded", "mc.example.com", "backend:25565")
}

func TestRoutesListener_ResetCallsOnRouteRemovedForAllRoutes(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnRouteAdded", mock.Anything, mock.Anything).Return()
	listener.On("OnRouteRemoved", mock.Anything).Return()
	listener.On("OnDefaultRouteRemoved").Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)
	r.WithDownScaler(NewDownScaler(false, 5*time.Second))

	r.CreateMapping("mc1.example.com", "backend:25565", nil, RouteOptions{})
	r.CreateMapping("mc2.example.com", "backend:25566", nil, RouteOptions{})
	r.CreateMapping("mc3.example.com", "backend:25567", nil, RouteOptions{})

	listener.AssertCalled(t, "OnRouteAdded", "mc1.example.com", "backend:25565")
	listener.AssertCalled(t, "OnRouteAdded", "mc2.example.com", "backend:25566")
	listener.AssertCalled(t, "OnRouteAdded", "mc3.example.com", "backend:25567")

	r.Reset()

	listener.AssertCalled(t, "OnRouteRemoved", "mc1.example.com")
	listener.AssertCalled(t, "OnRouteRemoved", "mc2.example.com")
	listener.AssertCalled(t, "OnRouteRemoved", "mc3.example.com")
}

func TestRoutesListener_DeleteNonExistentRouteDoesNotNotifyListener(t *testing.T) {
	listener := &mockRoutesListener{}
	listener.On("OnRouteRemoved", mock.Anything).Return()
	r := NewRoutes(t.Context()).
		WithListener(listener)
	r.WithDownScaler(NewDownScaler(false, 5*time.Second))

	deleted := r.RemoveMapping("nonexistent.example.com")
	assert.False(t, deleted)

	listener.AssertNotCalled(t, "OnRouteRemoved", "nonexistent.example.com")
}

func TestRoutesListener_NilListenersHandled(t *testing.T) {
	r := NewRoutes(t.Context())
	r.WithDownScaler(NewDownScaler(false, 5*time.Second))

	r.CreateMapping("mc.example.com", "backend:25565", nil, RouteOptions{})
	r.SetDefaultRoute("default:25565", nil, RouteOptions{})
	r.RemoveMapping("mc.example.com")
	r.Reset()
}

type MockRoutes struct {
	mock.Mock
}

func (m *MockRoutes) CreateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions) {
	m.MethodCalled("CreateMapping", serverAddress, backend, scalingTarget, options)
}

func (m *MockRoutes) UpdateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions) {
	m.MethodCalled("UpdateMapping", serverAddress, backend, scalingTarget, options)
}

func (m *MockRoutes) SetDefaultRoute(backend string, scalingTarget ScalingTarget, options RouteOptions) {
	m.MethodCalled("SetDefaultRoute", backend, scalingTarget, options)
}

func (m *MockRoutes) RemoveDefaultRoute() {
	m.MethodCalled("RemoveDefaultRoute")
}

func (m *MockRoutes) RemoveMapping(serverAddress string) bool {
	args := m.MethodCalled("RemoveMapping", serverAddress)
	return args.Bool(0)
}

func (m *MockRoutes) Reset() {
	m.MethodCalled("Reset")
}

func nillableScalingTarget(in interface{}) ScalingTarget {
	var scalingTarget ScalingTarget
	if in != nil {
		scalingTarget = in.(ScalingTarget)
	}
	return scalingTarget
}

func nillableWaker(in interface{}) WakerFunc {
	var waker WakerFunc
	if in != nil {
		waker = in.(WakerFunc)
	}
	return waker
}

func nillableSleeper(in interface{}) SleeperFunc {
	var sleeper SleeperFunc
	if in != nil {
		sleeper = in.(SleeperFunc)
	}
	return sleeper
}

func (m *MockRoutes) FindBackendForServerAddress(ctx context.Context, serverAddress string) (string, string, ScalingTarget, WakerFunc, SleeperFunc, *bool, RouteMetricsIdentity) {
	args := m.MethodCalled("FindBackendForServerAddress", ctx, serverAddress)

	override, _ := args.Get(5).(*bool)
	return args.String(0), args.String(1), nillableScalingTarget(args.Get(2)), nillableWaker(args.Get(3)), nillableSleeper(args.Get(4)), override, args.Get(6).(RouteMetricsIdentity)
}

func (m *MockRoutes) HasRoute(serverAddress string) bool {
	args := m.MethodCalled("HasRoute", serverAddress)
	return args.Bool(0)
}

func (m *MockRoutes) GetSleeper(scalingTarget ScalingTarget) SleeperFunc {
	args := m.MethodCalled("GetSleeper", scalingTarget)
	return args.Get(0).(SleeperFunc)
}

func (m *MockRoutes) GetMappings() map[string]RouteConfig {
	args := m.MethodCalled("GetMappings")
	return args.Get(0).(map[string]RouteConfig)
}

func (m *MockRoutes) GetDefaultRoute() (string, ScalingTarget, WakerFunc, SleeperFunc) {
	args := m.MethodCalled("GetDefaultRoute")
	return args.String(0), args.Get(1).(ScalingTarget), args.Get(2).(WakerFunc), args.Get(3).(SleeperFunc)
}

func (m *MockRoutes) GetAsleepMOTD(serverAddress string) string {
	args := m.MethodCalled("GetAsleepMOTD", serverAddress)
	return args.String(0)
}

func (m *MockRoutes) GetLoadingMOTD(serverAddress string) string {
	args := m.MethodCalled("GetLoadingMOTD", serverAddress)
	return args.String(0)
}

func (m *MockRoutes) GetProxyProtocol(serverAddress string) *bool {
	args := m.MethodCalled("GetProxyProtocol", serverAddress)
	if args.Get(0) == nil {
		return nil
	}
	return args.Get(0).(*bool)
}

func (m *MockRoutes) SetCountdownDeadline(serverAddress string, deadline time.Time) {
	m.MethodCalled("SetCountdownDeadline", serverAddress, deadline)
}

func (m *MockRoutes) SimplifySRV(srvEnabled bool) {
	m.MethodCalled("SimplifySRV", srvEnabled)
}

func (m *MockRoutes) BulkRegister(scaler *WebhookScaler, mappings map[string]RouteConfig) {
	m.MethodCalled("BulkRegister", scaler, mappings)
}

func (m *MockRoutes) WithDownScaler(downScaler IDownScaler) IRoutes {
	args := m.MethodCalled("WithDownScaler", downScaler)
	return args.Get(0).(IRoutes)
}

func (m *MockRoutes) WithListener(listener RoutesListener) IRoutes {
	args := m.MethodCalled("WithListener", listener)
	return args.Get(0).(IRoutes)
}

func Test_routesImpl_GetDefaultRouteWithoutDefaultRoute(t *testing.T) {
	// A fresh instance (no config file read, no default route set yet) must
	// not panic when the routes config loader saves on the first API route
	// creation (#603).
	routes := NewRoutes(context.Background())

	backend, scalingTarget, waker, sleeper := routes.GetDefaultRoute()
	assert.Empty(t, backend)
	assert.Nil(t, scalingTarget)
	assert.Nil(t, waker)
	assert.Nil(t, sleeper)
}

func Test_routesImpl_SetCountdownDeadlineWithoutDefaultRoute(t *testing.T) {
	routes := NewRoutes(context.Background())

	require.NotPanics(t, func() {
		routes.SetCountdownDeadline("", time.Now().Add(time.Minute))
	})
}

func TestNormalizeServerAddress(t *testing.T) {
	for input, expected := range map[string]string{
		"mc.example.com":                           "mc.example.com",
		"MC.Example.com.":                          "mc.example.com",
		"mc.example.com.\x00FML3\x00":              "mc.example.com",
		"mc.example.com\\\\GUID\\\\1.2.3":          "mc.example.com",
		"":                                         "",
		"mc.example.com?key1=value2&key2":          "mc.example.com",
		"mc.example.com?_id=abc":                   "mc.example.com",
		"node.example.net?_o=mc.example.com:25565": "mc.example.com",
		"node.example.net?_o=MC.Example.com.:25565&_id=x": "mc.example.com",
		"node.example.net?_o=mc.example.com":              "mc.example.com",
		"mc.example.com?_id=abc\x00FML3\x00":              "mc.example.com",
	} {
		assert.Equal(t, expected, NormalizeServerAddress(input), "input %q", input)
	}
}

func Test_routesImpl_ReusesScalingTargetByKey(t *testing.T) {
	r := NewRoutes(t.Context())
	first := TestingScalingTarget("ns:svc")
	r.CreateMapping("a.example.com", "10.0.0.1:25565", first, RouteOptions{})
	require.True(t, first.StartScaling())

	rebuilt := TestingScalingTarget("ns:svc")
	r.UpdateMapping("a.example.com", "10.0.0.1:25565", rebuilt, RouteOptions{})
	r.CreateMapping("b.example.com", "10.0.0.1:25565", TestingScalingTarget("ns:svc"), RouteOptions{})

	for _, host := range []string{"a.example.com", "b.example.com"} {
		_, _, st, _, _, _, _ := r.FindBackendForServerAddress(context.Background(), host)
		assert.Same(t, first, st, host)
		assert.False(t, st.StartScaling(), host)
	}
}

type mockDownScaler struct {
	mock.Mock
}

func (m *mockDownScaler) Reset() {
	m.Called()
}

func (m *mockDownScaler) Start(ctx context.Context, scalingTarget ScalingTarget, routes IRoutes) {
	m.Called(ctx, scalingTarget, routes)
}

func (m *mockDownScaler) Cancel(scalingTarget ScalingTarget) {
	m.Called(scalingTarget)
}

func (m *mockDownScaler) ConnectionOpened(scalingTarget ScalingTarget) {
	m.Called(scalingTarget)
}

func (m *mockDownScaler) ConnectionClosed(scalingTarget ScalingTarget) {
	m.Called(scalingTarget)
}

func (m *mockDownScaler) HandleContextDone(ctx context.Context) {
	m.Called(ctx)
}

func Test_routesImpl_RemoveDefaultRoute(t *testing.T) {
	waker := func(context.Context) (string, error) { return "default:25565", nil }
	sleeper := func(context.Context) error { return nil }
	proxyProto := true
	opts := RouteOptions{
		Waker:         waker,
		Sleeper:       sleeper,
		AsleepMOTD:    "asleep",
		LoadingMOTD:   "loading",
		ProxyProtocol: &proxyProto,
	}

	t.Run("clears route and cancels unshared down-scaler", func(t *testing.T) {
		ds := &mockDownScaler{}
		target := TestingScalingTarget("default-target")
		ds.On("Start", mock.Anything, target, mock.Anything).Return().Once()
		ds.On("Cancel", target).Return().Once()

		listener := &mockRoutesListener{}
		listener.On("OnDefaultRouteSet", "default:25565").Return().Once()
		listener.On("OnDefaultRouteRemoved").Return().Once()

		r := NewRoutes(t.Context()).WithListener(listener)
		r.WithDownScaler(ds)

		r.SetDefaultRoute("default:25565", target, opts)
		r.RemoveDefaultRoute()
		// Second removal must be a no-op once defaultRoute is cleared.
		r.RemoveDefaultRoute()

		ds.AssertExpectations(t)
		listener.AssertExpectations(t)

		backend, scalingTarget, gotWaker, gotSleeper := r.GetDefaultRoute()
		assert.Empty(t, backend)
		assert.Nil(t, scalingTarget)
		assert.Nil(t, gotWaker)
		assert.Nil(t, gotSleeper)
		assert.Nil(t, r.GetSleeper(target))
		assert.Nil(t, r.GetProxyProtocol(""))
		assert.Empty(t, r.GetAsleepMOTD(""))
		assert.Empty(t, r.GetLoadingMOTD(""))

		resolved, _, _, _, _, _, _ := r.FindBackendForServerAddress(t.Context(), "unknown.example.com")
		assert.Empty(t, resolved)
	})

	t.Run("preserves down-scaler when named mapping shares scaling target", func(t *testing.T) {
		ds := &mockDownScaler{}
		target := TestingScalingTarget("shared-swarm-service")
		ds.On("Start", mock.Anything, target, mock.Anything).Return()

		r := NewRoutes(t.Context())
		r.WithDownScaler(ds)

		r.CreateMapping("mc.example.com", "backend:25565", target, opts)
		r.SetDefaultRoute("backend:25565", target, opts)

		r.RemoveDefaultRoute()

		ds.AssertNotCalled(t, "Cancel", mock.Anything)
		backend, _, _, _ := r.GetDefaultRoute()
		assert.Empty(t, backend)
		assert.True(t, r.HasRoute("mc.example.com"))
	})

	t.Run("preserves down-scaler when default route shares removed mapping target", func(t *testing.T) {
		ds := &mockDownScaler{}
		target := TestingScalingTarget("shared-route-target")
		ds.On("Start", mock.Anything, target, mock.Anything).Return().Twice()
		ds.On("Cancel", target).Return().Once()

		r := NewRoutes(t.Context())
		r.WithDownScaler(ds)

		r.CreateMapping("mc.example.com", "mapping:25565", target, opts)
		r.SetDefaultRoute("default:25565", target, opts)

		require.True(t, r.RemoveMapping("mc.example.com"))
		ds.AssertNotCalled(t, "Cancel", target)

		r.RemoveDefaultRoute()

		ds.AssertExpectations(t)
	})

	t.Run("does not panic with enabled down-scaler and nil scaling target", func(t *testing.T) {
		r := NewRoutes(t.Context())
		r.WithDownScaler(NewDownScaler(true, time.Minute))

		r.SetDefaultRoute("default:25565", nil, RouteOptions{})
		require.NotPanics(t, func() {
			r.RemoveDefaultRoute()
		})

		backend, _, _, _ := r.GetDefaultRoute()
		assert.Empty(t, backend)
	})

	t.Run("SetDefaultRoute cancels replaced unshared scaling target", func(t *testing.T) {
		ds := &mockDownScaler{}
		oldTarget := TestingScalingTarget("old-default")
		newTarget := TestingScalingTarget("new-default")
		ds.On("Start", mock.Anything, oldTarget, mock.Anything).Return().Once()
		ds.On("Cancel", oldTarget).Return().Once()
		ds.On("Start", mock.Anything, newTarget, mock.Anything).Return().Once()

		r := NewRoutes(t.Context())
		r.WithDownScaler(ds)

		r.SetDefaultRoute("old:25565", oldTarget, opts)
		r.SetDefaultRoute("new:25565", newTarget, opts)

		ds.AssertExpectations(t)
	})
}

func Test_routesImpl_ResetClearsDefaultRoute(t *testing.T) {
	ds := &mockDownScaler{}
	target := TestingScalingTarget("default-target")
	ds.On("Start", mock.Anything, target, mock.Anything).Return().Once()
	ds.On("Reset").Return().Once()

	listener := &mockRoutesListener{}
	listener.On("OnDefaultRouteSet", "default:25565").Return().Once()
	listener.On("OnDefaultRouteRemoved").Return().Once()

	waker := func(context.Context) (string, error) { return "default:25565", nil }
	sleeper := func(context.Context) error { return nil }
	proxyProto := true

	r := NewRoutes(t.Context()).WithListener(listener)
	r.WithDownScaler(ds)
	r.SetDefaultRoute("default:25565", target, RouteOptions{
		Waker:         waker,
		Sleeper:       sleeper,
		AsleepMOTD:    "asleep",
		LoadingMOTD:   "loading",
		ProxyProtocol: &proxyProto,
	})

	r.Reset()
	// Subsequent RemoveDefaultRoute must be a no-op once Reset cleared defaultRoute.
	r.RemoveDefaultRoute()

	ds.AssertExpectations(t)
	listener.AssertExpectations(t)

	backend, scalingTarget, gotWaker, gotSleeper := r.GetDefaultRoute()
	assert.Empty(t, backend)
	assert.Nil(t, scalingTarget)
	assert.Nil(t, gotWaker)
	assert.Nil(t, gotSleeper)
	assert.Nil(t, r.GetSleeper(target))
	assert.Nil(t, r.GetProxyProtocol(""))
	assert.Empty(t, r.GetAsleepMOTD(""))
	assert.Empty(t, r.GetLoadingMOTD(""))

	resolved, _, _, _, _, _, _ := r.FindBackendForServerAddress(t.Context(), "unknown.example.com")
	assert.Empty(t, resolved)
}

func Test_routesImpl_GetDefaultRouteConcurrentAccess(t *testing.T) {
	origOut := logrus.StandardLogger().Out
	logrus.SetOutput(io.Discard)
	t.Cleanup(func() { logrus.SetOutput(origOut) })

	r := NewRoutes(t.Context())
	target := TestingScalingTarget("default-target")
	opts := RouteOptions{
		Waker:   func(context.Context) (string, error) { return "default:25565", nil },
		Sleeper: func(context.Context) error { return nil },
	}

	start := make(chan struct{})
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(done)
		<-start
		for i := range 100 {
			r.SetDefaultRoute("default:25565", target, opts)
			if i%2 == 0 {
				r.RemoveDefaultRoute()
			} else {
				r.Reset()
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for {
			select {
			case <-done:
				return
			default:
				backend, st, waker, sleeper := r.GetDefaultRoute()
				if backend == "" {
					assert.Nil(t, st)
					assert.Nil(t, waker)
					assert.Nil(t, sleeper)
				} else {
					assert.Equal(t, "default:25565", backend)
					assert.Equal(t, target, st)
					assert.NotNil(t, waker)
					assert.NotNil(t, sleeper)
				}
			}
		}
	}()
	close(start)
	wg.Wait()
}
