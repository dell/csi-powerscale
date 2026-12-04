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

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/dell/gopowerscale/api/v1"
)

func TestResolveRestoreSnapshot(t *testing.T) {
	tenantA := apiv1.IsiSnapshot{ID: 64, Name: "snap1", Path: "/ifs/tenant-a/csi/vol1"}
	systemSnap := apiv1.IsiSnapshot{ID: 70, Name: "snap2", Path: "/ifs/data/csi/vol2"}

	t.Run("zone written in the ID is corrected from the snapshot path (flag off, OneFS < 9.16)", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, tenantA)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)

		snap, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "System")

		require.NoError(t, err)
		assert.Equal(t, int64(64), snap.ID)
		assert.Equal(t, "tenant-a", zone)
		assert.Len(t, client.callsTo(v1SnapshotsPath), 1, "no extra calls when the first lookup finds the snapshot")
	})

	t.Run("System snapshot resolves to System", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, systemSnap)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)

		_, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "70", "tenant-a")

		require.NoError(t, err)
		assert.Equal(t, "System", zone)
	})

	t.Run("ID without a zone resolves from the snapshot path", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, tenantA)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)

		_, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "")

		require.NoError(t, err)
		assert.Equal(t, "tenant-a", zone)
	})

	t.Run("without a zone cache the ID zone is kept", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, tenantA)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), map[string]string{})

		_, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "System")

		require.NoError(t, err)
		assert.Equal(t, "System", zone)
	})

	t.Run("zones sharing a base path prefer the zone that was queried", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, tenantA)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), map[string]string{
			"System": "/ifs", "tenant-a": "/ifs/tenant-a", "tenant-a2": "/ifs/tenant-a",
		})

		for _, queried := range []string{"tenant-a", "tenant-a2"} {
			_, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", queried)
			require.NoError(t, err)
			assert.Equal(t, queried, zone)
		}
	})

	t.Run("zone-aware lookup in the wrong zone finds the snapshot in its zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotOnlyInZone(tenantA, "tenant-a")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)

		snap, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "System")

		require.NoError(t, err)
		assert.Equal(t, int64(64), snap.ID)
		assert.Equal(t, "tenant-a", zone)
	})

	t.Run("tenant identity: an ID naming another zone is resolved in the identity's zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.denyZones("System")
		client.expectSnapshotOnlyInZone(tenantA, "tenant-a")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), tenantOnlyZones)

		_, zone, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "System")

		require.NoError(t, err)
		assert.Equal(t, "tenant-a", zone)
	})

	t.Run("flag off on OneFS 9.16: snapshot hidden in a zone-aware zone is FailedPrecondition", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotOnlyInZone(tenantA, "tenant-a")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)
		client.setAPIVersion(mockModernPAPIVersion)

		_, _, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "tenant-a")

		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, err.Error(), "cannot be restored with zoneAwareSnapshot=false")
	})

	t.Run("snapshot that exists in no zone is NotFound", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)

		_, _, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "tenant-a")

		assert.Equal(t, codes.NotFound, status.Code(err))
	})

	t.Run("lookup failures other than not found are not searched for", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotError(v27SnapshotsPath, snapshotAPIError(500, "Internal error"))
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)

		_, _, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "tenant-a")

		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Len(t, client.callsTo(v27SnapshotsPath), 1)
	})

	t.Run("zone search failure is Unavailable", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), map[string]string{})

		_, _, err := resolveRestoreSnapshot(context.Background(), "req-1", cfg, "64", "tenant-a")

		assert.Equal(t, codes.Unavailable, status.Code(err))
	})
}

func TestCreateVolume_RestoreUsesTheSnapshotsActualZone(t *testing.T) {
	tenantA := apiv1.IsiSnapshot{ID: 64, Name: "snap1", Path: "/ifs/tenant-a/csi/vol1"}

	t.Run("wrong zone in ID, snapshot in the StorageClass zone: restored from the actual zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotOnlyInZone(tenantA, "tenant-a")
		client.expectZone("tenant-a", "/ifs/tenant-a")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)

		_, err := newListSnapshotsService(cfg).CreateVolume(context.Background(), zoneAwareRestoreRequest("64=_=_=cluster1=_=_=System"))

		if err != nil {
			assert.NotContains(t, err.Error(), "Cross-zone restore is not supported")
		}
		lookups := client.callsTo(v27SnapshotsPath)
		require.Greater(t, len(lookups), 2, "the snapshot path is resolved after the zone is corrected")
		assert.Equal(t, []string{"System", "tenant-a"}, snapshotGetZones(lookups)[:2])
		for _, c := range lookups[2:] {
			assert.Equal(t, "tenant-a", c.zone, "every lookup after the zone search uses the actual zone")
		}
	})

	t.Run("wrong zone in ID that matches the StorageClass, snapshot really elsewhere: rejected", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, tenantA)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)
		req := zoneAwareRestoreRequest("64=_=_=cluster1=_=_=System")
		req.Parameters[AccessZoneParam] = "System"
		req.Parameters[IsiPathParam] = "/ifs/data/csi"

		_, err := newListSnapshotsService(cfg).CreateVolume(context.Background(), req)

		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Contains(t, err.Error(), "'tenant-a'")
		assert.Contains(t, err.Error(), "Cross-zone restore is not supported")
	})

	t.Run("ID without a zone is validated against the snapshot's actual zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, tenantA)
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)
		req := zoneAwareRestoreRequest("64")
		req.Parameters[AccessZoneParam] = "System"
		req.Parameters[IsiPathParam] = "/ifs/data/csi"

		_, err := newListSnapshotsService(cfg).CreateVolume(context.Background(), req)

		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Contains(t, err.Error(), "Cross-zone restore is not supported")
	})

	t.Run("correct ID in the StorageClass zone is unchanged", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, tenantA)
		client.expectZone("tenant-a", "/ifs/tenant-a")
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), threeZones)

		_, err := newListSnapshotsService(cfg).CreateVolume(context.Background(), zoneAwareRestoreRequest("64=_=_=cluster1=_=_=tenant-a"))

		if err != nil {
			assert.NotContains(t, err.Error(), "Cross-zone restore is not supported")
		}
		for _, c := range client.callsTo(v27SnapshotsPath) {
			assert.Equal(t, "tenant-a", c.zone)
		}
	})
}

func TestRestoreContentSource(t *testing.T) {
	snapshotSource := &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Snapshot{
		Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: "64=_=_=cluster1=_=_=System"},
	}}
	volumeSource := &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Volume{
		Volume: &csi.VolumeContentSource_VolumeSource{VolumeId: "vol1=_=_=7=_=_=System=_=_=cluster1"},
	}}

	got := restoreContentSource(snapshotSource, "64=_=_=cluster1=_=_=tenant-a")
	assert.Equal(t, "64=_=_=cluster1=_=_=tenant-a", got.GetSnapshot().GetSnapshotId())
	assert.Equal(t, "64=_=_=cluster1=_=_=System", snapshotSource.GetSnapshot().GetSnapshotId(), "the request is not modified")

	assert.Same(t, snapshotSource, restoreContentSource(snapshotSource, ""))
	assert.Same(t, volumeSource, restoreContentSource(volumeSource, "64=_=_=cluster1=_=_=tenant-a"))
	assert.Nil(t, restoreContentSource(nil, "64=_=_=cluster1=_=_=tenant-a"))
}
