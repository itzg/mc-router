package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// ClientFilterLoader keeps a ClientFilter in sync with a file of client IP
// allow/deny entries. Entries from command-line flags are always included.
type ClientFilterLoader struct {
	fileName       string
	filter         *ClientFilter
	allow          []string
	deny           []string
	rereadDebounce time.Duration
}

type clientAllowDenyConfig struct {
	Allowlist []string `json:"allowlist"`
	Denylist  []string `json:"denylist"`
	Allow     []string `json:"allow"`
	Deny      []string `json:"deny"`
}

func NewClientFilterLoader(filter *ClientFilter, allow []string, deny []string) *ClientFilterLoader {
	return &ClientFilterLoader{
		filter:         filter,
		allow:          allow,
		deny:           deny,
		rereadDebounce: debounceConfigRereadDuration,
	}
}

func (l *ClientFilterLoader) Load(fileName string) error {
	l.fileName = fileName

	logrus.WithField("clientsAllowDeny", l.fileName).Info("Loading client allow/deny config file")

	content, err := os.ReadFile(l.fileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			logrus.WithField("clientsAllowDeny", l.fileName).Info("Client allow/deny config file does not exist, skipping reading it")
			return nil
		}
		return fmt.Errorf("could not load client allow/deny config file: %w", err)
	}

	if err := l.apply(content); err != nil {
		return fmt.Errorf("could not load client allow/deny config file: %w", err)
	}
	return nil
}

func (l *ClientFilterLoader) Reload() error {
	// nil-safe so SIGHUP remains a no-op when no file is configured.
	if l == nil || l.fileName == "" {
		return nil
	}

	content, err := os.ReadFile(l.fileName)
	if err != nil {
		return fmt.Errorf("could not load client allow/deny config file: %w", err)
	}

	if err := l.apply(content); err != nil {
		return fmt.Errorf("could not load client allow/deny config file: %w", err)
	}
	logrus.WithField("clientsAllowDeny", l.fileName).Info("Re-loaded client allow/deny config file")
	return nil
}

func (l *ClientFilterLoader) WatchForChanges(ctx context.Context) error {
	if l.fileName == "" {
		return errors.New("client allow/deny config file needs to be specified first")
	}

	watcher := newConfigFileWatcher(l.fileName, l.rereadDebounce, "client allow/deny config file", "clientsAllowDeny", l.Reload)
	return watcher.watch(ctx)
}

func (l *ClientFilterLoader) apply(content []byte) error {
	fileAllow, fileDeny, err := parseClientAllowDenyConfig(content)
	if err != nil {
		return err
	}
	return l.filter.Update(
		slices.Concat(l.allow, fileAllow),
		slices.Concat(l.deny, fileDeny),
	)
}

// parseClientAllowDenyConfig accepts either a JSON object with
// allowlist/denylist arrays or a plain line-delimited list of denied
// addresses, which is convenient for tools such as fail2ban. In line mode,
// blank lines and lines starting with '#' are ignored.
func parseClientAllowDenyConfig(content []byte) (allow []string, deny []string, err error) {
	trimmed := bytes.TrimSpace(content)
	if len(trimmed) == 0 {
		return nil, nil, nil
	}

	if trimmed[0] == '{' {
		var config clientAllowDenyConfig
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&config); err != nil {
			return nil, nil, fmt.Errorf("could not parse the json client allow/deny config file: %w", err)
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return nil, nil, errors.New("could not parse the json client allow/deny config file: unexpected trailing content")
		}
		return slices.Concat(config.Allowlist, config.Allow), slices.Concat(config.Denylist, config.Deny), nil
	}

	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		deny = append(deny, line)
	}
	return nil, deny, nil
}
