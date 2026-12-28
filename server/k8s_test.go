package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apps "k8s.io/api/apps/v1"
	autoscaling "k8s.io/api/autoscaling/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

type MockedRoutesHandler struct {
	mock.Mock
	routes         map[string]string
	defaultBackend string
}

func (m *MockedRoutesHandler) GetBackendForServer(server string) string {
	backend, exists := m.routes[server]
	if exists {
		return backend
	} else {
		return m.defaultBackend
	}
}

func (m *MockedRoutesHandler) CreateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions) {
	m.MethodCalled("CreateMapping", serverAddress, backend, scalingTarget, options)
	if m.routes == nil {
		m.routes = make(map[string]string)
	}
	m.routes[serverAddress] = backend
}

func (m *MockedRoutesHandler) SetDefaultRoute(backend string, scalingTarget ScalingTarget, options RouteOptions) {
	m.MethodCalled("SetDefaultRoute", backend, scalingTarget, options)
	if m.routes == nil {
		m.routes = make(map[string]string)
	}
	m.defaultBackend = backend
}

func (m *MockedRoutesHandler) RemoveDefaultRoute() {
	m.MethodCalled("RemoveDefaultRoute")
	m.defaultBackend = ""
}

func (m *MockedRoutesHandler) GetAsleepMOTD(serverAddress string) string {
	args := m.MethodCalled("GetAsleepMOTD", serverAddress)
	return args.String(0)
}

func (m *MockedRoutesHandler) RemoveMapping(serverAddress string) bool {
	args := m.MethodCalled("RemoveMapping", serverAddress)
	if m.routes == nil {
		m.routes = make(map[string]string)
	}
	delete(m.routes, serverAddress)
	return args.Bool(0)
}

func (m *MockedRoutesHandler) UpdateMapping(serverAddress string, backend string, scalingTarget ScalingTarget, options RouteOptions) {
	m.MethodCalled("UpdateMapping", serverAddress, backend, scalingTarget, options)
	if m.routes == nil {
		m.routes = make(map[string]string)
	}
	m.routes[serverAddress] = backend
}

func TestK8sWatcherImpl_handleAddThenUpdate(t *testing.T) {
	type scenario struct {
		server  string
		backend string
	}
	type svcAndScenarios struct {
		svc       string
		scenarios []scenario
	}
	tests := []struct {
		name    string
		initial svcAndScenarios
		update  svcAndScenarios
	}{
		{
			name: "a to b",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: ""},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: ""},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
		{
			name: "a to a,b",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: ""},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com,b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
		{
			name: "a,b to b",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com,b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: ""},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
		{
			name: "comma with spaces",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com, b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: ""},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
		{
			name: "newline separated",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com\nb.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: ""},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
		{
			name: "mixed comma and newline with spaces",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com, \nb.com,  c.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
					{server: "c.com", backend: "1.1.1.1:25565"},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: ""},
					{server: "b.com", backend: "1.1.1.1:25565"},
					{server: "c.com", backend: ""},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			routesHandler := setupRoutesHandlerMock()

			watcher := &K8sWatcher{
				routesHandler: routesHandler,
			}
			watcher.initDiscoveryMaps()
			initialSvc := v1.Service{}
			err := json.Unmarshal([]byte(test.initial.svc), &initialSvc)
			require.NoError(t, err)

			watcher.handleAdd(&initialSvc)
			for _, s := range test.initial.scenarios {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "initial: given=%s", s.server)
			}

			updatedSvc := v1.Service{}
			err = json.Unmarshal([]byte(test.update.svc), &updatedSvc)
			require.NoError(t, err)

			watcher.handleUpdate(&initialSvc, &updatedSvc)
			for _, s := range test.update.scenarios {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "update: given=%s", s.server)
			}
		})
	}
}

func TestK8sWatcherImpl_handleAddThenDelete(t *testing.T) {
	type scenario struct {
		server  string
		backend string
	}
	type svcAndScenarios struct {
		svc       string
		scenarios []scenario
	}
	tests := []struct {
		name    string
		initial svcAndScenarios
		// non-empty `backend` in this case means the server is expected to be deleted
		delete []scenario
	}{
		{
			name: "single",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: ""},
				},
			},
			delete: []scenario{
				{server: "a.com", backend: ""},
				{server: "b.com", backend: ""},
			},
		},
		{
			name: "multi",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com,b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
			delete: []scenario{
				{server: "a.com", backend: ""},
				{server: "b.com", backend: ""},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			routesHandler := setupRoutesHandlerMock()

			watcher := &K8sWatcher{
				routesHandler: routesHandler,
			}
			watcher.initDiscoveryMaps()
			initialSvc := v1.Service{}
			err := json.Unmarshal([]byte(test.initial.svc), &initialSvc)
			require.NoError(t, err)

			watcher.handleAdd(&initialSvc)
			for _, s := range test.initial.scenarios {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "initial: given=%s", s.server)
			}

			watcher.handleDelete(&initialSvc)
			for _, s := range test.delete {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "update: given=%s", s.server)
			}
		})
	}
}

func TestK8s_externalName(t *testing.T) {
	type scenario struct {
		server  string
		backend string
	}
	type svcAndScenarios struct {
		svc       string
		scenarios []scenario
	}
	tests := []struct {
		name    string
		initial svcAndScenarios
		update  svcAndScenarios
	}{
		{
			name: "typeChange",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com"}}, "spec":{"type":"ExternalName", "externalName": "mc-server.com"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "mc-server.com:25565"},
					{server: "b.com", backend: ""},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: ""},
				},
			},
		},
		{
			name: "typeAndServerChange",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com"}}, "spec":{"type":"ExternalName", "externalName": "mc-server.com"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "mc-server.com:25565"},
					{server: "b.com", backend: ""},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "b.com"}}, "spec":{"clusterIP": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: ""},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
		{
			name: "externalNameChange",
			initial: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com,b.com"}}, "spec":{"type":"ExternalName", "externalName": "mc-server.com"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "mc-server.com:25565"},
					{server: "b.com", backend: "mc-server.com:25565"},
				},
			},
			update: svcAndScenarios{
				svc: ` {"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "a.com,b.com"}}, "spec":{"type":"ExternalName", "externalName": "1.1.1.1"}}`,
				scenarios: []scenario{
					{server: "a.com", backend: "1.1.1.1:25565"},
					{server: "b.com", backend: "1.1.1.1:25565"},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			routesHandler := setupRoutesHandlerMock()
			watcher := &K8sWatcher{
				routesHandler: routesHandler,
			}
			watcher.initDiscoveryMaps()
			initialSvc := v1.Service{}
			err := json.Unmarshal([]byte(test.initial.svc), &initialSvc)
			require.NoError(t, err)

			watcher.handleAdd(&initialSvc)
			for _, s := range test.initial.scenarios {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "initial: given=%s", s.server)
			}

			updatedSvc := v1.Service{}
			err = json.Unmarshal([]byte(test.update.svc), &updatedSvc)
			require.NoError(t, err)

			watcher.handleUpdate(&initialSvc, &updatedSvc)
			for _, s := range test.update.scenarios {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "update: given=%s", s.server)
			}
		})
	}
}

func TestK8s_deleteHandlesTombstones(t *testing.T) {
	const key = "default/mc"
	newSvc := func(annotation string) *v1.Service {
		return &v1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   "default",
				Name:        "mc",
				Annotations: map[string]string{annotation: "a.com"},
			},
			Spec: v1.ServiceSpec{ClusterIP: "1.1.1.1"},
		}
	}
	routed := newSvc(AnnotationExternalServerName)
	defaultSvc := newSvc(AnnotationDefaultServer)

	tests := []struct {
		name      string
		svc       *v1.Service
		wrap      func(obj any) any
		wantGone  bool
		server    string
		isDefault bool
	}{
		{name: "route direct", svc: routed, wrap: func(o any) any { return o }, wantGone: true, server: "a.com"},
		{name: "route tombstone", svc: routed, wrap: func(o any) any { return cache.DeletedFinalStateUnknown{Key: key, Obj: o} }, wantGone: true, server: "a.com"},
		{name: "default direct", svc: defaultSvc, wrap: func(o any) any { return o }, wantGone: true, server: "other.com", isDefault: true},
		{name: "default tombstone", svc: defaultSvc, wrap: func(o any) any { return cache.DeletedFinalStateUnknown{Key: key, Obj: o} }, wantGone: true, server: "other.com", isDefault: true},
		{name: "malformed tombstone is ignored", svc: routed, wrap: func(any) any { return cache.DeletedFinalStateUnknown{Key: key, Obj: "bogus"} }, server: "a.com"},
		{name: "nil tombstone object is ignored", svc: routed, wrap: func(any) any { return cache.DeletedFinalStateUnknown{Key: key} }, server: "a.com"},
		{name: "unexpected type is ignored", svc: routed, wrap: func(any) any { return 42 }, server: "a.com"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			routesHandler := setupRoutesHandlerMock()
			watcher := &K8sWatcher{routesHandler: routesHandler}
			watcher.initDiscoveryMaps()

			watcher.handleAdd(test.svc)
			require.Equal(t, "1.1.1.1:25565", routesHandler.GetBackendForServer(test.server))

			assert.NotPanics(t, func() { watcher.handleDelete(test.wrap(test.svc)) })

			if test.wantGone {
				assert.Empty(t, routesHandler.GetBackendForServer(test.server))
				if test.isDefault {
					routesHandler.AssertCalled(t, "RemoveDefaultRoute")
				}
			} else {
				assert.Equal(t, "1.1.1.1:25565", routesHandler.GetBackendForServer(test.server))
			}
		})
	}
}

func TestK8s_deleteStatefulSetHandlesTombstones(t *testing.T) {
	sts := statefulSetIn("team-a", "survival-a", "survival")
	tests := []struct {
		name       string
		obj        any
		wantMapped bool
	}{
		{name: "direct", obj: sts},
		{name: "tombstone", obj: cache.DeletedFinalStateUnknown{Key: "team-a/survival-a", Obj: sts}},
		{name: "malformed tombstone", obj: cache.DeletedFinalStateUnknown{Key: "team-a/survival-a", Obj: "bogus"}, wantMapped: true},
		{name: "nil tombstone object", obj: cache.DeletedFinalStateUnknown{Key: "team-a/survival-a"}, wantMapped: true},
		{name: "unexpected type", obj: 42, wantMapped: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			watcher := &K8sWatcher{
				autoScaleUp: true,
			}
			watcher.initDiscoveryMaps()
			watcher.handleAddStatefulSet()(sts)
			_, exists := watcher.statefulSetForService("team-a", "survival")
			require.True(t, exists)

			assert.NotPanics(t, func() { watcher.handleDeleteStatefulSet()(test.obj) })

			_, exists = watcher.statefulSetForService("team-a", "survival")
			assert.Equal(t, test.wantMapped, exists)
		})
	}
}

func TestK8s_proxyServerName(t *testing.T) {
	type scenario struct {
		server  string
		backend string
	}
	tests := []struct {
		name      string
		svc       string
		scenarios []scenario
	}{
		{
			name: "proxy routes to proxy address",
			svc:  `{"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com", "mc-router.itzg.me/proxyServerName": "velocity-proxy:25577"}}, "spec":{"clusterIP": "10.0.0.5"}}`,
			scenarios: []scenario{
				{server: "mc.example.com", backend: "velocity-proxy:25577"},
			},
		},
		{
			name: "proxy without port gets default 25565",
			svc:  `{"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com", "mc-router.itzg.me/proxyServerName": "velocity-proxy"}}, "spec":{"clusterIP": "10.0.0.5"}}`,
			scenarios: []scenario{
				{server: "mc.example.com", backend: "velocity-proxy:25565"},
			},
		},
		{
			name: "no proxy annotation routes to ClusterIP",
			svc:  `{"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com"}}, "spec":{"clusterIP": "10.0.0.5"}}`,
			scenarios: []scenario{
				{server: "mc.example.com", backend: "10.0.0.5:25565"},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			routesHandler := setupRoutesHandlerMock()
			watcher := &K8sWatcher{
				routesHandler: routesHandler,
			}
			watcher.initDiscoveryMaps()
			svc := v1.Service{}
			err := json.Unmarshal([]byte(test.svc), &svc)
			require.NoError(t, err)

			watcher.handleAdd(&svc)
			for _, s := range test.scenarios {
				backend := routesHandler.GetBackendForServer(s.server)
				assert.Equal(t, s.backend, backend, "given=%s", s.server)
			}
		})
	}
}

func TestK8s_proxyServerNameScaleEndpoint(t *testing.T) {
	routesHandler := setupRoutesHandlerMock()
	watcher := &K8sWatcher{
		routesHandler: routesHandler,
	}
	watcher.initDiscoveryMaps()

	svc := v1.Service{}
	err := json.Unmarshal([]byte(`{"metadata": {"name": "mc-example", "namespace": "default", "annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com", "mc-router.itzg.me/proxyServerName": "velocity:25577"}}, "spec":{"clusterIP": "10.0.0.5"}}`), &svc)
	require.NoError(t, err)

	watcher.handleAdd(&svc)

	// Verify CreateMapping was called with the correct scaleKey (original endpoint)
	routesHandler.AssertCalled(t, "CreateMapping", "mc.example.com", "velocity:25577", mock.MatchedBy(func(target ScalingTarget) bool {
		return target.ScalingKey() == NewK8sScalingTarget("default", "mc-example").ScalingKey()
	}), mock.Anything)
}

func setupRoutesHandlerMock() *MockedRoutesHandler {
	routesHandler := new(MockedRoutesHandler)
	routesHandler.On("CreateMapping", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return()
	routesHandler.On("RemoveMapping", mock.Anything).Return(true)
	routesHandler.On("UpdateMapping", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return()
	routesHandler.On("SetDefaultRoute", mock.Anything, mock.Anything, mock.Anything).Return()
	routesHandler.On("RemoveDefaultRoute").Return()
	routesHandler.On("GetAsleepMOTD", mock.Anything).Return("")
	return routesHandler
}

func TestK8s_proxyServerNameUpdate(t *testing.T) {
	routesHandler := setupRoutesHandlerMock()
	watcher := &K8sWatcher{
		routesHandler: routesHandler,
	}
	watcher.initDiscoveryMaps()

	// Start with proxy
	initialSvc := v1.Service{}
	err := json.Unmarshal([]byte(`{"metadata": {"name": "mc-example", "annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com", "mc-router.itzg.me/proxyServerName": "velocity:25577"}}, "spec":{"clusterIP": "10.0.0.5"}}`), &initialSvc)
	require.NoError(t, err)

	watcher.handleAdd(&initialSvc)
	assert.Equal(t, "velocity:25577", routesHandler.GetBackendForServer("mc.example.com"))

	// Update to remove proxy
	updatedSvc := v1.Service{}
	err = json.Unmarshal([]byte(`{"metadata": {"annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com"}}, "spec":{"clusterIP": "10.0.0.5"}}`), &updatedSvc)
	require.NoError(t, err)

	watcher.handleUpdate(&initialSvc, &updatedSvc)
	assert.Equal(t, "10.0.0.5:25565", routesHandler.GetBackendForServer("mc.example.com"))
}

func TestK8s_autoScaleWithoutProxy(t *testing.T) {
	routesHandler := setupRoutesHandlerMock()
	watcher := &K8sWatcher{
		autoScaleUp:   true,
		autoScaleDown: true,
		routesHandler: routesHandler,
	}
	watcher.initDiscoveryMaps()

	// Service WITHOUT proxyServerName but WITH autoScaleUp/Down annotations
	svc := v1.Service{}
	err := json.Unmarshal([]byte(`{"metadata": {"name": "atm-10", "namespace": "default", "annotations": {"mc-router.itzg.me/externalServerName": "atm-10.example.com", "mc-router.itzg.me/autoScaleUp": "true", "mc-router.itzg.me/autoScaleDown": "true"}}, "spec":{"clusterIP": "10.0.0.10"}}`), &svc)
	require.NoError(t, err)

	watcher.handleAdd(&svc)

	// Verify routes to ClusterIP (not proxy)
	assert.Equal(t, "10.0.0.10:25565", routesHandler.GetBackendForServer("atm-10.example.com"))

	// CRITICAL: Verify scaleKey is set to the service endpoint (not empty)
	// This ensures auto-scaling targets the correct StatefulSet
	routesHandler.AssertCalled(t, "CreateMapping", "atm-10.example.com", "10.0.0.10:25565", mock.MatchedBy(func(target ScalingTarget) bool {
		return target.ScalingKey() == NewK8sScalingTarget("default", "atm-10").ScalingKey()
	}), mock.Anything)
}

func TestBuildK8sWaker_NilScaleUp(t *testing.T) {
	waker := buildK8sWaker("10.0.0.1:25565", nil, 60*time.Second)
	assert.Nil(t, waker, "buildK8sWaker should return nil when scaleUp is nil")
}

func TestBuildK8sWaker_WaitsForEndpoint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func(ln net.Listener) {
		err := ln.Close()
		assert.NoError(t, err)
	}(ln)

	endpoint := ln.Addr().String()

	scaleUpCalled := false
	scaleUp := func(ctx context.Context) error {
		scaleUpCalled = true
		return nil
	}

	waker := buildK8sWaker(endpoint, scaleUp, 60*time.Second)
	require.NotNil(t, waker)

	result, err := waker(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, endpoint, result)
	assert.True(t, scaleUpCalled, "scaleUp should have been called")
}

func TestBuildK8sWaker_ScaleUpError(t *testing.T) {
	scaleUp := func(ctx context.Context) error {
		return fmt.Errorf("scale up failed")
	}

	endpoint := "10.0.0.1:25565"
	waker := buildK8sWaker(endpoint, scaleUp, 60*time.Second)
	require.NotNil(t, waker)

	_, err := waker(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "scale up failed")
}

func TestBuildK8sWaker_ContextCancellation(t *testing.T) {
	scaleUp := func(ctx context.Context) error {
		return nil
	}

	endpoint := "192.0.2.1:65534"
	waker := buildK8sWaker(endpoint, scaleUp, 60*time.Second)
	require.NotNil(t, waker)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err := waker(ctx)
	assert.Error(t, err, "waker should return error when context is cancelled")
}

func TestK8s_motdAnnotations(t *testing.T) {
	routesHandler := setupRoutesHandlerMock()
	watcher := &K8sWatcher{
		autoScaleUp:   true,
		routesHandler: routesHandler,
	}
	watcher.initDiscoveryMaps()

	svc := v1.Service{}
	err := json.Unmarshal([]byte(`{"metadata": {"name": "mc-example", "namespace": "default", "annotations": {"mc-router.itzg.me/externalServerName": "mc.example.com", "mc-router.itzg.me/autoScaleUp": "true", "mc-router.itzg.me/autoScaleAsleepMOTD": "Server is sleeping", "mc-router.itzg.me/autoScaleLoadingMOTD": "Server is starting"}}, "spec":{"clusterIP": "10.0.0.5"}}`), &svc)
	require.NoError(t, err)

	watcher.handleAdd(&svc)

	routesHandler.AssertCalled(t, "CreateMapping", "mc.example.com", "10.0.0.5:25565", mock.MatchedBy(func(target ScalingTarget) bool {
		return target.ScalingKey() == NewK8sScalingTarget("default", "mc-example").ScalingKey()
	}), mock.MatchedBy(func(options RouteOptions) bool {
		return options.AsleepMOTD == "Server is sleeping" && options.LoadingMOTD == "Server is starting"
	}))
}

func statefulSetIn(namespace string, name string, serviceName string) *apps.StatefulSet {
	return &apps.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       apps.StatefulSetSpec{ServiceName: serviceName},
	}
}

// Services of the same name in different namespaces are separate backends, each governing the
// StatefulSet in its own namespace.
func TestK8s_statefulSetMappingIsNamespaced(t *testing.T) {
	watcher := &K8sWatcher{
		autoScaleUp: true,
	}
	watcher.initDiscoveryMaps()

	watcher.handleAddStatefulSet()(statefulSetIn("team-a", "survival-a", "survival"))
	watcher.handleAddStatefulSet()(statefulSetIn("team-b", "survival-b", "survival"))

	name, exists := watcher.statefulSetForService("team-a", "survival")
	assert.True(t, exists)
	assert.Equal(t, "survival-a", name)
	name, exists = watcher.statefulSetForService("team-b", "survival")
	assert.True(t, exists)
	assert.Equal(t, "survival-b", name)

	watcher.handleUpdateStatefulSet()(
		statefulSetIn("team-b", "survival-b", "survival"),
		statefulSetIn("team-b", "survival-b", "creative"))

	name, exists = watcher.statefulSetForService("team-a", "survival")
	assert.True(t, exists, "updating a StatefulSet must not drop another namespace's mapping")
	assert.Equal(t, "survival-a", name)
	_, exists = watcher.statefulSetForService("team-b", "survival")
	assert.False(t, exists)

	watcher.handleAddStatefulSet()(statefulSetIn("team-b", "survival-b2", "survival"))
	watcher.handleDeleteStatefulSet()(statefulSetIn("team-b", "survival-b2", "survival"))

	name, exists = watcher.statefulSetForService("team-a", "survival")
	assert.True(t, exists, "deleting a StatefulSet must not drop another namespace's mapping")
	assert.Equal(t, "survival-a", name)
	_, exists = watcher.statefulSetForService("team-b", "survival")
	assert.False(t, exists)
}

// Waking a Service scales the StatefulSet of its own namespace, also when a Service of the same
// name exists in another namespace.
func TestK8s_scaleUpTargetsStatefulSetInServiceNamespace(t *testing.T) {
	clientset := fake.NewClientset()
	clientset.PrependReactor("get", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "scale" {
			return false, nil, nil
		}
		return true, &autoscaling.Scale{Status: autoscaling.ScaleStatus{Replicas: 0}}, nil
	})
	type patched struct{ namespace, name, patch string }
	var patches []patched
	clientset.PrependReactor("patch", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patch := action.(k8stesting.PatchAction)
		patches = append(patches, patched{patch.GetNamespace(), patch.GetName(), string(patch.GetPatch())})
		return true, &apps.StatefulSet{}, nil
	})

	watcher := &K8sWatcher{
		autoScaleUp: true,
		clientset:   clientset,
	}
	watcher.initDiscoveryMaps()
	watcher.handleAddStatefulSet()(statefulSetIn("team-a", "survival-a", "survival"))
	// Registered later, so it would win in a mapping keyed by the Service name alone
	watcher.handleAddStatefulSet()(statefulSetIn("team-b", "survival-b", "survival"))

	service := &v1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "survival"}}
	scaleUp := watcher.buildScaleFunction(service, 0, 1)
	require.NotNil(t, scaleUp)
	require.NoError(t, scaleUp(t.Context()))

	assert.Equal(t, []patched{{"team-a", "survival-a", `{"spec":{"replicas":1}}`}}, patches)
}
