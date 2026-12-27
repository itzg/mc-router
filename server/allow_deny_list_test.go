package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_allowDenyConfig_ServerAllowsPlayer(t *testing.T) {
	type args struct {
		serverAddress string
		userInfo      *PlayerInfo
	}
	validUserInfo := &PlayerInfo{
		Name: "player_name",
		Uuid: uuid.MustParse("53036a8f-cbc8-4074-bbc5-98e5e19b0b14"),
	}
	otherUserInfo := &PlayerInfo{
		Name: "other_player",
		Uuid: uuid.MustParse("0d51a0ca-f498-44bf-813f-635c18594b8c"),
	}
	tests := []struct {
		name            string
		allowDenyConfig *AllowDenyConfig
		args            args
		want            bool
	}{
		{
			name:            "nil config",
			allowDenyConfig: nil,
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name:            "empty config",
			allowDenyConfig: &AllowDenyConfig{},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name:            "missing player info",
			allowDenyConfig: &AllowDenyConfig{},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      nil,
			},
			want: false,
		},
		{
			name: "impossible global allowlist",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Allowlist: []PlayerInfo{
						PlayerInfo{
							Name: "",
							Uuid: uuid.Nil,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "player allowed globally",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Allowlist: []PlayerInfo{
						*validUserInfo,
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name: "player not in allowlist",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Allowlist: []PlayerInfo{
						*otherUserInfo,
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "player denied globally",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Denylist: []PlayerInfo{
						*validUserInfo,
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "player allowed and denied globally",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Allowlist: []PlayerInfo{
						*validUserInfo,
					},
					Denylist: []PlayerInfo{
						*validUserInfo,
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name: "player allowed on server",
			allowDenyConfig: &AllowDenyConfig{
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Allowlist: []PlayerInfo{
							*validUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name: "player not allowed on server",
			allowDenyConfig: &AllowDenyConfig{
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Allowlist: []PlayerInfo{
							*otherUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "player denied on server",
			allowDenyConfig: &AllowDenyConfig{
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Denylist: []PlayerInfo{
							*validUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "player allowed globally but denied on server",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Allowlist: []PlayerInfo{
						*validUserInfo,
					},
				},
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Denylist: []PlayerInfo{
							*validUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name: "server allowlist applies to that server",
			allowDenyConfig: &AllowDenyConfig{
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Allowlist: []PlayerInfo{
							*otherUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "server denylist applies to that server",
			allowDenyConfig: &AllowDenyConfig{
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Denylist: []PlayerInfo{
							*validUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "name-only denylist entry with different case",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Denylist: []PlayerInfo{
						{Name: "Player_Name"},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: false,
		},
		{
			name: "name and uuid allowlist entry with different name case",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Allowlist: []PlayerInfo{
						{Name: "PLAYER_NAME", Uuid: validUserInfo.Uuid},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
		{
			name: "player denied globally but allowed on server",
			allowDenyConfig: &AllowDenyConfig{
				Global: AllowDenyLists{
					Denylist: []PlayerInfo{
						*validUserInfo,
					},
				},
				Servers: map[string]AllowDenyLists{
					"server.my.domain": AllowDenyLists{
						Allowlist: []PlayerInfo{
							*validUserInfo,
						},
					},
				},
			},
			args: args{
				serverAddress: "server.my.domain",
				userInfo:      validUserInfo,
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowed := tt.allowDenyConfig.ServerAllowsPlayer(tt.args.serverAddress, tt.args.userInfo)
			assert.Equal(t, tt.want, allowed)
		})
	}
}

func TestParseAllowDenyConfig_NormalizesServerKeys(t *testing.T) {
	writeConfig := func(t *testing.T, contents string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "allow-deny.json")
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
		return path
	}

	t.Run("key with different case and trailing dot applies", func(t *testing.T) {
		config, err := ParseAllowDenyConfig(writeConfig(t, `{
			"servers": {
				"Server.My.Domain.": {
					"allowlist": [{"name": "other_player"}]
				}
			}
		}`))
		require.NoError(t, err)
		assert.Contains(t, config.Servers, "server.my.domain")
		assert.False(t, config.ServerAllowsPlayer("server.my.domain",
			&PlayerInfo{Name: "player_name"}))
		assert.True(t, config.ServerAllowsPlayer("server.my.domain",
			&PlayerInfo{Name: "other_player"}))
	})

	t.Run("keys colliding after normalization are rejected", func(t *testing.T) {
		_, err := ParseAllowDenyConfig(writeConfig(t, `{
			"servers": {
				"Server.My.Domain.": {"allowlist": [{"name": "player_name"}]},
				"server.my.domain": {"denylist": [{"name": "player_name"}]}
			}
		}`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "both normalize to")
		assert.Contains(t, err.Error(), `"server.my.domain"`)
	})
}
