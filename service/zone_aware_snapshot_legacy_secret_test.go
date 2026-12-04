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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	isi "github.com/dell/gopowerscale"
	apiv1 "github.com/dell/gopowerscale/api/v1"
)

// TestLegacySecret_ZoneAwareSnapshotDefaultsToFalse loads a secret as existing deployments have
// it (neither zoneAwareSnapshot nor accessZone) and checks that every snapshot call keeps the
// legacy behavior: v1 below OneFS 9.16 and v27 without a zone on 9.16+, never an error for the flag.
func TestLegacySecret_ZoneAwareSnapshotDefaultsToFalse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		papi     uint8
		wantPath string
		unwanted string
	}{
		{name: "OneFS earlier than 9.16 uses v1", papi: mockLegacyPAPIVersion, wantPath: v1SnapshotsPath, unwanted: v27SnapshotsPath},
		{name: "OneFS 9.16 or later uses v27 without a zone", papi: mockModernPAPIVersion, wantPath: v27SnapshotsPath, unwanted: v1SnapshotsPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutProbeOnStart(t)
			s := &service{opts: Opts{AccessZone: "System"}}
			configs, _, err := s.getNewIsilonConfigs(context.Background(), zoneSnapshotSecret(""))
			require.NoError(t, err)
			cfg := configs["cluster1"].(*IsilonClusterConfig)
			require.NotNil(t, cfg.ZoneAwareSnapshot)
			assert.False(t, *cfg.ZoneAwareSnapshot, "an omitted zoneAwareSnapshot defaults to false")
			assert.False(t, cfg.zoneAwareSnapshotEnabled())
			assert.Equal(t, "System", cfg.AccessZone)

			client := newSnapshotMockClient()
			client.expectSnapshotGet(tc.wantPath, apiv1.IsiSnapshot{ID: 64, Name: "snap1", Path: "/ifs/data/csi/vol1"})
			client.expectSnapshotPost(tc.wantPath, apiv1.IsiSnapshot{ID: 65, Name: "snap2", Path: "/ifs/data/csi/vol1"})
			client.expectSnapshotDelete(tc.wantPath)
			client.rejectUnexpected()
			client.setAPIVersion(tc.papi)
			cfg.isiSvc = &isiService{client: &isi.Client{API: client}}

			ctx := context.Background()
			_, err = getSnapshotForConfig(ctx, cfg, "64", "System")
			require.NoError(t, err)
			_, err = createSnapshotForConfig(ctx, cfg, "/ifs/data/csi/vol1", "snap2", "System")
			require.NoError(t, err)
			require.NoError(t, deleteSnapshotForConfig(ctx, cfg, 64, "System"))

			calls := client.callsTo(tc.wantPath)
			methods := map[string]bool{}
			for _, c := range calls {
				methods[c.method] = true
				assert.False(t, c.hasZone, "%s %s must not send a zone", c.method, c.path)
			}
			assert.Equal(t, map[string]bool{"GET": true, "POST": true, "DELETE": true}, methods)
			assert.Empty(t, client.callsTo(tc.unwanted))
		})
	}

	t.Run("only an explicit true in the secret enables it", func(t *testing.T) {
		withoutProbeOnStart(t)
		s := &service{opts: Opts{AccessZone: "System"}}
		for fields, want := range map[string]bool{
			"":                               false,
			"    zoneAwareSnapshot: false\n": false,
			"    zoneAwareSnapshot: true\n":  true,
		} {
			configs, _, err := s.getNewIsilonConfigs(context.Background(), zoneSnapshotSecret(fields))
			require.NoError(t, err)
			assert.Equal(t, want, configs["cluster1"].(*IsilonClusterConfig).zoneAwareSnapshotEnabled(), "secret fields %q", fields)
		}
	})
}
