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
	"errors"
	"net/http"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	isi "github.com/dell/gopowerscale"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	apiv2 "github.com/dell/gopowerscale/api/v2"
)

// threeZones mirrors the ER zone layout: System, a single-level and a multi-level tenant zone.
var threeZones = map[string]string{
	"System":   "/ifs",
	"tenant-a": "/ifs/tenant-a",
	"tenant-b": "/ifs/data/tenants/tenant-b",
}

func withZonePaths(cfg *IsilonClusterConfig, paths map[string]string) *IsilonClusterConfig {
	cfg.zonePaths = &zonePathCache{}
	cfg.zonePaths.set(paths)
	return cfg
}

// expectZoneList answers GET platform/1/zones with the given zones.
func (m *snapshotMockClient) expectZoneList(paths map[string]string) {
	m.On("Get", mock.Anything, zonesPath, "", mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		resp := args.Get(5).(*apiv1.GetIsiZonesResp)
		for name, path := range paths {
			resp.Zones = append(resp.Zones, &apiv1.IsiZone{Name: name, Path: path})
		}
	})
}

func (m *snapshotMockClient) expectZoneError(name string, err error) {
	m.On("Get", mock.Anything, zonesPath, name, mock.Anything, mock.Anything, mock.Anything).Return(err).Run(func(args mock.Arguments) {
		m.record("GET", args)
	})
}

func TestGetSnapshotNameFromIsiPath_PrefixTrimming(t *testing.T) {
	svc := &isiService{}
	for _, tc := range []struct {
		name, isiPath, zone, zonePath, want string
	}{
		{"single-level zone path", "/ifs/tenant-a/.snapshot/snap1/vol-1", "tenant-a", "/ifs/tenant-a", "snap1"},
		{"multi-level zone path", "/ifs/data/tenants/tenant-b/.snapshot/snap2/vol-2", "tenant-b", "/ifs/data/tenants/tenant-b", "snap2"},
		{"short zone path with overlapping characters", "/ifs/t/.snapshot/snap3/vol-3", "t", "/ifs/t", "snap3"},
		{"System zone path", "/ifs/.snapshot/snap4/vol-4", "System", "/ifs", "snap4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.GetSnapshotNameFromIsiPath(context.Background(), tc.isiPath, tc.zone, tc.zonePath)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	for _, tc := range []struct {
		name, isiPath, zone, zonePath string
	}{
		{"missing snapshot name", "/ifs/.snapshot", "System", "/ifs"},
		{"path outside the zone", "/ifs/tenant-b/.snapshot/snap1/vol-1", "tenant-a", "/ifs/tenant-a"},
		{"zone path is only a string prefix", "/ifs/tenant-ab/.snapshot/snap1/vol-1", "tenant-a", "/ifs/tenant-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.GetSnapshotNameFromIsiPath(context.Background(), tc.isiPath, tc.zone, tc.zonePath)
			assert.ErrorContains(t, err, "invalid snapshot isilon path")
		})
	}
}

func TestResolveZoneFromPath(t *testing.T) {
	cfg := withZonePaths(&IsilonClusterConfig{ClusterName: "cluster1"}, threeZones)
	for _, tc := range []struct {
		path, wantZone, wantPath string
		ok                       bool
	}{
		{"/ifs/tenant-a/vol-1", "tenant-a", "/ifs/tenant-a", true},
		{"/ifs/data/tenants/tenant-b/.snapshot/snap2/vol-2", "tenant-b", "/ifs/data/tenants/tenant-b", true},
		{"/ifs/.snapshot/snap3/vol-3", "System", "/ifs", true},
		{"/ifs/tenant-ab/vol-1", "System", "/ifs", true},
		{"/ifs/tenant-a", "tenant-a", "/ifs/tenant-a", true},
		{"/other/vol-1", "", "", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			zone, zonePath, ok := cfg.resolveZoneFromPath(tc.path)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.wantZone, zone)
			assert.Equal(t, tc.wantPath, zonePath)
		})
	}

	_, _, ok := (&IsilonClusterConfig{}).resolveZoneFromPath("/ifs/tenant-a/vol-1")
	assert.False(t, ok, "an empty zone cache resolves nothing")
}

func TestRefreshZonePaths(t *testing.T) {
	t.Run("loads every zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectZoneList(threeZones)
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", false, true, client)

		refreshZonePaths(context.Background(), cfg)

		assert.Equal(t, threeZones, cfg.zonePaths.entries())
		assert.True(t, cfg.zonePathCacheLoaded())
	})

	t.Run("failure leaves an empty cache", func(t *testing.T) {
		client := newSnapshotMockClient()
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", false, true, client)
		logs := captureLogs(t)

		refreshZonePaths(context.Background(), cfg)

		assert.False(t, cfg.zonePathCacheLoaded())
		assert.Contains(t, logs.String(), "zone_cache_init_failed")
	})

	t.Run("reload replaces the cached zones", func(t *testing.T) {
		cfg := withZonePaths(&IsilonClusterConfig{ClusterName: "cluster1"}, map[string]string{"System": "/ifs"})
		client := newSnapshotMockClient()
		client.expectZoneList(map[string]string{"System": "/ifs", "tenant-c": "/ifs/tenant-c"})
		client.rejectUnexpected()
		cfg.isiSvc = &isiService{client: &isi.Client{API: client}}

		refreshZonePaths(context.Background(), cfg)

		zone, _, ok := cfg.resolveZoneFromPath("/ifs/tenant-c/vol-1")
		assert.True(t, ok)
		assert.Equal(t, "tenant-c", zone)
	})
}

func TestListSnapshots_DisabledResolvesZoneFromPath(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v1SnapshotsPath,
		apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/csi/vol1"},
		apiv1.IsiSnapshot{ID: 102, Name: "snap2", Path: "/ifs/tenant-a/csi/vol2"},
		apiv1.IsiSnapshot{ID: 103, Name: "snap3", Path: "/ifs/data/tenants/tenant-b/csi/vol3"},
		apiv1.IsiSnapshot{ID: 104, Name: "snap4", Path: "/ifs/unknown-zone/vol4"},
	)
	client.expectExportGet(9, "tenant-a")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client),
		map[string]string{"tenant-a": "/ifs/tenant-a", "tenant-b": "/ifs/data/tenants/tenant-b"})
	s := newListSnapshotsService(cfg)
	logs := captureLogs(t)

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	require.NoError(t, err)
	var ids []string
	for _, e := range resp.Entries {
		ids = append(ids, e.Snapshot.SnapshotId)
	}
	assert.Equal(t, []string{
		"101=_=_=cluster1=_=_=tenant-a",
		"102=_=_=cluster1=_=_=tenant-a",
		"103=_=_=cluster1=_=_=tenant-b",
	}, ids)
	assert.Contains(t, logs.String(), "snapshot_id=104, path=/ifs/unknown-zone/vol4, reason=no_matching_zone")
	assert.Contains(t, logs.String(), `"omittedCount":1`)

	exportZones := map[string]int{}
	for _, c := range client.callsTo(v2ExportsPath) {
		exportZones[c.zone]++
	}
	assert.Equal(t, map[string]int{"tenant-a": 1, "tenant-b": 1}, exportZones, "exports are prefetched once per zone")
	for _, c := range client.callsTo(v1SnapshotsPath) {
		assert.False(t, c.hasZone, "disabled mode keeps the v1 channel without a zone parameter")
	}
}

func TestListSnapshots_ZoneAwarePrefetchesExportsOnce(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/csi/vol1"},
		apiv1.IsiSnapshot{ID: 102, Name: "snap2", Path: "/ifs/tenant-a/csi/vol2"},
		apiv1.IsiSnapshot{ID: 103, Name: "snap3", Path: "/ifs/tenant-a/csi/vol3"},
	)
	client.expectExportGet(9, "tenant-a")
	s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	require.NoError(t, err)
	require.Len(t, resp.Entries, 3)
	assert.Equal(t, "vol3=_=_=9=_=_=tenant-a=_=_=cluster1", resp.Entries[2].Snapshot.SourceVolumeId)
	exportCalls := client.callsTo(v2ExportsPath)
	if assert.Len(t, exportCalls, 1, "one bulk export listing replaces per-snapshot lookups") {
		assert.Equal(t, "tenant-a", exportCalls[0].zone)
	}
}

func TestValidateRestoreZone(t *testing.T) {
	for _, tc := range []struct {
		name, snapshotID, snapshotZone, targetZone string
		wantCode                                   codes.Code
		wantMessage                                []string
	}{
		{
			name:       "same-zone restore proceeds",
			snapshotID: "12345=_=_=cluster1=_=_=tenant-a", snapshotZone: "tenant-a", targetZone: "tenant-a",
			wantCode: codes.OK,
		},
		{
			name:       "legacy snapshot ID without a zone keeps the default-zone behavior",
			snapshotID: "12345", snapshotZone: "", targetZone: "tenant-a",
			wantCode: codes.OK,
		},
		{
			name:       "cross-zone restore is rejected",
			snapshotID: "12345=_=_=cluster1=_=_=tenant-a", snapshotZone: "tenant-a", targetZone: "tenant-b",
			wantCode: codes.InvalidArgument,
			wantMessage: []string{"zone mismatch: snapshot '12345=_=_=cluster1=_=_=tenant-a' is in zone 'tenant-a' but target volume StorageClass specifies zone 'tenant-b'. " +
				"Cross-zone restore is not supported. No System-zone fallback was attempted."},
		},
		{
			name:       "System-to-tenant restore is rejected",
			snapshotID: "11111=_=_=cluster1=_=_=System", snapshotZone: "System", targetZone: "tenant-a",
			wantCode:    codes.InvalidArgument,
			wantMessage: []string{"'System'", "'tenant-a'", "Cross-zone restore is not supported"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newSnapshotMockClient()
			cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), threeZones)
			logs := captureLogs(t)

			err := validateRestoreZone(context.Background(), cfg, "cluster1", tc.snapshotID, tc.snapshotZone, tc.targetZone)

			assert.Equal(t, tc.wantCode, status.Code(err))
			for _, msg := range tc.wantMessage {
				assert.Contains(t, err.Error(), msg)
			}
			if tc.wantCode == codes.InvalidArgument {
				assert.Contains(t, logs.String(), "cross_zone_restore_rejected")
				assert.Contains(t, logs.String(), `"snapshot_zone":"`+tc.snapshotZone+`"`)
				assert.Contains(t, logs.String(), `"target_zone":"`+tc.targetZone+`"`)
			}
			assert.Empty(t, client.callsTo(zonesPath), "cached zones are validated without a PowerScale call")
		})
	}
}

func TestValidateRestoreZone_ZoneExistence(t *testing.T) {
	t.Run("zone missing on the cluster is InvalidArgument", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectZoneError("deleted-zone", snapshotAPIError(http.StatusNotFound, "Zone not found"))
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), threeZones)

		err := validateRestoreZone(context.Background(), cfg, "cluster1", "12345=_=_=cluster1=_=_=deleted-zone", "deleted-zone", "deleted-zone")

		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Contains(t, err.Error(), "access zone 'deleted-zone' from snapshot ID does not exist on cluster 'cluster1'")
	})

	t.Run("zone created after the cache was loaded is confirmed with PowerScale", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectZone("tenant-c", "/ifs/tenant-c")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-c", true, true, client), threeZones)

		err := validateRestoreZone(context.Background(), cfg, "cluster1", "12345=_=_=cluster1=_=_=tenant-c", "tenant-c", "tenant-c")

		assert.NoError(t, err)
		assert.Len(t, client.callsTo(zonesPath), 1)
	})

	t.Run("zone lookup backend failure is Internal", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectZoneError("tenant-c", errors.New("connection refused"))
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-c", true, true, client)

		err := validateRestoreZone(context.Background(), cfg, "cluster1", "12345=_=_=cluster1=_=_=tenant-c", "tenant-c", "tenant-c")

		assert.Equal(t, codes.Internal, status.Code(err))
	})
}

func TestCreateVolume_CrossZoneRestoreRejectedAfterOneSnapshotLookup(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-b", true, true, client), threeZones)
	s := newListSnapshotsService(cfg)
	req := zoneAwareRestoreRequest("12345=_=_=cluster1=_=_=tenant-a")
	req.Parameters[AccessZoneParam] = "tenant-b"
	req.Parameters[IsiPathParam] = "/ifs/data/tenants/tenant-b/csi"

	_, err := s.CreateVolume(context.Background(), req)

	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, err.Error(), "Cross-zone restore is not supported")
	// The snapshot is looked up once to find the zone it actually belongs to; nothing else is done.
	if calls := client.callsTo(v27SnapshotsPath); assert.Len(t, calls, 1) {
		assert.Equal(t, "tenant-a", calls[0].zone)
	}
	assert.Empty(t, client.callsTo(v2ExportsPath))
}

func TestCreateSnapshot_SourceZonePrecedence(t *testing.T) {
	sourceVolumeID := "vol1=_=_=7=_=_=tenant-a=_=_=cluster1"

	t.Run("unauthorized identity is PermissionDenied without System fallback", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.On("Get", mock.Anything, v2ExportsPath, "7", mock.Anything, mock.Anything, mock.Anything).
			Return(snapshotAPIError(http.StatusForbidden, "Privilege check failed")).Run(func(args mock.Arguments) {
			client.record("GET", args)
		})
		s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))
		logs := captureLogs(t)

		_, err := s.CreateSnapshot(context.Background(), &csi.CreateSnapshotRequest{SourceVolumeId: sourceVolumeID, Name: "snap1"})

		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Contains(t, err.Error(), "identity not authorized to manage source volume in zone 'tenant-a'; no System-zone fallback was attempted")
		assert.NotContains(t, err.Error(), "Privilege check failed")
		assert.Contains(t, logs.String(), "source_zone_auth_denied")
		for _, c := range client.callsTo(v2ExportsPath) {
			assert.Equal(t, "tenant-a", c.zone, "the source volume zone is used, never System")
		}
		assert.Empty(t, client.callsTo(v27SnapshotsPath))
	})

	t.Run("source volume outside every cached zone is InvalidArgument", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.On("Get", mock.Anything, v2ExportsPath, "7", mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
			client.record("GET", args)
			paths := []string{"/other/csi/vol1"}
			*args.Get(5).(*apiv2.ExportList) = apiv2.ExportList{{ID: 7, Zone: "tenant-a", Paths: &paths}}
		})
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), threeZones)
		s := newListSnapshotsService(cfg)
		logs := captureLogs(t)

		_, err := s.CreateSnapshot(context.Background(), &csi.CreateSnapshotRequest{SourceVolumeId: sourceVolumeID, Name: "snap1"})

		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Contains(t, err.Error(), "does not map to a single supported access zone; no System-zone fallback was attempted")
		assert.Contains(t, logs.String(), "source_zone_unavailable")
		assert.Empty(t, client.callsTo(v27SnapshotsPath))
	})
}

func TestMapSnapshotCreationError_Unauthorized(t *testing.T) {
	err := mapSnapshotCreationError("req-1", snapshotAPIError(http.StatusUnauthorized, "Unauthorized"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Contains(t, err.Error(), "no System-zone fallback was attempted")
}
