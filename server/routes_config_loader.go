package server

import (
	"context"
	"encoding/json"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"

	"io/fs"
	"os"
	"path/filepath"
)

const debounceConfigRereadDuration = time.Second * 5

func NewRoutesConfigLoader(scaler *WebhookScaler,
	routes IRoutes,
) *RoutesConfigLoader {
	return &RoutesConfigLoader{
		scaler:         scaler,
		routes:         routes,
		rereadDebounce: debounceConfigRereadDuration,
	}
}

type RoutesConfigLoader struct {
	fileName       string
	scaler         *WebhookScaler
	routes         IRoutes
	rereadDebounce time.Duration
}

// RoutesConfigSchema declares the schema of the json file that can provide routes to serve
type RoutesConfigSchema struct {
	DefaultServer RouteConfig            `json:"default-server"`
	Mappings      map[string]RouteConfig `json:"mappings"`
}

func (r *RoutesConfigLoader) Load(routesConfigFileName string) error {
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

	r.routes.BulkRegister(r.scaler, config.Mappings)
	waker, sleeper, scalingTarget := r.scaler.routeFuncs("", config.DefaultServer.Backend)
	r.routes.SetDefaultRoute(config.DefaultServer.Backend, scalingTarget, RouteOptions{Waker: waker, Sleeper: sleeper, ProxyProtocol: config.DefaultServer.ProxyProtocol})
	return nil
}

func (r *RoutesConfigLoader) Reload() error {
	if !r.isEnabled() {
		return nil
	}

	config, readErr := r.readFile()

	if readErr != nil {
		return readErr
	}

	logrus.WithField("routesConfig", r.fileName).Info("Re-loading routes config file")
	r.routes.Reset()
	r.routes.BulkRegister(r.scaler, config.Mappings)
	waker, sleeper, scalingTarget := r.scaler.routeFuncs("", config.DefaultServer.Backend)
	r.routes.SetDefaultRoute(config.DefaultServer.Backend, scalingTarget, RouteOptions{Waker: waker, Sleeper: sleeper, ProxyProtocol: config.DefaultServer.ProxyProtocol})

	return nil
}

func (r *RoutesConfigLoader) WatchForChanges(ctx context.Context) error {
	if r.fileName == "" {
		return errors.New("routes config file needs to be specified first")
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return errors.Wrap(err, "Could not create a watcher")
	}

	configFile := filepath.Clean(r.fileName)
	// Watching the file covers in-place writes, including those to a symlink's target or a
	// bind-mounted file, which don't produce events in the containing directory.
	err = watcher.Add(configFile)
	if err != nil {
		_ = watcher.Close()
		return errors.Wrap(err, "Could not watch the routes config file")
	}
	// Watching the directory covers the file being replaced, since the watch above follows the
	// original file rather than its path.
	err = watcher.Add(filepath.Dir(configFile))
	if err != nil {
		_ = watcher.Close()
		return errors.Wrap(err, "Could not watch the directory of the routes config file")
	}
	// Kubernetes updates a mounted ConfigMap by swapping a parent symlink, so there's no event for
	// the file's own name and the resolved path needs to be compared instead.
	resolvedFile, _ := filepath.EvalSymlinks(configFile)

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

				isConfigFile := filepath.Clean(event.Name) == configFile
				written := isConfigFile && event.Op.Has(fsnotify.Write)
				replaced := isConfigFile && event.Op.Has(fsnotify.Create)
				if resolved, err := filepath.EvalSymlinks(configFile); err == nil && resolved != resolvedFile {
					resolvedFile = resolved
					replaced = true
				}

				if replaced {
					// The previous watch may already be gone along with the replaced file
					_ = watcher.Remove(configFile)
					if err := watcher.Add(configFile); err != nil {
						logrus.WithError(err).WithField("file", configFile).Warn("Could not watch the replaced routes config file")
					}
				}
				if written || replaced {
					if debounceTimer == nil {
						debounceTimer = time.NewTimer(r.rereadDebounce)
					} else {
						debounceTimer.Reset(r.rereadDebounce)
					}
					debounceTimerChan = debounceTimer.C
					logrus.WithField("delay", r.rereadDebounce).Debug("Will re-read config file after delay")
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
