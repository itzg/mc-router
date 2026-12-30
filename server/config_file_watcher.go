package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/sirupsen/logrus"
)

const debounceConfigRereadDuration = time.Second * 5

// configFileWatcher calls onReload after the watched file changes. It handles
// in-place writes, rename replacement, symlink target writes and Kubernetes
// ConfigMap symlink swaps.
type configFileWatcher struct {
	fileName    string
	debounce    time.Duration
	description string
	logField    string
	onReload    func() error
}

func newConfigFileWatcher(fileName string, debounce time.Duration, description string, logField string, onReload func() error) *configFileWatcher {
	return &configFileWatcher{
		fileName:    fileName,
		debounce:    debounce,
		description: description,
		logField:    logField,
		onReload:    onReload,
	}
}

func (w *configFileWatcher) watch(ctx context.Context) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("could not create a watcher: %w", err)
	}

	configFile := filepath.Clean(w.fileName)
	// Watching the file covers in-place writes, including those to a symlink's target or a
	// bind-mounted file, which don't produce events in the containing directory.
	fileWatched := true
	if err = watcher.Add(configFile); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// The file may be created after startup, for example by fail2ban.
			fileWatched = false
		} else {
			_ = watcher.Close()
			return fmt.Errorf("could not watch the %s: %w", w.description, err)
		}
	}
	// Watching the directory covers the file being replaced, since the watch above follows the
	// original file rather than its path. It also catches a file created after startup.
	err = watcher.Add(filepath.Dir(configFile))
	if err != nil {
		_ = watcher.Close()
		return fmt.Errorf("could not watch the directory of the %s: %w", w.description, err)
	}
	// Kubernetes updates a mounted ConfigMap by swapping a parent symlink, so there's no event for
	// the file's own name and the resolved path needs to be compared instead.
	resolvedFile, _ := filepath.EvalSymlinks(configFile)

	go func() {
		logrus.WithField("file", w.fileName).Infof("Watching %s", w.description)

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
					if fileWatched {
						_ = watcher.Remove(configFile)
					}
					if err := watcher.Add(configFile); err != nil {
						fileWatched = false
						logrus.WithError(err).WithField("file", configFile).Warnf("Could not watch the replaced %s", w.description)
					} else {
						fileWatched = true
					}
				}
				if written || replaced {
					if debounceTimer == nil {
						debounceTimer = time.NewTimer(w.debounce)
					} else {
						debounceTimer.Reset(w.debounce)
					}
					debounceTimerChan = debounceTimer.C
					logrus.WithField("delay", w.debounce).Debug("Will re-read config file after delay")
				}

			case <-debounceTimerChan:
				if readErr := w.onReload(); readErr != nil {
					logrus.
						WithError(readErr).
						WithField(w.logField, w.fileName).
						Errorf("Could not re-read the %s", w.description)
				}

			case <-ctx.Done():
				return
			}
		}
	}()

	return nil
}
