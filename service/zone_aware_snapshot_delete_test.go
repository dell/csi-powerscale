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
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	isiapi "github.com/dell/gopowerscale/api"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	apiv2 "github.com/dell/gopowerscale/api/v2"
)

func snapshotNotFoundError(id int64) error {
	return &isiapi.JSONError{StatusCode: 404, Err: []isiapi.Error{{Code: "AEC_NOT_FOUND", Message: fmt.Sprintf("%d snapshot not found", id)}}}
}

// expectSnapshotOnlyInZone answers v27 snapshot GETs with snap when the request names zone and
// with 404 otherwise, as OneFS does for a snapshot in a snapshot-zone-aware access zone. An empty
// zone makes every lookup return 404, as for a snapshot that no longer exists.
func (m *snapshotMockClient) expectSnapshotOnlyInZone(snap apiv1.IsiSnapshot, zone string) {
	inZone := mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		got, ok := params.StringGetOk("zone")
		return zone != "" && ok && strings.EqualFold(got, zone)
	})
	m.On("Get", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, inZone, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		found := snap
		*args.Get(5).(**apiv1.GetIsiSnapshotsResp) = &apiv1.GetIsiSnapshotsResp{SnapshotList: []*apiv1.IsiSnapshot{&found}}
	})
	m.On("Get", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(snapshotNotFoundError(snap.ID)).Run(func(args mock.Arguments) {
		m.record("GET", args)
	})
}

// expectEmptyExportLookup answers export-by-path lookups in zone with no export.
func (m *snapshotMockClient) expectEmptyExportLookup(zone string) {
	m.On("Get", mock.Anything, v2ExportsPath, "", mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		got, ok := params.StringGetOk("zone")
		return ok && got == zone
	}), mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		*args.Get(5).(*apiv2.ExportList) = apiv2.ExportList{}
	})
}

func snapshotGetZones(calls []recordedCall) []string {
	var zones []string
	for _, c := range calls {
		if c.method == "GET" {
			zones = append(zones, c.zone)
		}
	}
	return zones
}

func snapshotDeletes(calls []recordedCall) []recordedCall {
	var out []recordedCall
	for _, c := range calls {
		if c.method == "DELETE" {
			out = append(out, c)
		}
	}
	return out
}

func TestDeleteSnapshot_ZoneAwareWrongZoneInIDDeletesInActualZone(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"}, "tenant-a")
	client.expectZone("tenant-a", "/ifs/tenant-a")
	client.expectEmptyExportLookup("tenant-a")
	client.expectSnapshotDelete(v27SnapshotsPath)
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)
	s := newListSnapshotsService(cfg)

	// Older driver versions recorded the default zone instead of the volume's zone.
	_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=System"})

	require.NoError(t, err)
	calls := client.callsTo(v27SnapshotsPath)
	assert.Equal(t, []string{"System", "tenant-a"}, snapshotGetZones(calls)[:2], "the requested zone is checked first, then the other zones")
	if deletes := snapshotDeletes(calls); assert.Len(t, deletes, 1) {
		assert.Equal(t, recordedCall{method: "DELETE", path: v27SnapshotsPath, id: "64", zone: "tenant-a", hasZone: true}, deletes[0])
	}
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

func TestDeleteSnapshot_DisabledOn916SnapshotInZoneAwareZoneIsNotReportedDeleted(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"}, "tenant-a")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)
	client.setAPIVersion(mockModernPAPIVersion)
	s := newListSnapshotsService(cfg)

	_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=tenant-a"})

	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "zoneAwareSnapshot: true")
	calls := client.callsTo(v27SnapshotsPath)
	if assert.NotEmpty(t, calls) {
		assert.False(t, calls[0].hasZone, "zoneAwareSnapshot=false sends the lookup without a zone")
	}
	assert.Equal(t, []string{"", "tenant-a"}, snapshotGetZones(calls), "System is not re-checked; the search stops at the zone holding the snapshot")
	assert.Empty(t, snapshotDeletes(calls), "a snapshot outside the driver's zone is never deleted")
}

func TestDeleteSnapshot_ZoneAwareNotFoundInAnyZoneIsIdempotent(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)
	s := newListSnapshotsService(cfg)

	resp, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=tenant-a"})

	require.NoError(t, err)
	assert.NotNil(t, resp)
	calls := client.callsTo(v27SnapshotsPath)
	assert.Equal(t, []string{"tenant-a", "System", "tenant-b"}, snapshotGetZones(calls))
	assert.Empty(t, snapshotDeletes(calls))
}

func TestDeleteSnapshot_NotFoundWithoutZoneListIsNotReportedDeleted(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), map[string]string{})
	s := newListSnapshotsService(cfg)

	_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=tenant-a"})

	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Len(t, client.callsTo(zonesPath), 1, "the zone list is reloaded once before giving up")
	assert.Empty(t, snapshotDeletes(client.callsTo(v27SnapshotsPath)))
}

func TestDeleteSnapshot_ZoneCheckFailureIsNotReportedDeleted(t *testing.T) {
	client := newSnapshotMockClient()
	client.On("Get", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		zone, _ := params.StringGetOk("zone")
		return zone == "System"
	}), mock.Anything, mock.Anything).Return(errors.New("connection reset")).Run(func(args mock.Arguments) {
		client.record("GET", args)
	})
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), threeZones)
	s := newListSnapshotsService(cfg)

	_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=tenant-a"})

	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Contains(t, err.Error(), "connection reset")
}

func TestDeleteSnapshot_TenantIdentitySkipsZonesItCannotAddress(t *testing.T) {
	client := newSnapshotMockClient()
	client.On("Get", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		zone, _ := params.StringGetOk("zone")
		return zone == "System"
	}), mock.Anything, mock.Anything).Return(&isiapi.JSONError{StatusCode: 400, Err: []isiapi.Error{{Code: "AEC_BAD_REQUEST", Message: "Cannot change access zones unless starting from the System access zone."}}}).Run(func(args mock.Arguments) {
		client.record("GET", args)
	})
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), map[string]string{
		"System": "/ifs", "tenant-a": "/ifs/tenant-a",
	})
	s := newListSnapshotsService(cfg)

	resp, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=tenant-a"})

	require.NoError(t, err)
	assert.NotNil(t, resp)
}

func TestDeleteSnapshot_LegacyChannelNotFoundIsIdempotentWithoutZoneChecks(t *testing.T) {
	client := newSnapshotMockClient()
	client.On("Get", mock.Anything, onPath(v1SnapshotsPath), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(snapshotNotFoundError(64)).Run(func(args mock.Arguments) {
		client.record("GET", args)
	})
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", false, true, client), threeZones)
	s := newListSnapshotsService(cfg)

	resp, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=tenant-a"})

	require.NoError(t, err)
	assert.NotNil(t, resp)
	assert.Len(t, client.callsTo(v1SnapshotsPath), 1)
	assert.Empty(t, client.callsTo(v27SnapshotsPath), "below PAPI v27 no zone filters lookups, so not found means deleted")
}

func zoneChangeDeniedError() error {
	return &isiapi.JSONError{StatusCode: 400, Err: []isiapi.Error{{Code: "AEC_BAD_REQUEST", Message: "Cannot change access zones unless starting from the System access zone."}}}
}

// denyZones answers v27 snapshot requests that name any of zones with the 400 OneFS returns
// when a tenant-zone identity addresses another access zone. Register it before other expectations.
func (m *snapshotMockClient) denyZones(zones ...string) {
	named := mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		got, ok := params.StringGetOk("zone")
		if !ok {
			return false
		}
		for _, z := range zones {
			if strings.EqualFold(got, z) {
				return true
			}
		}
		return false
	})
	for _, method := range []string{"Get", "Delete"} {
		args := []interface{}{mock.Anything, onPath(v27SnapshotsPath), mock.Anything, named, mock.Anything, mock.Anything}
		call := m.On(method, args...).Return(zoneChangeDeniedError())
		verb := strings.ToUpper(method)
		call.Run(func(a mock.Arguments) { m.record(verb, a) })
	}
	postArgs := []interface{}{mock.Anything, onPath(v27SnapshotsPath), mock.Anything, named, mock.Anything, mock.Anything, mock.Anything}
	m.On("Post", postArgs...).Return(zoneChangeDeniedError()).Run(func(a mock.Arguments) { m.record("POST", a) })
}

var tenantOnlyZones = map[string]string{"tenant-a": "/ifs/tenant-a"}

func TestDeleteSnapshot_TenantIdentityWrongZoneInIDDeletesInOwnZone(t *testing.T) {
	client := newSnapshotMockClient()
	client.denyZones("System")
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"}, "tenant-a")
	client.expectZone("tenant-a", "/ifs/tenant-a")
	client.expectEmptyExportLookup("tenant-a")
	client.expectSnapshotDelete(v27SnapshotsPath)
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), tenantOnlyZones)
	s := newListSnapshotsService(cfg)

	_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=System"})

	require.NoError(t, err)
	calls := client.callsTo(v27SnapshotsPath)
	assert.Equal(t, []string{"System", "tenant-a"}, snapshotGetZones(calls)[:2])
	if deletes := snapshotDeletes(calls); assert.Len(t, deletes, 1) {
		assert.Equal(t, "tenant-a", deletes[0].zone)
	}
}

func TestDeleteSnapshot_TenantIdentityWrongZoneInIDNotInOwnZoneIsIdempotent(t *testing.T) {
	client := newSnapshotMockClient()
	client.denyZones("System")
	client.expectSnapshotOnlyInZone(apiv1.IsiSnapshot{ID: 64}, "")
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), tenantOnlyZones)
	s := newListSnapshotsService(cfg)

	resp, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "64=_=_=cluster1=_=_=System"})

	require.NoError(t, err, "a snapshot outside the identity's zone cannot be managed by it, so the request does not stay stuck")
	assert.NotNil(t, resp)
	assert.Empty(t, snapshotDeletes(client.callsTo(v27SnapshotsPath)))
}

func TestTenantIdentityOtherZoneIsFailedPrecondition(t *testing.T) {
	newTenant := func() (*snapshotMockClient, *IsilonClusterConfig) {
		client := newSnapshotMockClient()
		client.denyZones("System")
		client.expectZoneError("System", zoneChangeDeniedError())
		cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), tenantOnlyZones)
		return client, cfg
	}
	assertHint := func(t *testing.T, err error) {
		require.Error(t, err)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, err.Error(), "set accessZone in the secret")
	}

	t.Run("unfiltered ListSnapshots with accessZone omitted is not silently empty", func(t *testing.T) {
		_, cfg := newTenant()
		_, err := newListSnapshotsService(cfg).ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})
		assertHint(t, err)
	})
	t.Run("ListSnapshots when the zone is cached but cannot be addressed", func(t *testing.T) {
		_, cfg := newTenant()
		cfg.zonePaths.set(map[string]string{"System": "/ifs", "tenant-a": "/ifs/tenant-a"})
		_, err := newListSnapshotsService(cfg).ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})
		assertHint(t, err)
	})
	t.Run("snapshot lookup", func(t *testing.T) {
		_, cfg := newTenant()
		_, err := getSnapshotForConfig(context.Background(), cfg, "64", "System")
		assertHint(t, mapSnapshotLookupError("req-1", err))
	})
	t.Run("snapshot creation", func(t *testing.T) {
		_, cfg := newTenant()
		_, err := createSnapshotForConfig(context.Background(), cfg, "/ifs/csi/vol1", "snap1", "System")
		assertHint(t, mapSnapshotCreationError("req-1", err))
	})
	t.Run("snapshot deletion", func(t *testing.T) {
		_, cfg := newTenant()
		assertHint(t, deleteSnapshotForConfig(context.Background(), cfg, 64, "System"))
	})
	t.Run("other errors are returned unchanged", func(t *testing.T) {
		backend := errors.New("connection reset")
		assert.Same(t, backend, zoneAccessDeniedError(backend, "cluster1", "System"))
		assert.NoError(t, zoneAccessDeniedError(nil, "cluster1", "System"))
	})
}
