package server

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type AllowDenyLists struct {
	Allowlist []PlayerInfo
	Denylist  []PlayerInfo
}

type AllowDenyConfig struct {
	Global  AllowDenyLists
	Servers map[string]AllowDenyLists
}

func ParseAllowDenyConfig(allowDenyListPath string) (*AllowDenyConfig, error) {
	allowDenyConfig := AllowDenyConfig{}
	data, err := os.ReadFile(allowDenyListPath)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(data, &allowDenyConfig)
	if err != nil {
		return nil, err
	}
	if allowDenyConfig.Servers != nil {
		// Normalize the per-server keys once, here, so lookups by the
		// already-normalized connection address match keys written by
		// hand with different case or a trailing dot, e.g.
		// "Server.My.Domain.". Reject keys that collide after
		// normalization rather than silently merging their rules.
		normalizedServers := make(map[string]AllowDenyLists, len(allowDenyConfig.Servers))
		originalKeys := make(map[string]string, len(allowDenyConfig.Servers))
		for configAddress, lists := range allowDenyConfig.Servers {
			normalizedAddress := NormalizeServerAddress(configAddress)
			if originalKey, ok := originalKeys[normalizedAddress]; ok {
				return nil, fmt.Errorf(
					"allow/deny config keys %q and %q both normalize to %q",
					originalKey, configAddress, normalizedAddress)
			}
			originalKeys[normalizedAddress] = configAddress
			normalizedServers[normalizedAddress] = lists
		}
		allowDenyConfig.Servers = normalizedServers
	}
	return &allowDenyConfig, nil
}

func entryMatchesPlayer(entry *PlayerInfo, userInfo *PlayerInfo) bool {
	// User has added an "empty" entry
	// This should never match player info
	if entry.Name == "" && entry.Uuid == uuid.Nil {
		return false
	}

	// Minecraft usernames are unique regardless of case, and the name in a
	// login packet can differ in case from the configured entry, so compare
	// names case-insensitively.
	if entry.Name != "" && entry.Uuid != uuid.Nil {
		return entry.Uuid == userInfo.Uuid && strings.EqualFold(entry.Name, userInfo.Name)
	}

	if entry.Uuid != uuid.Nil {
		return entry.Uuid == userInfo.Uuid
	}

	return strings.EqualFold(entry.Name, userInfo.Name)
}

func (allowDenyConfig *AllowDenyConfig) ServerAllowsPlayer(serverAddress string, userInfo *PlayerInfo) bool {
	if allowDenyConfig == nil {
		return true
	}
	if userInfo == nil {
		return false
	}

	allowlist := allowDenyConfig.Global.Allowlist
	denylist := allowDenyConfig.Global.Denylist
	// The connector passes the already-normalized server address and
	// ParseAllowDenyConfig normalizes the config keys, so this is a
	// direct lookup.
	if serverAllowDenyConfig, ok := allowDenyConfig.Servers[serverAddress]; ok {
		// Merge global allow/deny lists with the server-specific ones.
		// Concat copies instead of appending onto the global slice, whose
		// backing array is shared across concurrent logins.
		allowlist = slices.Concat(allowlist, serverAllowDenyConfig.Allowlist)
		denylist = slices.Concat(denylist, serverAllowDenyConfig.Denylist)
	}

	// If the allowlist is not empty, the player must have an entry or they will be denied
	// If the allowlist is empty, then the denylist is checked
	// If the allowlist is empty and the player was not in the denylist, then they are allowed
	for _, allowedPlayer := range allowlist {
		if entryMatchesPlayer(&allowedPlayer, userInfo) {
			return true
		}
	}

	if len(allowlist) > 0 {
		return false
	}

	for _, deniedPlayer := range denylist {
		if entryMatchesPlayer(&deniedPlayer, userInfo) {
			return false
		}
	}

	return true
}
