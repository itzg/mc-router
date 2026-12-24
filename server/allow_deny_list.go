package server

import (
	"encoding/json"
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
	// The connector passes the normalized (lowercased, trailing dot trimmed)
	// server address, while config keys are written by hand, so match keys
	// under the same normalization. Otherwise a key such as
	// "Server.My.Domain." silently never applies and its allowlist or
	// denylist is ignored.
	normalizedAddress := NormalizeServerAddress(serverAddress)
	for configAddress, serverAllowDenyConfig := range allowDenyConfig.Servers {
		if NormalizeServerAddress(configAddress) != normalizedAddress {
			continue
		}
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
