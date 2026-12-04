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
	"fmt"
	"testing"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	id "github.com/dell/csi-powerscale/v2/common/utils/identifiers"
	apiv1 "github.com/dell/gopowerscale/api/v1"
)

// TestDowngrade_ZoneCorrectedSnapshotIDCompatibility tests Scenario 43:
// A downgraded driver or legacy consumer that handles snapshot IDs receives a
// zone-corrected snapshot ID (format: <snapshot-id>=_=_=<cluster>=_=_=<zone>).
// Verifies that the identifier parser correctly extracts the numerical snapshot ID
// and cluster name, allowing operations to proceed without failure.
func TestDowngrade_ZoneCorrectedSnapshotIDCompatibility(t *testing.T) {
	ctx := context.Background()

	t.Run("parses zone-corrected 3-token snapshot ID", func(t *testing.T) {
		snapID, cluster, zone, err := id.ParseNormalizedSnapshotID(ctx, "98765=_=_=pscale-195-main=_=_=ns-snap")
		require.NoError(t, err)
		assert.Equal(t, "98765", snapID)
		assert.Equal(t, "pscale-195-main", cluster)
		assert.Equal(t, "ns-snap", zone)
	})

	t.Run("legacy single-token snapshot ID without cluster or zone", func(t *testing.T) {
		snapID, cluster, zone, err := id.ParseNormalizedSnapshotID(ctx, "98765")
		require.NoError(t, err)
		assert.Equal(t, "98765", snapID)
		assert.Empty(t, cluster)
		assert.Empty(t, zone)
	})

	t.Run("delete snapshot using zone-corrected snapshot ID succeeds", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, apiv1.IsiSnapshot{ID: 98765, Name: "snap1"})
		client.expectSnapshotDelete(v1SnapshotsPath)
		cfg := newZoneSnapshotClusterConfig("pscale-195-main", "System", false, true, client)

		err := deleteSnapshotForConfig(ctx, cfg, 98765, "ns-snap")
		assert.NoError(t, err)
		assert.Len(t, client.callsTo(v1SnapshotsPath), 2)
	})
}

// TestDowngrade_ReNormalizeSnapshotDefaultZone tests Scenario 44:
// When a driver runs with zone-awareness disabled or in a downgraded configuration,
// snapshots whose paths do not match any cached tenant zone are re-normalized
// with the default zone attribution (System / driver default).
func TestDowngrade_ReNormalizeSnapshotDefaultZone(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v1SnapshotsPath,
		apiv1.IsiSnapshot{ID: 201, Name: "snap-sys", Path: "/ifs/data/csi/vol1"},
		apiv1.IsiSnapshot{ID: 202, Name: "snap-other", Path: "/ifs/unmapped/vol2"},
	)
	client.expectExportGet(10, "System")

	// Configured with only System zone path
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client),
		map[string]string{"System": "/ifs"})
	s := newListSnapshotsService(cfg)

	resp, err := s.ListSnapshots(ctx, &csi.ListSnapshotsRequest{})
	require.NoError(t, err)
	require.Len(t, resp.Entries, 2)

	// Both snapshots resolve under /ifs to "System" zone
	for _, entry := range resp.Entries {
		assert.Contains(t, entry.Snapshot.SnapshotId, "System")
	}
}

// TestPerformance_ListSnapshots1000LatencyUnder2Seconds tests Scenario 45:
// NFR-1 requirement: ListSnapshots latency < 2s (p95) with 1,000 snapshots.
// Verifies that with bulk export prefetch enabled, listing 1,000 snapshots completes
// well within the 2-second target.
func TestPerformance_ListSnapshots1000LatencyUnder2Seconds(t *testing.T) {
	ctx := context.Background()
	const count = 1000

	snapshots := make([]apiv1.IsiSnapshot, count)
	for i := 0; i < count; i++ {
		snapshots[i] = apiv1.IsiSnapshot{
			ID:   int64(1000 + i),
			Name: fmt.Sprintf("snap-%04d", i),
			Path: fmt.Sprintf("/ifs/tenant-a/csi/vol-%04d", i%50),
		}
	}

	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, snapshots...)
	client.expectExportGet(42, "tenant-a")

	cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
	s := newListSnapshotsService(cfg)

	start := time.Now()
	resp, err := s.ListSnapshots(ctx, &csi.ListSnapshotsRequest{})
	duration := time.Since(start)

	require.NoError(t, err)
	require.Len(t, resp.Entries, count)

	assert.Less(t, duration, 2*time.Second, "ListSnapshots for 1,000 snapshots must complete in < 2s (NFR-1)")
	t.Logf("ListSnapshots for %d snapshots completed in %v", count, duration)

	// Verify that bulk export prefetch occurred exactly once for the zone
	exportCalls := client.callsTo(v2ExportsPath)
	assert.Len(t, exportCalls, 1, "bulk export prefetch must be called once instead of 1,000 per-snapshot lookups")
}

// TestBrownfield_PreExistingSnapshotBeforeZoneEnablement tests Scenario 50:
// Pre-existing snapshots created before zone-aware snapshot enablement reside on
// the cluster without zone encoding. Verifies that when zone-awareness is enabled,
// the driver can query and retrieve them.
func TestBrownfield_PreExistingSnapshotBeforeZoneEnablement(t *testing.T) {
	ctx := context.Background()

	t.Run("lookup brownfield snapshot via v27", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath,
			apiv1.IsiSnapshot{
				ID:   5001,
				Name: "brownfield-snap-1",
				Path: "/ifs/tenant-a/csi/pre-existing-vol",
			},
		)
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)

		snap, err := getSnapshotForConfig(ctx, cfg, "5001", "tenant-a")
		require.NoError(t, err)
		assert.Equal(t, int64(5001), snap.ID)
		assert.Equal(t, "brownfield-snap-1", snap.Name)
	})

	t.Run("delete brownfield snapshot via v27", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotDelete(v27SnapshotsPath)
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)

		err := deleteSnapshotForConfig(ctx, cfg, 5001, "tenant-a")
		assert.NoError(t, err)
		assert.Len(t, client.callsTo(v27SnapshotsPath), 1)
	})
}

// TestListSnapshots_ServerSideZoneFilteredReturnsOnlySelectedZone tests Scenario 49:
// When zoneAwareSnapshot=true, ListSnapshots passes the selected access zone to the
// PAPI v27 endpoint (?zone=<selectedZone>). Server-side filtering on OneFS ensures only
// snapshots in that access zone are returned, and the CSI driver returns only those snapshots
// without client-side cross-zone leakage.
func TestListSnapshots_ServerSideZoneFilteredReturnsOnlySelectedZone(t *testing.T) {
	ctx := context.Background()

	t.Run("tenant zone returns only tenant-scoped snapshots", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath,
			apiv1.IsiSnapshot{ID: 301, Name: "tenant-snap-1", Path: "/ifs/tenant-a/csi/vol1"},
			apiv1.IsiSnapshot{ID: 302, Name: "tenant-snap-2", Path: "/ifs/tenant-a/csi/vol2"},
		)
		client.expectExportGet(15, "tenant-a")
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
		s := newListSnapshotsService(cfg)

		resp, err := s.ListSnapshots(ctx, &csi.ListSnapshotsRequest{})
		require.NoError(t, err)
		require.Len(t, resp.Entries, 2)

		for _, entry := range resp.Entries {
			assert.Contains(t, entry.Snapshot.SnapshotId, "tenant-a")
			assert.NotContains(t, entry.Snapshot.SnapshotId, "System")
			assert.NotContains(t, entry.Snapshot.SnapshotId, "tenant-b")
		}

		calls := client.callsTo(v27SnapshotsPath)
		require.Len(t, calls, 1)
		assert.Equal(t, "tenant-a", calls[0].zone)
	})

	t.Run("System zone returns only System-scoped snapshots", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath,
			apiv1.IsiSnapshot{ID: 401, Name: "sys-snap-1", Path: "/ifs/data/csi/vol1"},
			apiv1.IsiSnapshot{ID: 402, Name: "sys-snap-2", Path: "/ifs/data/csi/vol2"},
		)
		client.expectExportGet(16, "System")
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", true, true, client)
		s := newListSnapshotsService(cfg)

		resp, err := s.ListSnapshots(ctx, &csi.ListSnapshotsRequest{})
		require.NoError(t, err)
		require.Len(t, resp.Entries, 2)

		for _, entry := range resp.Entries {
			assert.Contains(t, entry.Snapshot.SnapshotId, "System")
			assert.NotContains(t, entry.Snapshot.SnapshotId, "tenant-a")
		}

		calls := client.callsTo(v27SnapshotsPath)
		require.Len(t, calls, 1)
		assert.Equal(t, "System", calls[0].zone)
	})
}
