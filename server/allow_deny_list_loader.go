package server

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

// AllowDenyConfigLoader holds the current player allow/deny configuration so
// it can be replaced atomically after a file reload without restarting.
type AllowDenyConfigLoader struct {
	fileName       string
	current        atomic.Pointer[AllowDenyConfig]
	rereadDebounce time.Duration
}

func NewAllowDenyConfigLoader() *AllowDenyConfigLoader {
	return &AllowDenyConfigLoader{
		rereadDebounce: debounceConfigRereadDuration,
	}
}

func (l *AllowDenyConfigLoader) Load(fileName string) error {
	l.fileName = fileName

	logrus.WithField("allowDenyConfig", l.fileName).Info("Loading allow/deny config file")

	config, err := ParseAllowDenyConfig(l.fileName)
	if err != nil {
		return err
	}
	l.current.Store(config)
	return nil
}

func (l *AllowDenyConfigLoader) Reload() error {
	if l == nil || l.fileName == "" {
		return nil
	}

	config, err := ParseAllowDenyConfig(l.fileName)
	if err != nil {
		return err
	}
	l.current.Store(config)
	logrus.WithField("allowDenyConfig", l.fileName).Info("Re-loaded allow/deny config file")
	return nil
}

func (l *AllowDenyConfigLoader) WatchForChanges(ctx context.Context) error {
	if l.fileName == "" {
		return errors.New("allow/deny config file needs to be specified first")
	}

	watcher := newConfigFileWatcher(l.fileName, l.rereadDebounce, "allow/deny config file", "allowDenyConfig", l.Reload)
	return watcher.watch(ctx)
}

func (l *AllowDenyConfigLoader) Current() *AllowDenyConfig {
	if l == nil {
		return nil
	}
	return l.current.Load()
}

func (l *AllowDenyConfigLoader) ServerAllowsPlayer(serverAddress string, userInfo *PlayerInfo) bool {
	if l == nil {
		return true
	}
	config := l.current.Load()
	if config == nil {
		return true
	}
	return config.ServerAllowsPlayer(serverAddress, userInfo)
}
