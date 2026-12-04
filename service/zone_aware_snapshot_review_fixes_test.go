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
	"fmt"
	"sync"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	isi "github.com/dell/gopowerscale"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	apiv2 "github.com/dell/gopowerscale/api/v2"
)

func TestListSnapshots_FilteredPaginationUsesMatchedSnapshots(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"},
		apiv1.IsiSnapshot{ID: 102, Name: "snap2", Path: "/ifs/tenant-a/data/vol2"},
		apiv1.IsiSnapshot{ID: 103, Name: "snap3", Path: "/ifs/tenant-a/data/vol1"},
		apiv1.IsiSnapshot{ID: 104, Name: "snap4", Path: "/ifs/tenant-a/data/vol1"},
	)
	client.expectExportGet(1, "tenant-a")
	s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))

	var gotIDs []string
	token := ""
	for page := 0; page < 4; page++ {
		resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{
			SourceVolumeId: "vol1=_=_=1=_=_=tenant-a=_=_=cluster1",
			MaxEntries:     1,
			StartingToken:  token,
		})
		require.NoError(t, err)
		require.Len(t, resp.Entries, 1)
		gotIDs = append(gotIDs, resp.Entries[0].Snapshot.SnapshotId)
		token = resp.NextToken
		if token == "" {
			break
		}
	}

	assert.Equal(t, []string{
		"101=_=_=cluster1=_=_=tenant-a",
		"103=_=_=cluster1=_=_=tenant-a",
		"104=_=_=cluster1=_=_=tenant-a",
	}, gotIDs)
	assert.Empty(t, token)
}

func TestListSnapshots_ExportPrefetchFailureKeepsSnapshot(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"},
		apiv1.IsiSnapshot{ID: 102, Name: "snap2", Path: "/ifs/tenant-a/data/vol2"},
		apiv1.IsiSnapshot{ID: 103, Name: "snap3", Path: "/ifs/tenant-a/data/vol3"},
	)
	s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))
	logs := captureLogs(t)

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	require.NoError(t, err)
	require.Len(t, resp.Entries, 3)
	assert.Equal(t, "101=_=_=cluster1=_=_=tenant-a", resp.Entries[0].Snapshot.SnapshotId)
	assert.Contains(t, logs.String(), "failed to prefetch exports")
}

func TestCreateVolumeFromSnapshot_UsesSourceZoneForSizeAndCopy(t *testing.T) {
	originalGetSnapshotFunc, originalGetSnapshotSizeFunc, originalCopySnapshotFunc := getSnapshotFunc, getSnapshotSizeFunc, copySnapshotFunc
	t.Cleanup(func() {
		getSnapshotFunc, getSnapshotSizeFunc, copySnapshotFunc = originalGetSnapshotFunc, originalGetSnapshotSizeFunc, originalCopySnapshotFunc
	})

	for _, tc := range []struct {
		name      string
		zoneAware bool
		wantZone  string
	}{
		{name: "enabled uses snapshot zone", zoneAware: true, wantZone: "tenant-a"},
		{name: "disabled keeps legacy zone", zoneAware: false, wantZone: "System"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookupZone, sizeZone, copyZone string
			getSnapshotFunc = func(_ *IsilonClusterConfig, accessZone string) func(context.Context, string) (isi.Snapshot, error) {
				lookupZone = accessZone
				return func(context.Context, string) (isi.Snapshot, error) {
					return &apiv1.IsiSnapshot{ID: 12345, Name: "snap1", Path: "/ifs/tenant-a/csi/vol1"}, nil
				}
			}
			getSnapshotSizeFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string, string) int64 {
				return func(_ context.Context, _, _, accessZone string) int64 {
					sizeZone = accessZone
					return 1
				}
			}
			copySnapshotFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string, int64, string, string) (isi.Volume, error) {
				return func(_ context.Context, _, _ string, _ int64, _, accessZone string) (isi.Volume, error) {
					copyZone = accessZone
					return nil, nil
				}
			}
			cfg := &IsilonClusterConfig{ClusterName: "cluster1", AccessZone: "tenant-a", ZoneAwareSnapshot: &tc.zoneAware}

			err := (&service{}).createVolumeFromSnapshot(context.Background(), cfg, "/ifs/tenant-a/csi",
				"12345=_=_=cluster1=_=_=tenant-a", "restored", 10, "System")

			require.NoError(t, err)
			assert.Equal(t, "tenant-a", lookupZone)
			assert.Equal(t, tc.wantZone, sizeZone)
			assert.Equal(t, tc.wantZone, copyZone)
		})
	}
}

func TestProcessSnapshotTrackingDirectory_DeleteSnapshotRouting(t *testing.T) {
	saveGetZone, saveComponents, saveTrackingName := getZoneByNameFunc, getSnapshotIsiPathComponentsFunc, getSnapshotTrackingDirNameFunc
	saveExists, saveDeleteVolume, saveSubDirs := isVolumeExistentFunc, deleteVolumeFunc, getSubDirectoryCountFunc
	saveUnexport, saveRemove, saveRemoveWithZone := unexportByIDWithZoneFunc, removeSnapshotFunc, removeSnapshotWithZoneFunc
	t.Cleanup(func() {
		getZoneByNameFunc, getSnapshotIsiPathComponentsFunc, getSnapshotTrackingDirNameFunc = saveGetZone, saveComponents, saveTrackingName
		isVolumeExistentFunc, deleteVolumeFunc, getSubDirectoryCountFunc = saveExists, saveDeleteVolume, saveSubDirs
		unexportByIDWithZoneFunc, removeSnapshotFunc, removeSnapshotWithZoneFunc = saveUnexport, saveRemove, saveRemoveWithZone
	})

	getZoneByNameFunc = func(_ *IsilonClusterConfig) func(context.Context, string) (*apiv1.IsiZone, error) {
		return func(context.Context, string) (*apiv1.IsiZone, error) {
			return &apiv1.IsiZone{Path: "/ifs/tenant-a"}, nil
		}
	}
	getSnapshotIsiPathComponentsFunc = func(_ *IsilonClusterConfig) func(string, string) (string, string, string) {
		return func(string, string) (string, string, string) { return "/ifs/tenant-a/csi", "snap1", "vol1" }
	}
	getSnapshotTrackingDirNameFunc = func(_ *IsilonClusterConfig) func(string) string {
		return func(string) string { return ".snap1-tracking" }
	}
	isVolumeExistentFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string, string) bool {
		return func(_ context.Context, _, _, entry string) bool {
			return entry == ".snap1-tracking/"+DeleteSnapshotMarker
		}
	}
	deleteVolumeFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string) error {
		return func(context.Context, string, string) error { return nil }
	}
	getSubDirectoryCountFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string) (int64, error) {
		return func(context.Context, string, string) (int64, error) { return 3, nil }
	}
	unexportByIDWithZoneFunc = func(_ *IsilonClusterConfig) func(context.Context, int, string) error {
		return func(context.Context, int, string) error { return nil }
	}

	for _, zoneAware := range []bool{true, false} {
		var v1Calls, v27Calls int
		var v27Identity, v27Zone string
		removeSnapshotFunc = func(_ *IsilonClusterConfig) func(context.Context, int64, string) error {
			return func(context.Context, int64, string) error { v1Calls++; return nil }
		}
		removeSnapshotWithZoneFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string) error {
			return func(_ context.Context, identity, zone string) error {
				v27Calls++
				v27Identity, v27Zone = identity, zone
				return nil
			}
		}
		client := newSnapshotMockClient()
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", zoneAware, true, client)
		export := &apiv2.Export{ID: 7, Paths: &[]string{"/ifs/tenant-a/.snapshot/snap1/csi/vol1"}}

		err := (&service{}).processSnapshotTrackingDirectoryDuringDeleteVolume(context.Background(), "restored", "tenant-a", export, cfg)

		require.NoError(t, err)
		if zoneAware {
			assert.Equal(t, 1, v27Calls)
			assert.Zero(t, v1Calls)
			assert.Equal(t, "snap1", v27Identity)
			assert.Equal(t, "tenant-a", v27Zone)
		} else {
			assert.Equal(t, 1, v1Calls)
			assert.Zero(t, v27Calls)
		}
	}

	t.Run("unsupported OneFS fails before removing the export and tracking directory", func(t *testing.T) {
		var unexports, trackingDirDeletes, removes int
		unexportByIDWithZoneFunc = func(_ *IsilonClusterConfig) func(context.Context, int, string) error {
			return func(context.Context, int, string) error { unexports++; return nil }
		}
		deleteVolumeFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string) error {
			return func(_ context.Context, _, name string) error {
				if name == ".snap1-tracking" {
					trackingDirDeletes++
				}
				return nil
			}
		}
		removeSnapshotFunc = func(_ *IsilonClusterConfig) func(context.Context, int64, string) error {
			return func(context.Context, int64, string) error { removes++; return nil }
		}
		removeSnapshotWithZoneFunc = func(_ *IsilonClusterConfig) func(context.Context, string, string) error {
			return func(context.Context, string, string) error { removes++; return nil }
		}
		client := newSnapshotMockClient()
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
		client.setAPIVersion(26)
		export := &apiv2.Export{ID: 7, Paths: &[]string{"/ifs/tenant-a/.snapshot/snap1/csi/vol1"}}

		err := (&service{}).processSnapshotTrackingDirectoryDuringDeleteVolume(context.Background(), "restored", "tenant-a", export, cfg)

		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Zero(t, unexports, "the snapshot export must be kept so a retry can finish the cleanup")
		assert.Zero(t, trackingDirDeletes, "the tracking directory must be kept so a retry can finish the cleanup")
		assert.Zero(t, removes, "no v1 or v27 snapshot delete may be attempted")
	})
}

// Driver-raised status errors (for example zone-aware snapshots on OneFS < 9.16) keep
// their code instead of being reported as Internal backend failures.
func TestSnapshotErrorMappingPreservesStatusCodes(t *testing.T) {
	channelErr := status.Error(codes.FailedPrecondition, "zone-aware snapshots require OneFS 9.16 or later (PAPI v27)")
	wrapped := fmt.Errorf("failed to get snapshot id '1', error '%w'", channelErr)

	for name, err := range map[string]error{
		"create":         mapSnapshotCreationError("1", channelErr),
		"lookup":         mapSnapshotLookupError("1", channelErr),
		"wrapped lookup": mapSnapshotLookupError("1", wrapped),
	} {
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
		assert.Contains(t, err.Error(), "zone-aware snapshots require OneFS 9.16 or later", name)
	}

	backendErr := errors.New("connection reset")
	assert.Equal(t, codes.Internal, status.Code(mapSnapshotCreationError("1", backendErr)))
	assert.Equal(t, codes.Internal, status.Code(mapSnapshotLookupError("1", backendErr)))
}

func TestDeleteSnapshot_UnsupportedOneFSReturnsFailedPrecondition(t *testing.T) {
	client := newSnapshotMockClient()
	cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
	client.setAPIVersion(26)
	s := newListSnapshotsService(cfg)

	_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "12345=_=_=cluster1=_=_=tenant-a"})

	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, client.callsTo(v27SnapshotsPath))
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

func TestShouldIncludeSnapshot_DualFilterEvaluation(t *testing.T) {
	ctx := context.Background()
	cfg := &IsilonClusterConfig{ClusterName: "cluster1"}
	snap := apiv1.IsiSnapshot{
		ID:   100,
		Name: "snap1",
		Path: "/ifs/tenant-a/csi/vol1",
	}

	snapIDMatching := "100=_=_=cluster1=_=_=tenant-a"
	snapIDMismatched := "200=_=_=cluster1=_=_=tenant-a"
	srcIDMatching := "vol1=_=_=1=_=_=tenant-a=_=_=cluster1"
	srcIDMismatched := "vol2=_=_=2=_=_=tenant-a=_=_=cluster1"

	// Both present, both match -> true
	assert.True(t, shouldIncludeSnapshot(ctx, &snap, snapIDMatching, srcIDMatching, cfg, "tenant-a", true))

	// Both present, snapID matches but srcID mismatched -> false
	assert.False(t, shouldIncludeSnapshot(ctx, &snap, snapIDMatching, srcIDMismatched, cfg, "tenant-a", true),
		"must return false when source_volume_id does not match, even if snapshot_id matches")

	// Both present, snapID mismatched but srcID matches -> false
	assert.False(t, shouldIncludeSnapshot(ctx, &snap, snapIDMismatched, srcIDMatching, cfg, "tenant-a", true))

	// In v1 mode, snapshotCluster must match cluster
	snapIDOtherCluster := "100=_=_=cluster2=_=_=tenant-a"
	assert.False(t, shouldIncludeSnapshot(ctx, &snap, snapIDOtherCluster, "", cfg, "tenant-a", false),
		"must return false when snapshot cluster does not match in v1 mode")

	// In v1 mode, sourceCluster must match cluster
	srcIDOtherCluster := "vol1=_=_=1=_=_=tenant-a=_=_=cluster2"
	assert.False(t, shouldIncludeSnapshot(ctx, &snap, "", srcIDOtherCluster, cfg, "tenant-a", false),
		"must return false when source cluster does not match in v1 mode")
}

func TestListSnapshots_InvalidSelectedZoneReturnsEmpty(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectZoneError("nonexistent-zone", snapshotAPIError(404, "Zone not found"))
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "nonexistent-zone", true, true, client), threeZones)
	s := newListSnapshotsService(cfg)

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})
	require.NoError(t, err)
	assert.Empty(t, resp.Entries)
	assert.Empty(t, client.callsTo(v27SnapshotsPath), "v27 GetSnapshotsWithZone must not be called with invalid zone")
}

func TestGetSnapshotClusterConfig_DeterministicSorting(t *testing.T) {
	s := &service{
		defaultIsiClusterName: "cluster-b",
		isiClusters:           &sync.Map{},
	}
	s.isiClusters.Store("cluster-c", &IsilonClusterConfig{ClusterName: "cluster-c"})
	s.isiClusters.Store("cluster-a", &IsilonClusterConfig{ClusterName: "cluster-a"})
	s.isiClusters.Store("cluster-b", &IsilonClusterConfig{ClusterName: "cluster-b"})

	clusters, defName, defCfg := s.getSnapshotClusterConfig()
	assert.Equal(t, "cluster-b", defName)
	require.NotNil(t, defCfg)
	assert.Equal(t, "cluster-b", defCfg.ClusterName)

	require.Len(t, clusters, 3)
	assert.Equal(t, "cluster-a", clusters[0].ClusterName)
	assert.Equal(t, "cluster-b", clusters[1].ClusterName)
	assert.Equal(t, "cluster-c", clusters[2].ClusterName)

	all := s.getIsilonClusters()
	require.Len(t, all, 3)
	assert.Equal(t, "cluster-a", all[0].ClusterName)
	assert.Equal(t, "cluster-b", all[1].ClusterName)
	assert.Equal(t, "cluster-c", all[2].ClusterName)
}

func TestZonePathCache_ConcurrentSafeCopy(t *testing.T) {
	cache := &zonePathCache{
		paths: map[string]string{
			"System":   "/ifs",
			"tenant-a": "/ifs/tenant-a",
		},
	}
	entries := cache.entries()
	assert.Len(t, entries, 2)

	// Modifying returned map must not alter cache
	entries["tenant-b"] = "/ifs/tenant-b"
	assert.Len(t, cache.entries(), 2)

	// Concurrent read/set safety
	done := make(chan bool)
	go func() {
		for i := 0; i < 100; i++ {
			_ = cache.entries()
		}
		done <- true
	}()
	go func() {
		for i := 0; i < 100; i++ {
			cache.set(map[string]string{"System": "/ifs"})
		}
		done <- true
	}()
	<-done
	<-done
}

func TestRefreshZonePaths_PreservesCacheOnFailure(t *testing.T) {
	client := newSnapshotMockClient()
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)

	// Call refreshZonePaths where client returns error (no zone list mock)
	refreshZonePaths(context.Background(), cfg)

	// Existing cache must not be wiped out
	assert.True(t, cfg.zonePathCacheLoaded())
	assert.Len(t, cfg.zonePaths.entries(), 3)
}
