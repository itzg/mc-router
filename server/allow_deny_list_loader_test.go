package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowDenyConfigLoaderReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allow-deny.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"global":{"denylist":[{"name":"BadPlayer"}]}}`), 0600))

	loader := NewAllowDenyConfigLoader()
	require.NoError(t, loader.Load(path))

	badPlayer := &PlayerInfo{Name: "BadPlayer"}
	goodPlayer := &PlayerInfo{Name: "GoodPlayer"}
	assert.False(t, loader.ServerAllowsPlayer("mc.example.com", badPlayer))
	assert.True(t, loader.ServerAllowsPlayer("mc.example.com", goodPlayer))

	// Replacing the file swaps the current rules atomically.
	require.NoError(t, os.WriteFile(path, []byte(`{"global":{"denylist":[{"name":"GoodPlayer"}]}}`), 0600))
	require.NoError(t, loader.Reload())
	assert.True(t, loader.ServerAllowsPlayer("mc.example.com", badPlayer))
	assert.False(t, loader.ServerAllowsPlayer("mc.example.com", goodPlayer))

	// Invalid JSON leaves the previous rules in place.
	require.NoError(t, os.WriteFile(path, []byte(`{"servers":`), 0600))
	require.Error(t, loader.Reload())
	assert.True(t, loader.ServerAllowsPlayer("mc.example.com", badPlayer))
	assert.False(t, loader.ServerAllowsPlayer("mc.example.com", goodPlayer))
}

func TestAllowDenyConfigLoaderNilSafe(t *testing.T) {
	var loader *AllowDenyConfigLoader
	player := &PlayerInfo{Name: "AnyPlayer"}
	assert.True(t, loader.ServerAllowsPlayer("mc.example.com", player))
	assert.NoError(t, loader.Reload())
	assert.Nil(t, loader.Current())
}

func TestAllowDenyConfigLoaderWatchForChanges(t *testing.T) {
	writeConfig := func(t *testing.T, path string, player string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(`{"global":{"denylist":[{"name":"`+player+`"}]}}`), 0600))
	}
	swapData := func(t *testing.T, dir string, version string, player string) {
		t.Helper()
		require.NoError(t, os.Mkdir(filepath.Join(dir, version), 0700))
		writeConfig(t, filepath.Join(dir, version, "allow-deny.json"), player)
		require.NoError(t, os.Symlink(version, filepath.Join(dir, "..data_tmp")))
		require.NoError(t, os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")))
	}

	tests := []struct {
		name   string
		setup  func(t *testing.T, dir string, player string)
		update func(t *testing.T, dir string, player string)
	}{
		{
			name: "written in place",
			setup: func(t *testing.T, dir string, player string) {
				writeConfig(t, filepath.Join(dir, "allow-deny.json"), player)
			},
			update: func(t *testing.T, dir string, player string) {
				writeConfig(t, filepath.Join(dir, "allow-deny.json"), player)
			},
		},
		{
			name: "replaced by rename",
			setup: func(t *testing.T, dir string, player string) {
				writeConfig(t, filepath.Join(dir, "allow-deny.json"), player)
			},
			update: func(t *testing.T, dir string, player string) {
				writeConfig(t, filepath.Join(dir, "allow-deny.json.tmp"), player)
				require.NoError(t, os.Rename(filepath.Join(dir, "allow-deny.json.tmp"), filepath.Join(dir, "allow-deny.json")))
			},
		},
		{
			name: "mounted ConfigMap updated",
			setup: func(t *testing.T, dir string, player string) {
				swapData(t, dir, "..initial", player)
				require.NoError(t, os.Symlink(filepath.Join("..data", "allow-deny.json"), filepath.Join(dir, "allow-deny.json")))
			},
			update: func(t *testing.T, dir string, player string) {
				swapData(t, dir, ".."+player, player)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "allow-deny.json")
			tt.setup(t, dir, "Bad1")

			loader := NewAllowDenyConfigLoader()
			loader.rereadDebounce = 50 * time.Millisecond
			require.NoError(t, loader.Load(path))
			require.NoError(t, loader.WatchForChanges(t.Context()))

			previous := "Bad1"
			for _, player := range []string{"Bad2", "Bad3"} {
				tt.update(t, dir, player)
				require.Eventually(t, func() bool {
					currentPlayer := &PlayerInfo{Name: player}
					previousPlayer := &PlayerInfo{Name: previous}
					return !loader.ServerAllowsPlayer("mc.example.com", currentPlayer) &&
						loader.ServerAllowsPlayer("mc.example.com", previousPlayer)
				}, 2*time.Second, 10*time.Millisecond, "%s was not loaded", player)
				previous = player
			}
		})
	}
}
