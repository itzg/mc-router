package server

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itzg/mc-router/server/internal/discoveryconfig"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	AnnotationProxyProtocol        = "mc-router.itzg.me/proxyProtocol"
	AnnotationExternalServerName   = "mc-router.itzg.me/externalServerName"
	AnnotationDefaultServer        = "mc-router.itzg.me/defaultServer"
	AnnotationAutoScaleUp          = "mc-router.itzg.me/autoScaleUp"
	AnnotationAutoScaleDownAfter   = "mc-router.itzg.me/autoScaleDownAfter"
	AnnotationAutoScaleDown        = "mc-router.itzg.me/autoScaleDown"
	AnnotationProxyServerName      = "mc-router.itzg.me/proxyServerName"
	AnnotationAutoScaleAsleepMOTD  = "mc-router.itzg.me/autoScaleAsleepMOTD"
	AnnotationAutoScaleLoadingMOTD = "mc-router.itzg.me/autoScaleLoadingMOTD"
	AnnotationAutoScaleWaitTimeout = "mc-router.itzg.me/autoScaleWaitTimeout"
)

// K8sWatcher is a RouteFinder that can find routes from kubernetes services.
// It also watches for stateful sets to auto-scale up/down, if enabled.
type K8sWatcher struct {
	sync.RWMutex
	config        *rest.Config
	autoScaleUp   bool
	autoScaleDown bool
	namespace     string
	// svcToSts maps a namespaced Service to its StatefulSet name in the same namespace.
	svcToSts map[types.NamespacedName]string
	// Policy is keyed by the StatefulSet being scaled, not its Service/hostname.
	statefulSetPolicies map[types.NamespacedName]ScaleDownPolicy
	services            map[types.NamespacedName]*core.Service
	// Serialize informer reconciliation; never hold RWMutex while calling routes.
	reconcileMu   sync.Mutex
	routesHandler RoutesHandler
	clientset     kubernetes.Interface
}

func NewK8sWatcherInCluster() (*K8sWatcher, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.Wrap(err, "Unable to load in-cluster config")
	}

	return &K8sWatcher{
		config: config,
	}, nil
}

func NewK8sWatcherWithConfig(kubeConfigFile string) (*K8sWatcher, error) {
	config, err := clientcmd.BuildConfigFromFlags("", kubeConfigFile)
	if err != nil {
		return nil, errors.Wrap(err, "Could not load kube config file")
	}

	return &K8sWatcher{
		config: config,
	}, nil
}

func (w *K8sWatcher) WithAutoScale(autoScaleUp bool, autoScaleDown bool) *K8sWatcher {
	w.autoScaleUp = autoScaleUp
	w.autoScaleDown = autoScaleDown
	return w
}

func (w *K8sWatcher) WithNamespace(namespace string) *K8sWatcher {
	w.namespace = namespace
	return w
}

func (w *K8sWatcher) String() string {
	return "k8s"
}

func (w *K8sWatcher) initDiscoveryMaps() {
	w.svcToSts = make(map[types.NamespacedName]string)
	w.statefulSetPolicies = make(map[types.NamespacedName]ScaleDownPolicy)
	w.services = make(map[types.NamespacedName]*core.Service)
}

func (w *K8sWatcher) Start(ctx context.Context, handler RoutesHandler) error {
	w.routesHandler = handler
	clientset, err := kubernetes.NewForConfig(w.config)
	if err != nil {
		return errors.Wrap(err, "Could not create kube clientset")
	}
	w.clientset = clientset

	w.initDiscoveryMaps()

	_, serviceController := cache.NewInformerWithOptions(cache.InformerOptions{
		ListerWatcher: cache.NewListWatchFromClient(
			clientset.CoreV1().RESTClient(),
			string(core.ResourceServices),
			w.namespace,
			fields.Everything(),
		),
		ObjectType: &core.Service{},
		Handler: cache.ResourceEventHandlerFuncs{
			AddFunc:    w.handleAdd,
			DeleteFunc: w.handleDelete,
			UpdateFunc: w.handleUpdate,
		},
	})
	logrus.Debug("Starting service informer")
	go serviceController.RunWithContext(ctx)

	if w.autoScaleUp || w.autoScaleDown {
		_, statefulSetController := cache.NewInformerWithOptions(cache.InformerOptions{
			ListerWatcher: cache.NewListWatchFromClient(
				clientset.AppsV1().RESTClient(),
				"statefulSets",
				w.namespace,
				fields.Everything(),
			),
			ObjectType: &apps.StatefulSet{},
			Handler: cache.ResourceEventHandlerFuncs{
				AddFunc:    w.handleAddStatefulSet(),
				DeleteFunc: w.handleDeleteStatefulSet(),
				UpdateFunc: w.handleUpdateStatefulSet(),
			},
		})

		logrus.Debug("Starting stateful set informer")
		go statefulSetController.RunWithContext(ctx)
	}

	logrus.Info("Monitoring Kubernetes for Minecraft services")
	return nil
}

func (w *K8sWatcher) handleAddStatefulSet() func(obj any) {
	return func(obj any) {
		statefulSet, ok := obj.(*apps.StatefulSet)
		if !ok {
			return
		}
		w.reconcileMu.Lock()
		defer w.reconcileMu.Unlock()
		logrus.WithField("statefulSet", infoForSts(statefulSet)).Debug("ADD")
		w.updateStatefulSetPolicy(nil, statefulSet)
		w.refreshServicePolicy(serviceKeyOf(statefulSet))
	}
}

func (w *K8sWatcher) handleUpdateStatefulSet() func(oldObj any, newObj any) {
	return func(oldObj, newObj any) {
		oldSet, oldOK := oldObj.(*apps.StatefulSet)
		newSet, newOK := newObj.(*apps.StatefulSet)
		if !oldOK || !newOK {
			return
		}
		logrus.WithFields(logrus.Fields{"old": infoForSts(oldSet), "new": infoForSts(newSet)}).
			Debug("UPDATE")
		oldValue, oldPresent := oldSet.Annotations[AnnotationAutoScaleDownAfter]
		newValue, newPresent := newSet.Annotations[AnnotationAutoScaleDownAfter]
		if oldSet.Name == newSet.Name && serviceKeyOf(oldSet) == serviceKeyOf(newSet) &&
			oldValue == newValue && oldPresent == newPresent {
			// Replica/status changes do not change timeout ownership or policy.
			return
		}
		w.reconcileMu.Lock()
		defer w.reconcileMu.Unlock()
		w.updateStatefulSetPolicy(oldSet, newSet)
		oldKey, newKey := serviceKeyOf(oldSet), serviceKeyOf(newSet)
		if oldKey != newKey {
			w.refreshServicePolicy(oldKey)
		}
		w.refreshServicePolicy(newKey)
	}
}

// updateStatefulSetPolicy reads only the new timeout here. Existing scaling
// enablement and routing annotations remain on Services for compatibility.
func (w *K8sWatcher) updateStatefulSetPolicy(previous, statefulSet *apps.StatefulSet) {
	policy := ScaleDownPolicy{}
	if statefulSet != nil {
		if value, exists := statefulSet.Annotations[AnnotationAutoScaleDownAfter]; exists {
			duration, err := discoveryconfig.ParsePositiveDuration(value)
			if err != nil {
				logrus.
					WithError(err).
					WithField("statefulSet", statefulSet.Name).
					WithField("namespace", statefulSet.Namespace).
					WithField("annotation", AnnotationAutoScaleDownAfter).
					WithField("value", value).
					Warn("Invalid scale-down delay annotation, inheriting global setting")
			} else {
				policy.delay = duration
			}
		}
	}
	w.Lock()
	defer w.Unlock()
	// Keep association replacement atomic for concurrent scaling callbacks.
	if previous != nil {
		key := serviceKeyOf(previous)
		if w.svcToSts[key] == previous.Name {
			delete(w.svcToSts, key)
		}
		delete(w.statefulSetPolicies, types.NamespacedName{Namespace: previous.Namespace, Name: previous.Name})
	}
	if statefulSet != nil {
		w.svcToSts[serviceKeyOf(statefulSet)] = statefulSet.Name
		w.statefulSetPolicies[types.NamespacedName{Namespace: statefulSet.Namespace, Name: statefulSet.Name}] = policy
	}
}

func (w *K8sWatcher) scaleDownPolicyForService(service *core.Service) ScaleDownPolicy {
	w.RLock()
	defer w.RUnlock()
	name, exists := w.svcToSts[types.NamespacedName{Namespace: service.Namespace, Name: service.Name}]
	if !exists {
		return ScaleDownPolicy{pendingDiscovery: true}
	}
	policy, exists := w.statefulSetPolicies[types.NamespacedName{Namespace: service.Namespace, Name: name}]
	if !exists {
		return ScaleDownPolicy{pendingDiscovery: true}
	}
	return policy
}

// Caller holds reconcileMu, which also protects the cached Service snapshots.
func (w *K8sWatcher) refreshServicePolicy(key types.NamespacedName) {
	if service := w.services[key]; service != nil && w.routesHandler != nil {
		w.handleServiceUpdate(service, service)
	}
}

// serviceKeyOf identifies the Service that governs the given StatefulSet. Service names are only
// unique within a namespace, so the namespace is part of the key.
func serviceKeyOf(sts *apps.StatefulSet) types.NamespacedName {
	return types.NamespacedName{Namespace: sts.Namespace, Name: sts.Spec.ServiceName}
}

// statefulSetForService returns the name of the StatefulSet governed by the given Service.
func (w *K8sWatcher) statefulSetForService(namespace string, serviceName string) (string, bool) {
	w.RLock()
	defer w.RUnlock()
	statefulSetName, exists := w.svcToSts[types.NamespacedName{Namespace: namespace, Name: serviceName}]
	return statefulSetName, exists
}

func infoForSts(sts *apps.StatefulSet) string {
	return fmt.Sprintf("statefulSet{name=%s, replicas=%d, readyReplicas=%d, currentReplicas=%d, serviceName=%s}",
		sts.Name,
		sts.Status.Replicas,
		sts.Status.ReadyReplicas,
		sts.Status.CurrentReplicas,
		sts.Spec.ServiceName,
	)
}

func (w *K8sWatcher) handleDeleteStatefulSet() func(obj any) {
	return func(obj any) {
		statefulSet, ok := unwrapTombstone(obj).(*apps.StatefulSet)
		if !ok {
			logrus.WithField("type", fmt.Sprintf("%T", obj)).
				Debug("Ignoring unexpected object in StatefulSet delete event")
			return
		}
		w.reconcileMu.Lock()
		defer w.reconcileMu.Unlock()
		logrus.WithField("statefulSet", infoForSts(statefulSet)).Debug("DELETE")
		w.updateStatefulSetPolicy(statefulSet, nil)
		w.refreshServicePolicy(serviceKeyOf(statefulSet))
	}
}

// rememberService retains a copy so later StatefulSet metadata events can
// refresh route bindings without waiting for a Service change.
func (w *K8sWatcher) rememberService(obj any) {
	if service, ok := obj.(*core.Service); ok {
		w.services[types.NamespacedName{Namespace: service.Namespace, Name: service.Name}] = service.DeepCopy()
	}
}

func (w *K8sWatcher) handleAdd(obj any) {
	w.reconcileMu.Lock()
	defer w.reconcileMu.Unlock()
	w.rememberService(obj)
	w.handleServiceAdd(obj)
}

func (w *K8sWatcher) handleUpdate(oldObj, newObj any) {
	w.reconcileMu.Lock()
	defer w.reconcileMu.Unlock()
	w.rememberService(newObj)
	w.handleServiceUpdate(oldObj, newObj)
}

func (w *K8sWatcher) handleDelete(obj any) {
	w.reconcileMu.Lock()
	defer w.reconcileMu.Unlock()
	obj = unwrapTombstone(obj)
	if service, ok := obj.(*core.Service); ok {
		delete(w.services, types.NamespacedName{Namespace: service.Namespace, Name: service.Name})
	}
	w.handleServiceDelete(obj)
}

// oldObj and newObj are expected to be *v1.Service
func (w *K8sWatcher) handleServiceUpdate(oldObj any, newObj any) {
	newServices := w.extractRoutableServices(newObj)

	// Build a set of new service names for quick lookup
	newNames := make(map[string]struct{}, len(newServices))
	for _, rs := range newServices {
		if rs.externalServiceName != "" {
			newNames[rs.externalServiceName] = struct{}{}
		}
	}

	// Remove routes whose server address is no longer present in the new object
	for _, oldRS := range w.extractRoutableServices(oldObj) {
		logrus.WithFields(logrus.Fields{"old": oldRS}).Debug("UPDATE")
		if oldRS.externalServiceName != "" {
			if _, stillPresent := newNames[oldRS.externalServiceName]; !stillPresent {
				w.routesHandler.RemoveMapping(oldRS.externalServiceName)
			}
		}
	}

	// Update or create routes for new addresses; use UpdateMapping (no timer bounce)
	for _, newRS := range newServices {
		logrus.WithFields(logrus.Fields{"new": newRS}).Debug("UPDATE")
		options := RouteOptions{
			Waker:         newRS.autoScaleUp,
			Sleeper:       newRS.autoScaleDown,
			AsleepMOTD:    newRS.autoScaleAsleepMOTD,
			LoadingMOTD:   newRS.autoScaleLoadingMOTD,
			ProxyProtocol: newRS.proxyProtocol,
		}
		if newRS.externalServiceName != "" {
			w.routesHandler.UpdateMapping(newRS.externalServiceName, newRS.containerEndpoint, newRS.scalingTarget, options)
		} else {
			w.routesHandler.SetDefaultRoute(newRS.containerEndpoint, newRS.scalingTarget, options)
		}
	}
}

// unwrapTombstone returns the last known object carried by a cache.DeletedFinalStateUnknown,
// which informers deliver to delete handlers when a watch missed the actual deletion.
// Any other object is returned as is.
func unwrapTombstone(obj any) any {
	tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
	if !ok {
		return obj
	}
	logrus.WithField("key", tombstone.Key).Debug("Unwrapping deletion tombstone")
	return tombstone.Obj
}

// obj is expected to be a *v1.Service
func (w *K8sWatcher) handleServiceDelete(obj any) {
	routableServices := w.extractRoutableServices(obj)
	for _, routableService := range routableServices {
		if routableService != nil {
			logrus.WithField("routableService", routableService).Debug("DELETE")

			if routableService.externalServiceName != "" {
				w.routesHandler.RemoveMapping(routableService.externalServiceName)
			} else {
				w.routesHandler.RemoveDefaultRoute()
			}
		}
	}
}

// obj is expected to be a *v1.Service
func (w *K8sWatcher) handleServiceAdd(obj any) {
	routableServices := w.extractRoutableServices(obj)
	for _, routableService := range routableServices {
		if routableService != nil {
			logrus.WithField("routableService", routableService).Debug("ADD")

			options := RouteOptions{
				Waker:         routableService.autoScaleUp,
				Sleeper:       routableService.autoScaleDown,
				AsleepMOTD:    routableService.autoScaleAsleepMOTD,
				LoadingMOTD:   routableService.autoScaleLoadingMOTD,
				ProxyProtocol: routableService.proxyProtocol,
			}
			if routableService.externalServiceName != "" {
				w.routesHandler.CreateMapping(routableService.externalServiceName, routableService.containerEndpoint, routableService.scalingTarget, options)
			} else {
				w.routesHandler.SetDefaultRoute(routableService.containerEndpoint, routableService.scalingTarget, options)
			}
		}
	}
}

type routableService struct {
	externalServiceName  string
	containerEndpoint    string
	scalingTarget        ScalingTarget
	autoScaleUp          WakerFunc
	autoScaleDown        SleeperFunc
	autoScaleAsleepMOTD  string
	autoScaleLoadingMOTD string
	proxyProtocol        *bool
}

func (r *routableService) String() string {
	return fmt.Sprintf("routableService{externalName=%s, endpoint=%s, scalingTarget=%s, autoScaleUp=%t, autoScaleDown=%t}",
		r.externalServiceName, r.containerEndpoint, r.scalingTarget, r.autoScaleUp != nil, r.autoScaleDown != nil)
}

// obj is expected to be a *v1.Service
func (w *K8sWatcher) extractRoutableServices(obj any) []*routableService {
	service, ok := obj.(*core.Service)
	if !ok {
		return nil
	}

	routableServices := make([]*routableService, 0)
	if externalServiceName, exists := service.Annotations[AnnotationExternalServerName]; exists {
		serviceNames := SplitExternalHosts(externalServiceName)
		for _, serviceName := range serviceNames {
			routableServices = append(routableServices, w.buildDetails(service, serviceName))
		}
		return routableServices
	} else if _, exists := service.Annotations[AnnotationDefaultServer]; exists {
		return []*routableService{w.buildDetails(service, "")}
	}

	return nil
}

func (w *K8sWatcher) buildDetails(service *core.Service, externalServiceName string) *routableService {
	clusterIp := service.Spec.ClusterIP
	if service.Spec.Type == core.ServiceTypeExternalName {
		clusterIp = service.Spec.ExternalName
	}
	mcRouterPort := ""
	mcPort := ""
	for _, p := range service.Spec.Ports {
		if p.Name == "mc-router" {
			mcRouterPort = strconv.Itoa(int(p.Port))
		}
		if p.Name == "minecraft" {
			mcPort = strconv.Itoa(int(p.Port))
		}
	}
	port := "25565"
	if len(mcRouterPort) > 0 {
		port = mcRouterPort
	} else if len(mcPort) > 0 {
		port = mcPort
	}
	endpoint := net.JoinHostPort(clusterIp, port)

	routingEndpoint := endpoint

	if proxyServerName, exists := service.Annotations[AnnotationProxyServerName]; exists && proxyServerName != "" {
		// Ensure the proxy address has a port
		if _, _, err := net.SplitHostPort(proxyServerName); err != nil {
			proxyServerName = net.JoinHostPort(proxyServerName, "25565")
		}
		routingEndpoint = proxyServerName
		// scalingTarget remains the service endpoint (already set above)
	}
	scalingTarget := NewK8sScalingTarget(service.Namespace, service.Name)

	autoScaleAsleepMOTD := ""
	autoScaleLoadingMOTD := ""
	waitTimeout := 60 * time.Second

	if asleepMOTD, exists := service.Annotations[AnnotationAutoScaleAsleepMOTD]; exists && asleepMOTD != "" {
		autoScaleAsleepMOTD = asleepMOTD
	}

	if loadingMOTD, exists := service.Annotations[AnnotationAutoScaleLoadingMOTD]; exists && loadingMOTD != "" {
		autoScaleLoadingMOTD = loadingMOTD
	}

	if timeoutStr, exists := service.Annotations[AnnotationAutoScaleWaitTimeout]; exists && timeoutStr != "" {
		if parsedTimeout, err := time.ParseDuration(timeoutStr); err == nil && parsedTimeout > 0 {
			waitTimeout = parsedTimeout
		} else {
			logrus.WithError(err).WithField("annotation", AnnotationAutoScaleWaitTimeout).WithField("value", timeoutStr).Warn("Invalid wait timeout annotation, falling back to default 60s")
		}
	}

	var proxyProtocol *bool
	if value, exists := service.Annotations[AnnotationProxyProtocol]; exists {
		enabled, err := discoveryconfig.ParseBool(value)
		if err != nil {
			logrus.
				WithError(err).
				WithField("service", service.Name).
				WithField("value", value).
				Warn("Invalid PROXY protocol annotation, inheriting global setting")
		} else {
			proxyProtocol = &enabled
		}
	}
	wakerFunc := w.buildScaleFunction(service, 0, 1)
	sleeperFunc := w.buildScaleFunction(service, 1, 0)
	if wakerFunc != nil || sleeperFunc != nil {
		scalingTarget.SetScaleDownPolicy(w.scaleDownPolicyForService(service))
	}
	rs := &routableService{
		externalServiceName:  externalServiceName,
		containerEndpoint:    routingEndpoint,
		scalingTarget:        scalingTarget,
		autoScaleUp:          buildK8sWaker(routingEndpoint, wakerFunc, waitTimeout),
		autoScaleDown:        sleeperFunc,
		autoScaleAsleepMOTD:  autoScaleAsleepMOTD,
		autoScaleLoadingMOTD: autoScaleLoadingMOTD,
		proxyProtocol:        proxyProtocol,
	}
	return rs
}

func buildK8sWaker(endpoint string, scaleUp SleeperFunc, waitTimeout time.Duration) WakerFunc {
	if scaleUp == nil {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		// The connector already holds the StartScaling lock before calling the waker,
		// so we go straight to scaling up without a redundant StartScaling check.
		logrus.
			WithField("endpoint", endpoint).
			Debug("Scaling up K8s StatefulSet replicas to 1")
		if err := scaleUp(ctx); err != nil {
			return "", err
		}

		logrus.
			WithField("endpoint", endpoint).
			WithField("waitTimeout", waitTimeout).
			Debug("Waiting for K8s backend to become reachable")

		return waitForBackend(ctx, endpoint, waitTimeout)
	}
}

// buildScaleFunction generates a SleeperFunc to scale StatefulSets based on specified criteria and service annotations.
// Will return nil if the service should not be auto-scaled due config or annotation.
func (w *K8sWatcher) buildScaleFunction(service *core.Service, from int32, to int32) SleeperFunc {
	// Currently, annotations can only be used to opt out of auto-scaling.
	// However, this logic is prepared also for opt-in, as it returns a `SleeperFunc` when flags are false but annotations are set to `enabled`.
	if from <= to {
		enabled, exists := service.Annotations[AnnotationAutoScaleUp]
		if exists {
			enabledBool, err := discoveryconfig.ParseBool(enabled)
			if err != nil {
				logrus.WithFields(logrus.Fields{"service": service.Name}).
					WithError(err).
					Warnf("invalid value for %s annotation - disabling service auto-scale-up", AnnotationAutoScaleUp)
				return nil
			}

			if !enabledBool {
				return nil
			}
		} else {
			if !w.autoScaleUp {
				return nil
			}
		}
	}
	if from >= to {
		enabled, exists := service.Annotations[AnnotationAutoScaleDown]
		if exists {
			enabledBool, err := discoveryconfig.ParseBool(enabled)
			if err != nil {
				logrus.WithFields(logrus.Fields{"service": service.Name}).
					WithError(err).
					Warnf("invalid value for %s annotation - disabling service auto-scale-down", AnnotationAutoScaleDown)
				return nil
			}

			if !enabledBool {
				return nil
			}
		} else {
			if !w.autoScaleDown {
				return nil
			}
		}

	}

	logrus.WithField("service", service.Name).
		WithField("from", from).
		WithField("to", to).
		Debug("Service auto-scale enabled")
	return func(ctx context.Context) error {
		serviceName := service.Name
		statefulSetName, exists := w.statefulSetForService(service.Namespace, serviceName)
		if exists {
			logrus.
				WithField("service", serviceName).
				WithField("from", from).
				WithField("to", to).
				WithField("statefulSet", statefulSetName).
				Debug("Scaling StatefulSet")

			// Get current replicas to check if scaling is needed
			if scale, err := w.clientset.AppsV1().StatefulSets(service.Namespace).GetScale(ctx, statefulSetName, meta.GetOptions{}); err == nil {
				replicas := scale.Status.Replicas
				logrus.WithFields(logrus.Fields{
					"service":     serviceName,
					"statefulSet": statefulSetName,
					"replicas":    replicas,
				}).Debug("StatefulSet of Service Replicas")

				if replicas == from {
					// Use Patch instead of Update to avoid optimistic concurrency errors
					// This doesn't require resourceVersion and is atomic
					patchData := fmt.Sprintf(`{"spec":{"replicas":%d}}`, to)
					_, err := w.clientset.AppsV1().StatefulSets(service.Namespace).Patch(
						ctx,
						statefulSetName,
						types.StrategicMergePatchType,
						[]byte(patchData),
						meta.PatchOptions{},
					)
					if err == nil {
						logrus.WithFields(logrus.Fields{
							"service":     serviceName,
							"statefulSet": statefulSetName,
							"replicas":    replicas,
						}).Infof("StatefulSet Replicas Autoscaled from %d to %d", from, to)
						return nil
					}

					// Fallback to UpdateScale if Patch fails due to RBAC permissions
					// This maintains backward compatibility with existing RBAC configurations
					if strings.Contains(err.Error(), "forbidden") {
						logrus.WithFields(logrus.Fields{
							"service":     serviceName,
							"statefulSet": statefulSetName,
						}).Warn("Patch operation forbidden - falling back to UpdateScale. Consider updating RBAC to allow 'patch' verb for better concurrency handling")

						scale.Spec.Replicas = to
						if _, updateErr := w.clientset.AppsV1().StatefulSets(service.Namespace).UpdateScale(
							ctx,
							statefulSetName,
							scale,
							meta.UpdateOptions{},
						); updateErr == nil {
							logrus.WithFields(logrus.Fields{
								"service":     serviceName,
								"statefulSet": statefulSetName,
								"replicas":    replicas,
							}).Infof("StatefulSet Replicas Autoscaled from %d to %d (via UpdateScale fallback)", from, to)
							return nil
						} else {
							return errors.Wrapf(updateErr, "UpdateScale fallback for Replicas=%d failed for StatefulSet: %s", to, statefulSetName)
						}
					}

					return errors.Wrapf(err, "Patch for Replicas=%d failed for StatefulSet: %s", to, statefulSetName)
				}
				// Replicas already at desired state
				return nil
			} else {
				return fmt.Errorf("GetScale failed for StatefulSet %s: %w", statefulSetName, err)
			}
		}
		logrus.WithField("service", serviceName).Warn("Service has no StatefulSet associated - skipping scaling")
		return nil
	}
}

type K8sScalingTarget struct {
	ScalingIndicator
	namespace   string
	serviceName string
}

func NewK8sScalingTarget(namespace string, serviceName string) *K8sScalingTarget {
	return &K8sScalingTarget{
		scaling:     &atomic.Bool{},
		namespace:   namespace,
		serviceName: serviceName,
	}
}

func (t *K8sScalingTarget) String() string {
	if t == nil {
		return ""
	}
	return fmt.Sprintf("k8s{serviceName=%s, namespace=%s}", t.serviceName, t.namespace)
}

func (t *K8sScalingTarget) ScalingKey() string {
	return t.namespace + ":" + t.serviceName
}
