/*
Copyright (c) 2026 Dell Inc. or its subsidiaries. All Rights Reserved.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package service

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/dell/csi-powerscale/v2/common/constants"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withoutProbeOnStart prevents getNewIsilonConfigs from building real OneFS
// clients while a test parses cluster configuration.
func withoutProbeOnStart(t *testing.T) {
	t.Helper()
	previous := noProbeOnStart.Load()
	noProbeOnStart.Store(true)
	t.Cleanup(func() { noProbeOnStart.Store(previous) })
}

func zoneSnapshotSecret(clusterFields string) []byte {
	return []byte(`isilonClusters:
  - clusterName: "cluster1"
    username: "user"
    password: "password"
    endpoint: "1.2.3.4"
    isDefault: true
` + clusterFields)
}

func TestGetNewIsilonConfigs_ZoneAwareSnapshotSettings(t *testing.T) {
	withoutProbeOnStart(t)

	tests := []struct {
		name           string
		clusterFields  string
		envAccessZone  string
		wantZoneAware  bool
		wantAccessZone string
	}{
		{
			name:           "explicit cluster settings are loaded",
			clusterFields:  "    zoneAwareSnapshot: true\n    accessZone: \"tenant-a\"\n",
			envAccessZone:  "System",
			wantZoneAware:  true,
			wantAccessZone: "tenant-a",
		},
		{
			name:           "explicit false is loaded",
			clusterFields:  "    zoneAwareSnapshot: false\n    accessZone: \"tenant-a\"\n",
			envAccessZone:  "System",
			wantZoneAware:  false,
			wantAccessZone: "tenant-a",
		},
		{
			name:           "explicit true without access zone uses the environment access zone",
			clusterFields:  "    zoneAwareSnapshot: true\n",
			envAccessZone:  "System",
			wantZoneAware:  true,
			wantAccessZone: "System",
		},
		{
			name:           "omitted flag defaults to disabled",
			envAccessZone:  "System",
			wantZoneAware:  false,
			wantAccessZone: "System",
		},
		{
			name:           "omitted access zone uses the environment access zone",
			envAccessZone:  "env-zone",
			wantZoneAware:  false,
			wantAccessZone: "env-zone",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &service{opts: Opts{Port: "8080", AccessZone: tc.envAccessZone}}

			configs, defaultCluster, err := s.getNewIsilonConfigs(context.Background(), zoneSnapshotSecret(tc.clusterFields))

			require.NoError(t, err)
			assert.Equal(t, "cluster1", defaultCluster)
			cfg := configs["cluster1"].(*IsilonClusterConfig)
			if assert.NotNil(t, cfg.ZoneAwareSnapshot) {
				assert.Equal(t, tc.wantZoneAware, *cfg.ZoneAwareSnapshot)
			}
			assert.Equal(t, tc.wantAccessZone, cfg.AccessZone)
		})
	}
}

// zoneAwareSnapshot is configured only through the secret: a driver environment
// variable must not enable it for a cluster that omits the field.
func TestGetNewIsilonConfigs_ZoneAwareSnapshotIsSecretOnly(t *testing.T) {
	withoutProbeOnStart(t)
	// Other tests in this package leave network settings in the process
	// environment; clear them so option parsing succeeds.
	for _, key := range []string{constants.EnvAllowedNetworks, constants.EnvAllowedNetworksMode} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	t.Setenv("X_CSI_ISI_ZONE_AWARE_SNAPSHOT", "true")
	s := &service{}
	require.NoError(t, s.initializeServiceOpts(context.Background()))

	configs, _, err := s.getNewIsilonConfigs(context.Background(), zoneSnapshotSecret(""))
	require.NoError(t, err)
	cfg := configs["cluster1"].(*IsilonClusterConfig)
	if assert.NotNil(t, cfg.ZoneAwareSnapshot) {
		assert.False(t, *cfg.ZoneAwareSnapshot)
	}
}

func TestSyncIsilonConfigs_ReloadAppliesZoneAwareSnapshotSettings(t *testing.T) {
	withoutProbeOnStart(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	originalConfigFile := isilonConfigFile
	isilonConfigFile = configPath
	t.Cleanup(func() { isilonConfigFile = originalConfigFile })

	s := &service{
		isiClusters: new(sync.Map),
		opts:        Opts{Port: "8080", AccessZone: "System"},
	}

	require.NoError(t, os.WriteFile(configPath, zoneSnapshotSecret("    zoneAwareSnapshot: false\n    accessZone: \"tenant-a\"\n"), 0o600))
	require.NoError(t, s.syncIsilonConfigs(context.Background()))
	before := s.getIsilonClusterConfig("cluster1")
	require.NotNil(t, before)

	require.NoError(t, os.WriteFile(configPath, zoneSnapshotSecret("    zoneAwareSnapshot: true\n    accessZone: \"tenant-b\"\n"), 0o600))
	require.NoError(t, s.syncIsilonConfigs(context.Background()))
	after := s.getIsilonClusterConfig("cluster1")
	require.NotNil(t, after)

	if assert.NotNil(t, after.ZoneAwareSnapshot) {
		assert.True(t, *after.ZoneAwareSnapshot)
	}
	assert.Equal(t, "tenant-b", after.AccessZone)

	// Requests that already loaded the previous configuration keep a consistent view.
	if assert.NotNil(t, before.ZoneAwareSnapshot) {
		assert.False(t, *before.ZoneAwareSnapshot)
	}
	assert.Equal(t, "tenant-a", before.AccessZone)
}

// TestSyncIsilonConfigs_ConcurrentReloadIsSafe reloads the secret repeatedly while
// request goroutines read the default cluster's snapshot settings. Run with -race.
// Each reader must always see a default cluster, and a consistent flag/zone pair
// from a single secret version.
func TestSyncIsilonConfigs_ConcurrentReloadIsSafe(t *testing.T) {
	withoutProbeOnStart(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	originalConfigFile := isilonConfigFile
	isilonConfigFile = configPath
	t.Cleanup(func() { isilonConfigFile = originalConfigFile })

	versions := [][]byte{
		zoneSnapshotSecret("    zoneAwareSnapshot: false\n    accessZone: \"tenant-a\"\n"),
		zoneSnapshotSecret("    zoneAwareSnapshot: true\n    accessZone: \"tenant-b\"\n"),
	}
	want := map[string]bool{"tenant-a": false, "tenant-b": true}

	s := &service{isiClusters: new(sync.Map), opts: Opts{Port: "8080", AccessZone: "System"}}
	require.NoError(t, os.WriteFile(configPath, versions[0], 0o600))
	require.NoError(t, s.syncIsilonConfigs(context.Background()))

	const reloads = 50
	done := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				cfg := s.getIsilonClusterConfig(s.getDefaultIsiClusterName())
				if !assert.NotNil(t, cfg, "the default cluster must stay visible during a reload") {
					return
				}
				assert.Equal(t, want[cfg.AccessZone], cfg.zoneAwareSnapshotEnabled(), "flag and zone must come from the same secret version")
			}
		}()
	}

	for i := 0; i < reloads; i++ {
		require.NoError(t, os.WriteFile(configPath, versions[(i+1)%2], 0o600))
		require.NoError(t, s.syncIsilonConfigs(context.Background()))
	}
	close(done)
	readers.Wait()
}
