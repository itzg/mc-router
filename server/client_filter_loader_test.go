package server

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseClientAllowDenyConfig(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		wantAllow []string
		wantDeny  []string
		wantErr   string
	}{
		{
			name:    "empty",
			content: " \n\t\n",
		},
		{
			name:     "line delimited denylist",
			content:  "# comment\n192.168.1.1\n\n  203.0.113.0/24  \n",
			wantDeny: []string{"192.168.1.1", "203.0.113.0/24"},
		},
		{
			name:      "json allowlist and denylist",
			content:   `{"allowlist":["192.168.1.0/24"],"denylist":["203.0.113.5"]}`,
			wantAllow: []string{"192.168.1.0/24"},
			wantDeny:  []string{"203.0.113.5"},
		},
		{
			name:      "json allow and deny aliases",
			content:   `{"allow":["192.168.1.0/24"],"deny":["203.0.113.5"]}`,
			wantAllow: []string{"192.168.1.0/24"},
			wantDeny:  []string{"203.0.113.5"},
		},
		{
			name:      "json combines aliases",
			content:   `{"allowlist":["192.168.1.1"],"allow":["192.168.1.2"],"denylist":["203.0.113.5"],"deny":["203.0.113.6"]}`,
			wantAllow: []string{"192.168.1.1", "192.168.1.2"},
			wantDeny:  []string{"203.0.113.5", "203.0.113.6"},
		},
		{
			name:    "json unknown field",
			content: `{"unknown":[]}`,
			wantErr: "unknown field",
		},
		{
			name:    "json trailing content",
			content: `{} {}`,
			wantErr: "unexpected trailing content",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allow, deny, err := parseClientAllowDenyConfig([]byte(tt.content))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantAllow, allow)
			assert.Equal(t, tt.wantDeny, deny)
		})
	}
}

func TestClientFilterLoaderLoadAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "clients.txt")
	require.NoError(t, os.WriteFile(path, []byte("203.0.113.10\n"), 0600))

	filter, err := NewClientFilter(nil, []string{"192.168.1.1"})
	require.NoError(t, err)
	loader := NewClientFilterLoader(filter, nil, []string{"192.168.1.1"})
	require.NoError(t, loader.Load(path))

	allowed := func(addr string) bool {
		return filter.Allow(netip.MustParseAddrPort(addr + ":25565"))
	}

	// Command-line entries are preserved alongside entries from the file.
	assert.False(t, allowed("192.168.1.1"))
	assert.False(t, allowed("203.0.113.10"))
	assert.True(t, allowed("198.51.100.1"))

	// Replacing the file replaces previous file entries while keeping flag entries.
	require.NoError(t, os.WriteFile(path, []byte("198.51.100.20\n"), 0600))
	require.NoError(t, loader.Reload())
	assert.False(t, allowed("192.168.1.1"))
	assert.True(t, allowed("203.0.113.10"))
	assert.False(t, allowed("198.51.100.20"))

	// An invalid update leaves the previous rules in place.
	require.NoError(t, os.WriteFile(path, []byte("not-an-address\n"), 0600))
	require.Error(t, loader.Reload())
	assert.False(t, allowed("198.51.100.20"))
	assert.True(t, allowed("203.0.113.10"))

	// An empty denylist clears the file deny entries.
	require.NoError(t, os.WriteFile(path, []byte(""), 0600))
	require.NoError(t, loader.Reload())
	assert.True(t, allowed("198.51.100.20"))
}

func TestClientFilterLoaderMergesFlagAllows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clients.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"allowlist":["203.0.113.0/24"]}`), 0600))

	filter, err := NewClientFilter([]string{"10.0.0.0/8"}, nil)
	require.NoError(t, err)
	loader := NewClientFilterLoader(filter, []string{"10.0.0.0/8"}, nil)
	require.NoError(t, loader.Load(path))

	allowed := func(addr string) bool {
		return filter.Allow(netip.MustParseAddrPort(addr + ":25565"))
	}
	assert.True(t, allowed("10.1.2.3"))
	assert.True(t, allowed("203.0.113.5"))
	assert.False(t, allowed("192.168.1.1"))

	// Removing the file allowlist leaves only the command-line allowlist.
	require.NoError(t, os.WriteFile(path, []byte(`{}`), 0600))
	require.NoError(t, loader.Reload())
	assert.True(t, allowed("10.1.2.3"))
	assert.False(t, allowed("203.0.113.5"))
}

func TestClientFilterLoaderLoadMissingFile(t *testing.T) {
	filter, err := NewClientFilter(nil, []string{"192.168.1.1"})
	require.NoError(t, err)
	loader := NewClientFilterLoader(filter, nil, []string{"192.168.1.1"})
	require.NoError(t, loader.Load(filepath.Join(t.TempDir(), "missing.txt")))

	assert.False(t, filter.Allow(netip.MustParseAddrPort("192.168.1.1:25565")))
	assert.True(t, filter.Allow(netip.MustParseAddrPort("203.0.113.10:25565")))
}

func TestClientFilterLoaderWatchForChanges(t *testing.T) {
	writeDeny := func(t *testing.T, path string, addr string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(addr+"\n"), 0600))
	}
	// swapData mimics how the kubelet updates a mounted ConfigMap.
	swapData := func(t *testing.T, dir string, version string, addr string) {
		t.Helper()
		require.NoError(t, os.Mkdir(filepath.Join(dir, version), 0700))
		writeDeny(t, filepath.Join(dir, version, "clients.txt"), addr)
		require.NoError(t, os.Symlink(version, filepath.Join(dir, "..data_tmp")))
		require.NoError(t, os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")))
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, dir string, addr string)
		// update optionally creates the file when setup did not create it
		update func(t *testing.T, dir string, addr string)
	}{
		{
			name: "created after startup",
			update: func(t *testing.T, dir string, addr string) {
				writeDeny(t, filepath.Join(dir, "clients.txt"), addr)
			},
		},
		{
			name: "written in place",
			setup: func(t *testing.T, dir string, addr string) {
				writeDeny(t, filepath.Join(dir, "clients.txt"), addr)
			},
			update: func(t *testing.T, dir string, addr string) {
				writeDeny(t, filepath.Join(dir, "clients.txt"), addr)
			},
		},
		{
			name: "replaced by rename",
			setup: func(t *testing.T, dir string, addr string) {
				writeDeny(t, filepath.Join(dir, "clients.txt"), addr)
			},
			update: func(t *testing.T, dir string, addr string) {
				writeDeny(t, filepath.Join(dir, "clients.txt.tmp"), addr)
				require.NoError(t, os.Rename(filepath.Join(dir, "clients.txt.tmp"), filepath.Join(dir, "clients.txt")))
			},
		},
		{
			name: "symlink target written in place",
			setup: func(t *testing.T, dir string, addr string) {
				require.NoError(t, os.Mkdir(filepath.Join(dir, "target"), 0700))
				writeDeny(t, filepath.Join(dir, "target", "clients.txt"), addr)
				require.NoError(t, os.Symlink(filepath.Join("target", "clients.txt"), filepath.Join(dir, "clients.txt")))
			},
			update: func(t *testing.T, dir string, addr string) {
				writeDeny(t, filepath.Join(dir, "target", "clients.txt"), addr)
			},
		},
		{
			name: "mounted ConfigMap updated",
			setup: func(t *testing.T, dir string, addr string) {
				swapData(t, dir, "..initial", addr)
				require.NoError(t, os.Symlink(filepath.Join("..data", "clients.txt"), filepath.Join(dir, "clients.txt")))
			},
			update: func(t *testing.T, dir string, addr string) {
				swapData(t, dir, ".."+addr, addr)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "clients.txt")
			if tt.setup != nil {
				tt.setup(t, dir, "203.0.113.1")
			}

			filter, err := NewClientFilter(nil, nil)
			require.NoError(t, err)
			loader := NewClientFilterLoader(filter, nil, nil)
			loader.rereadDebounce = 50 * time.Millisecond
			require.NoError(t, loader.Load(path))
			require.NoError(t, loader.WatchForChanges(t.Context()))

			// The second update ensures the file is still watched after the first one.
			previous := "203.0.113.1"
			for _, addr := range []string{"203.0.113.2", "203.0.113.3"} {
				tt.update(t, dir, addr)
				require.Eventually(t, func() bool {
					return !filter.Allow(netip.MustParseAddrPort(addr+":25565")) &&
						filter.Allow(netip.MustParseAddrPort(previous+":25565"))
				}, 2*time.Second, 10*time.Millisecond, "%s was not loaded", addr)
				previous = addr
			}
		})
	}
}
