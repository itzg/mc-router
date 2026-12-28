package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"

	"io/fs"
	"os"
)

const debounceConfigRereadDuration = time.Second * 5

func NewRoutesConfigLoader(scaler *WebhookScaler,
	routes IRoutes,
) *RoutesConfigLoader {
	return &RoutesConfigLoader{
		scaler: scaler,
		routes: routes,
	}
}

type RoutesConfigLoader struct {
	// mu serializes Load and Reload, which can race between the file
	// watcher and a SIGHUP.
	mu       sync.Mutex
	fileName string
	scaler   *WebhookScaler
	routes   IRoutes
	// loadedMappings holds the lower-cased mapping keys this loader
	// registered from the config file, so a re-apply can remove the ones
	// deleted from the file without touching routes registered from
	// elsewhere (CLI mappings, Docker/Kubernetes discovery, the API).
	loadedMappings map[string]struct{}
}

// RoutesConfigSchema declares the schema of the json file that can provide routes to serve
type RoutesConfigSchema struct {
	DefaultServer RouteConfig            `json:"default-server"`
	Mappings      map[string]RouteConfig `json:"mappings"`
}

func (r *RoutesConfigLoader) Load(routesConfigFileName string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fileName = routesConfigFileName

	logrus.WithField("routesConfigFileName", r.fileName).Info("Loading routes config file")

	config, readErr := r.readFile()

	if readErr != nil {
		if errors.Is(readErr, fs.ErrNotExist) {
			logrus.WithField("routesConfigFileName", r.fileName).Info("Routes config file doses not exist, skipping reading it")
			// File doesn't exist -> ignore it
			return nil
		}
		return errors.Wrap(readErr, "Could not load the routes config file")
	}

	r.applyConfig(config)
	return nil
}

func (r *RoutesConfigLoader) Reload() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.isEnabled() {
		return nil
	}

	config, readErr := r.readFile()

	if readErr != nil {
		return readErr
	}

	logrus.WithField("routesConfig", r.fileName).Info("Re-loading routes config file")
	r.applyConfig(config)

	return nil
}

// applyConfig registers the config file's mappings and default route,
// removing mappings that a previous apply registered but the file no longer
// contains. The watcher re-applies through Load and SIGHUP through Reload;
// both must drop deleted mappings, and neither may reset routes that came
// from outside the file. Caller must hold r.mu.
func (r *RoutesConfigLoader) applyConfig(config *RoutesConfigSchema) {
	newMappings := make(map[string]struct{}, len(config.Mappings))
	for serverAddress := range config.Mappings {
		newMappings[strings.ToLower(serverAddress)] = struct{}{}
	}
	for serverAddress := range r.loadedMappings {
		if _, ok := newMappings[serverAddress]; !ok {
			r.routes.RemoveMapping(serverAddress)
		}
	}
	r.loadedMappings = newMappings

	r.routes.BulkRegister(r.scaler, config.Mappings)
	waker, sleeper, scalingTarget := r.scaler.routeFuncs("", config.DefaultServer.Backend)
	r.routes.SetDefaultRoute(config.DefaultServer.Backend, scalingTarget, RouteOptions{Waker: waker, Sleeper: sleeper, ProxyProtocol: config.DefaultServer.ProxyProtocol})
}

func (r *RoutesConfigLoader) WatchForChanges(ctx context.Context) error {
	if r.fileName == "" {
		return errors.New("routes config file needs to be specified first")
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return errors.Wrap(err, "Could not create a watcher")
	}

	err = watcher.Add(r.fileName)
	if err != nil {
		return errors.Wrap(err, "Could not watch the routes config file")
	}

	go func() {
		logrus.WithField("file", r.fileName).Info("Watching routes config file")

		debounceTimerChan := make(<-chan time.Time)
		var debounceTimer *time.Timer

		//goland:noinspection GoUnhandledErrorResult
		defer watcher.Close()
		for {
			select {

			case event, ok := <-watcher.Events:
				if !ok {
					logrus.Debug("Watcher events channel closed")
					return
				}
				logrus.
					WithField("file", event.Name).
					WithField("op", event.Op).
					Trace("fs event received")
				if event.Op.Has(fsnotify.Write) || event.Op.Has(fsnotify.Create) {
					if debounceTimer == nil {
						debounceTimer = time.NewTimer(debounceConfigRereadDuration)
					} else {
						debounceTimer.Reset(debounceConfigRereadDuration)
					}
					debounceTimerChan = debounceTimer.C
					logrus.WithField("delay", debounceConfigRereadDuration).Debug("Will re-read config file after delay")
				}

			case <-debounceTimerChan:
				readErr := r.Load(r.fileName)
				if readErr != nil {
					logrus.
						WithError(readErr).
						WithField("routesConfig", r.fileName).
						Error("Could not re-read the routes config file")
				}

			case <-ctx.Done():
				return
			}
		}
	}()

	return nil
}

func (r *RoutesConfigLoader) SaveRoutes() {
	if !r.isEnabled() {
		return
	}

	server, _, _, _ := r.routes.GetDefaultRoute()
	err := r.writeFile(&RoutesConfigSchema{
		DefaultServer: RouteConfig{Backend: server, ProxyProtocol: r.routes.GetProxyProtocol("")},
		Mappings:      r.routes.GetMappings(),
	})
	if err != nil {
		logrus.WithError(err).Error("Could not save the routes config file")
		return
	}
	logrus.Info("Saved routes config")
}

// isEnabled is nil-safe: NewServer leaves the loader nil when no routes
// config file is configured, and a SIGHUP reload must then be a no-op.
func (r *RoutesConfigLoader) isEnabled() bool {
	return r != nil && r.fileName != ""
}

func (r *RoutesConfigLoader) readFile() (*RoutesConfigSchema, error) {
	var config RoutesConfigSchema

	content, err := os.ReadFile(r.fileName)
	if err != nil {
		return &config, errors.Wrap(err, "Could not load the routes config file")
	}

	parseErr := json.Unmarshal(content, &config)
	if parseErr != nil {
		return &config, errors.Wrap(parseErr, "Could not parse the json routes config file")
	}

	return &config, nil
}

func (r *RoutesConfigLoader) writeFile(config *RoutesConfigSchema) error {
	newFileContent, err := json.Marshal(config)
	if err != nil {
		return errors.Wrap(err, "Could not parse the routes to json")
	}

	err = os.WriteFile(r.fileName, newFileContent, 0664)
	if err != nil {
		return errors.Wrap(err, "Could not write to the routes config file")
	}

	return nil
}
