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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	csmlog "github.com/dell/csmlog"

	isi "github.com/dell/gopowerscale"
	isiapi "github.com/dell/gopowerscale/api"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	apiv2 "github.com/dell/gopowerscale/api/v2"
	v2 "github.com/dell/gopowerscale/api/v2"
	isimocks "github.com/dell/gopowerscale/mocks"
)

const (
	v1SnapshotsPath  = "platform/1/snapshot/snapshots"
	v27SnapshotsPath = "platform/27/snapshot/snapshots"
	v2ExportsPath    = "platform/2/protocols/nfs/exports"
)

// recordedCall is one api.Client request seen by the mock OneFS client.
type recordedCall struct {
	method  string
	path    string
	id      string
	zone    string
	hasZone bool
}

// snapshotMockClient wraps the gopowerscale mock client and records every
// snapshot and export request so tests can assert which channel was used.
type snapshotMockClient struct {
	*isimocks.Client
	mu            sync.Mutex
	calls         []recordedCall
	snapshotPaths []string
}

func newSnapshotMockClient() *snapshotMockClient {
	c := &isimocks.Client{}
	c.On("APIVersion").Return(mockModernPAPIVersion).Maybe()
	return &snapshotMockClient{Client: c}
}

func (m *snapshotMockClient) setAPIVersion(v uint8) {
	for _, call := range m.ExpectedCalls {
		if call.Method == "APIVersion" {
			call.ReturnArguments = mock.Arguments{v}
			return
		}
	}
	m.On("APIVersion").Return(v).Maybe()
}

func (m *snapshotMockClient) record(method string, args mock.Arguments) {
	params := args.Get(3).(isiapi.OrderedValues)
	zone, hasZone := params.StringGetOk("zone")
	path, id := args.String(1), args.String(2)
	// v1 item requests embed the snapshot ID in the path; normalize them so
	// v1 and v27 calls can be compared the same way.
	for _, base := range []string{v1SnapshotsPath, v27SnapshotsPath} {
		if suffix, ok := strings.CutPrefix(path, base+"/"); ok && id == "" {
			path, id = base, suffix
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, recordedCall{method: method, path: path, id: id, zone: zone, hasZone: hasZone})
}

// onPath matches a request on the given collection path or one of its items.
func onPath(base string) interface{} {
	return mock.MatchedBy(func(path string) bool {
		return path == base || strings.HasPrefix(path, base+"/")
	})
}

func (m *snapshotMockClient) callsTo(path string) []recordedCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []recordedCall
	for _, c := range m.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

// expectSnapshotGet answers GET requests on the given snapshot path with the given snapshots.
func (m *snapshotMockClient) expectSnapshotGet(path string, snapshots ...apiv1.IsiSnapshot) {
	m.On("Get", mock.Anything, onPath(path), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		resp := &apiv1.GetIsiSnapshotsResp{}
		m.mu.Lock()
		for _, snap := range snapshots {
			m.snapshotPaths = append(m.snapshotPaths, snap.Path)
		}
		m.mu.Unlock()
		for i := range snapshots {
			snap := snapshots[i]
			resp.SnapshotList = append(resp.SnapshotList, &snap)
		}
		*args.Get(5).(**apiv1.GetIsiSnapshotsResp) = resp
	})
}

// expectExportGet answers export lookups with an export in the given zone. Single-export
// lookups get one export; zone export listings get one export per listed snapshot path.
func (m *snapshotMockClient) expectExportGet(exportID int, zone string) {
	m.On("Get", mock.Anything, v2ExportsPath, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		switch out := args.Get(5).(type) {
		case *apiv2.ExportList:
			*out = apiv2.ExportList{&apiv2.Export{ID: exportID, Zone: zone}}
		case *apiv2.Exports:
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, path := range m.snapshotPaths {
				paths := []string{path}
				out.Exports = append(out.Exports, &apiv2.Export{ID: exportID, Zone: zone, Paths: &paths})
			}
		}
	})
}

func (m *snapshotMockClient) expectSnapshotPost(path string, created apiv1.IsiSnapshot) {
	m.On("Post", mock.Anything, onPath(path), mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("POST", args)
		snap := created
		*args.Get(6).(**apiv1.IsiSnapshot) = &snap
	})
}

func (m *snapshotMockClient) expectSnapshotDelete(path string) {
	m.On("Delete", mock.Anything, onPath(path), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("DELETE", args)
	})
}

// rejectUnexpected records any request without a matching expectation and fails
// it, so a request on the wrong channel shows up as an assertion failure rather
// than a mock panic. It must be registered after the specific expectations.
func (m *snapshotMockClient) rejectUnexpected() {
	unexpected := errors.New("unexpected OneFS request")
	m.On("Get", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(unexpected).Run(func(args mock.Arguments) {
		m.record("GET", args)
	})
	m.On("Post", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(unexpected).Run(func(args mock.Arguments) {
		m.record("POST", args)
	})
	m.On("Delete", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(unexpected).Run(func(args mock.Arguments) {
		m.record("DELETE", args)
	})
	m.On("Put", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(unexpected).Run(func(args mock.Arguments) {
		m.record("PUT", args)
	})
}

const (
	// mockLegacyPAPIVersion represents an older PAPI version (< 27, e.g. OneFS 8.2)
	mockLegacyPAPIVersion uint8 = 3

	// mockModernPAPIVersion represents a PAPI version >= 27 (OneFS 9.16+)
	mockModernPAPIVersion uint8 = 27
)

func newZoneSnapshotClusterConfig(name, accessZone string, zoneAware, isDefault bool, client *snapshotMockClient) *IsilonClusterConfig {
	client.rejectUnexpected()
	if !zoneAware {
		client.setAPIVersion(mockLegacyPAPIVersion)
	} else {
		client.setAPIVersion(mockModernPAPIVersion)
	}
	return &IsilonClusterConfig{
		ClusterName:       name,
		AccessZone:        accessZone,
		ZoneAwareSnapshot: &zoneAware,
		IsDefault:         &isDefault,
		isiSvc:            &isiService{client: &isi.Client{API: client}},
	}
}

func TestIsiServiceZoneAwareSnapshotMethods(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, apiv1.IsiSnapshot{ID: 12345, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"})
	client.expectSnapshotPost(v27SnapshotsPath, apiv1.IsiSnapshot{ID: 12345, Name: "snap1"})
	client.expectSnapshotDelete(v27SnapshotsPath)
	client.rejectUnexpected()
	svc := &isiService{client: &isi.Client{API: client}}

	snapshot, err := svc.GetSnapshotWithZone(ctx, "12345", "tenant-a")
	assert.NoError(t, err)
	if assert.NotNil(t, snapshot) {
		assert.Equal(t, int64(12345), snapshot.ID)
	}

	snapshots, err := svc.GetSnapshotsWithZone(ctx, "tenant-a")
	assert.NoError(t, err)
	assert.Len(t, snapshots, 1)

	created, err := svc.CreateSnapshotWithZone(ctx, "/ifs/tenant-a/data/vol1", "snap1", "tenant-a")
	assert.NoError(t, err)
	if assert.NotNil(t, created) {
		assert.Equal(t, int64(12345), created.ID)
	}

	assert.NoError(t, svc.DeleteSnapshotWithZone(ctx, "12345", "tenant-a"))

	calls := client.callsTo(v27SnapshotsPath)
	if assert.Len(t, calls, 4) {
		assert.Equal(t, recordedCall{method: "GET", path: v27SnapshotsPath, id: "12345", zone: "tenant-a", hasZone: true}, calls[0])
		assert.Equal(t, recordedCall{method: "GET", path: v27SnapshotsPath, zone: "tenant-a", hasZone: true}, calls[1])
		assert.Equal(t, recordedCall{method: "POST", path: v27SnapshotsPath, zone: "tenant-a", hasZone: true}, calls[2])
		assert.Equal(t, recordedCall{method: "DELETE", path: v27SnapshotsPath, id: "12345", zone: "tenant-a", hasZone: true}, calls[3])
	}
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

func TestZoneAwareSnapshotEnabled(t *testing.T) {
	enabled, disabled := true, false
	assert.True(t, (&IsilonClusterConfig{ZoneAwareSnapshot: &enabled}).zoneAwareSnapshotEnabled())
	assert.False(t, (&IsilonClusterConfig{ZoneAwareSnapshot: &disabled}).zoneAwareSnapshotEnabled())
	assert.False(t, (&IsilonClusterConfig{}).zoneAwareSnapshotEnabled())
}

func TestSnapshotLookupRouting(t *testing.T) {
	snap := apiv1.IsiSnapshot{ID: 12345, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"}
	for _, tc := range []struct {
		name        string
		zoneAware   bool
		papiVersion uint8
		zone        string
		wantPath    string
		wantZone    string
		wantErr     bool
	}{
		{name: "enabled tenant zone uses v27", zoneAware: true, zone: "tenant-a", wantPath: v27SnapshotsPath, wantZone: "tenant-a"},
		{name: "enabled System zone uses v27", zoneAware: true, zone: "System", wantPath: v27SnapshotsPath, wantZone: "System"},
		{name: "disabled on older array uses v1 without zone", zoneAware: false, zone: "tenant-a", wantPath: v1SnapshotsPath},
		{name: "disabled on OneFS 9.16+ uses v27 without zone query", zoneAware: false, papiVersion: mockModernPAPIVersion, zone: "tenant-a", wantPath: v27SnapshotsPath, wantZone: ""},
		{name: "enabled on older array is rejected", zoneAware: true, papiVersion: mockLegacyPAPIVersion, zone: "tenant-a", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := newSnapshotMockClient()
			if !tc.wantErr {
				client.expectSnapshotGet(tc.wantPath, snap)
			}
			cfg := newZoneSnapshotClusterConfig("cluster1", "System", tc.zoneAware, true, client)
			if tc.papiVersion != 0 {
				client.setAPIVersion(tc.papiVersion)
			}

			got, err := getSnapshotForConfig(ctx, cfg, "12345", tc.zone)
			if tc.wantErr {
				assert.Error(t, err)
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
				return
			}
			if assert.NoError(t, err) {
				assert.Equal(t, int64(12345), got.ID)
			}

			got, err = getSnapshotFunc(cfg, tc.zone)(ctx, "12345")
			if assert.NoError(t, err) {
				assert.Equal(t, int64(12345), got.ID)
			}

			sourcePath, err := snapshotSourceVolumeIsiPathForConfig(ctx, cfg, "12345", tc.zone)
			assert.NoError(t, err)
			assert.Equal(t, "/ifs/tenant-a/data", sourcePath)

			calls := client.callsTo(tc.wantPath)
			assert.Len(t, calls, 3)
			for _, c := range calls {
				assert.Equal(t, "12345", c.id)
				assert.Equal(t, tc.wantZone != "", c.hasZone)
				assert.Equal(t, tc.wantZone, c.zone)
			}
		})
	}
}

func TestSnapshotCreateRouting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		zoneAware   bool
		papiVersion uint8
		zone        string
		wantPath    string
		wantZone    string
		wantErr     bool
	}{
		{name: "enabled uses v27 with the source volume zone", zoneAware: true, zone: "tenant-a", wantPath: v27SnapshotsPath, wantZone: "tenant-a"},
		{name: "enabled System zone uses v27", zoneAware: true, zone: "System", wantPath: v27SnapshotsPath, wantZone: "System"},
		{name: "disabled on older array uses v1 without zone", zoneAware: false, zone: "tenant-a", wantPath: v1SnapshotsPath},
		{name: "disabled on OneFS 9.16+ uses v27 without zone query", zoneAware: false, papiVersion: mockModernPAPIVersion, zone: "tenant-a", wantPath: v27SnapshotsPath, wantZone: ""},
		{name: "enabled on older array is rejected", zoneAware: true, papiVersion: mockLegacyPAPIVersion, zone: "tenant-a", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newSnapshotMockClient()
			if !tc.wantErr {
				client.expectSnapshotPost(tc.wantPath, apiv1.IsiSnapshot{ID: 12345, Name: "snap1"})
			}
			cfg := newZoneSnapshotClusterConfig("cluster1", "System", tc.zoneAware, true, client)
			if tc.papiVersion != 0 {
				client.setAPIVersion(tc.papiVersion)
			}

			created, err := createSnapshotForConfig(context.Background(), cfg, "/ifs/tenant-a/data/vol1", "snap1", tc.zone)
			if tc.wantErr {
				assert.Error(t, err)
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
				return
			}

			if assert.NoError(t, err) {
				assert.Equal(t, int64(12345), created.ID)
			}
			calls := client.callsTo(tc.wantPath)
			if assert.Len(t, calls, 1) {
				assert.Equal(t, tc.wantZone != "", calls[0].hasZone)
				assert.Equal(t, tc.wantZone, calls[0].zone)
			}
		})
	}
}

func TestSnapshotDeleteRouting(t *testing.T) {
	t.Run("enabled uses v27 with the snapshot zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotDelete(v27SnapshotsPath)
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", true, true, client)

		assert.NoError(t, deleteSnapshotForConfig(context.Background(), cfg, 12345, "tenant-b"))

		calls := client.callsTo(v27SnapshotsPath)
		if assert.Len(t, calls, 1) {
			assert.Equal(t, recordedCall{method: "DELETE", path: v27SnapshotsPath, id: "12345", zone: "tenant-b", hasZone: true}, calls[0])
		}
	})

	t.Run("disabled on OneFS 9.16+ uses v27 without zone query", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotDelete(v27SnapshotsPath)
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", false, true, client)
		client.setAPIVersion(mockModernPAPIVersion)

		assert.NoError(t, deleteSnapshotForConfig(context.Background(), cfg, 12345, "tenant-b"))

		calls := client.callsTo(v27SnapshotsPath)
		if assert.Len(t, calls, 1) {
			assert.Equal(t, recordedCall{method: "DELETE", path: v27SnapshotsPath, id: "12345", zone: "", hasZone: false}, calls[0])
		}
	})

	t.Run("enabled on older array is rejected", func(t *testing.T) {
		client := newSnapshotMockClient()
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", true, true, client)
		client.setAPIVersion(mockLegacyPAPIVersion)

		err := deleteSnapshotForConfig(context.Background(), cfg, 12345, "tenant-b")
		assert.Error(t, err)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	})

	t.Run("disabled uses v1 without zone", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v1SnapshotsPath, apiv1.IsiSnapshot{ID: 12345, Name: "snap1"})
		client.expectSnapshotDelete(v1SnapshotsPath)
		cfg := newZoneSnapshotClusterConfig("cluster1", "System", false, true, client)

		require.NoError(t, deleteSnapshotForConfig(context.Background(), cfg, 12345, "tenant-b"))

		for _, c := range client.callsTo(v1SnapshotsPath) {
			assert.False(t, c.hasZone)
		}
		assert.Empty(t, client.callsTo(v27SnapshotsPath))
	})
}

func newListSnapshotsService(defaultCfg *IsilonClusterConfig, others ...*IsilonClusterConfig) *service {
	s := &service{
		defaultIsiClusterName: defaultCfg.ClusterName,
		opts:                  Opts{AccessZone: "System"},
		isiClusters:           &sync.Map{},
	}
	s.isiClusters.Store(defaultCfg.ClusterName, defaultCfg)
	for _, cfg := range others {
		s.isiClusters.Store(cfg.ClusterName, cfg)
	}
	return s
}

func TestListSnapshots_ZoneAwareDefaultClusterOnly(t *testing.T) {
	for _, zone := range []string{"tenant-a", "System"} {
		t.Run(zone, func(t *testing.T) {
			defaultClient := newSnapshotMockClient()
			defaultClient.expectSnapshotGet(v27SnapshotsPath,
				apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/zone/data/vol1"},
				apiv1.IsiSnapshot{ID: 102, Name: "snap2", Path: "/ifs/zone/data/vol2"},
			)
			defaultClient.expectExportGet(7, zone)
			otherClient := newSnapshotMockClient()
			s := newListSnapshotsService(
				newZoneSnapshotClusterConfig("cluster1", zone, true, true, defaultClient),
				newZoneSnapshotClusterConfig("cluster2", "tenant-b", true, false, otherClient),
			)

			resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

			require.NoError(t, err)
			if assert.Len(t, resp.Entries, 2) {
				assert.Equal(t, "101=_=_=cluster1=_=_="+zone, resp.Entries[0].Snapshot.SnapshotId)
				assert.Equal(t, "102=_=_=cluster1=_=_="+zone, resp.Entries[1].Snapshot.SnapshotId)
				assert.Equal(t, "vol1=_=_=7=_=_="+zone+"=_=_=cluster1", resp.Entries[0].Snapshot.SourceVolumeId)
			}

			listCalls := defaultClient.callsTo(v27SnapshotsPath)
			if assert.Len(t, listCalls, 1) {
				assert.Equal(t, zone, listCalls[0].zone)
			}
			for _, c := range defaultClient.callsTo(v2ExportsPath) {
				assert.Equal(t, zone, c.zone, "export lookup must be scoped to the selected zone")
			}
			assert.Empty(t, defaultClient.callsTo(v1SnapshotsPath))
			assert.Empty(t, otherClient.calls, "non-default clusters must not be queried")
		})
	}
}

func TestListSnapshots_DisabledKeepsLegacyV1Listing(t *testing.T) {
	firstClient := newSnapshotMockClient()
	firstClient.expectSnapshotGet(v1SnapshotsPath, apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/data/vol1"})
	firstClient.expectExportGet(1, "System")
	secondClient := newSnapshotMockClient()
	secondClient.expectSnapshotGet(v1SnapshotsPath, apiv1.IsiSnapshot{ID: 201, Name: "snap2", Path: "/ifs/data/vol2"})
	secondClient.expectExportGet(2, "System")
	s := newListSnapshotsService(
		newZoneSnapshotClusterConfig("cluster1", "tenant-a", false, true, firstClient),
		newZoneSnapshotClusterConfig("cluster2", "tenant-b", false, false, secondClient),
	)

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	require.NoError(t, err)
	assert.NotEmpty(t, resp.Entries)
	for _, client := range []*snapshotMockClient{firstClient, secondClient} {
		for _, c := range client.callsTo(v1SnapshotsPath) {
			assert.False(t, c.hasZone)
		}
		assert.Empty(t, client.callsTo(v27SnapshotsPath))
	}
}

func TestListSnapshots_DisabledOn916UsesV27WithoutZoneQuery(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/data/vol1"})
	client.expectExportGet(1, "System")
	cfg := newZoneSnapshotClusterConfig("cluster1", "System", false, true, client)
	client.setAPIVersion(mockModernPAPIVersion)
	s := newListSnapshotsService(cfg)

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	require.NoError(t, err)
	assert.NotEmpty(t, resp.Entries)
	calls := client.callsTo(v27SnapshotsPath)
	if assert.Len(t, calls, 1) {
		assert.False(t, calls[0].hasZone, "v27 call must not pass zone query when zoneAwareSnapshot=false")
	}
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

func TestListSnapshots_EnabledOnOlderArrayIsRejected(t *testing.T) {
	client := newSnapshotMockClient()
	cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
	client.setAPIVersion(mockLegacyPAPIVersion)
	s := newListSnapshotsService(cfg)

	_, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	assert.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// captureLogs redirects csmlog output for the duration of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	csmlog.SetOutput(buf)
	t.Cleanup(func() { csmlog.SetOutput(os.Stderr) })
	return buf
}

func TestListSnapshots_ZoneAwareBackendErrorIsReturnedWithoutV1Fallback(t *testing.T) {
	backendErr := &isiapi.JSONError{StatusCode: 404, Err: []isiapi.Error{{Code: "AEC_NOT_FOUND", Message: "Path not found"}}}
	client := newSnapshotMockClient()
	client.On("Get", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(backendErr).Run(func(args mock.Arguments) {
		client.record("GET", args)
	})
	s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))

	resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

	assert.Nil(t, resp)
	st, ok := status.FromError(err)
	if assert.True(t, ok, "expected a gRPC status error, got %v", err) {
		assert.Equal(t, codes.Internal, st.Code())
		assert.Contains(t, st.Message(), "Path not found")
	}
	assert.Len(t, client.callsTo(v27SnapshotsPath), 1)
	assert.Empty(t, client.callsTo(v1SnapshotsPath), "a v27 failure must not be retried through v1")
}

func TestSnapshotHelpers_ZoneAwareErrorsAreReturnedUnchanged(t *testing.T) {
	ctx := context.Background()
	backendErr := &isiapi.JSONError{StatusCode: 404, Err: []isiapi.Error{{Code: "AEC_NOT_FOUND", Message: "Snapshot not found"}}}
	client := newSnapshotMockClient()
	for _, method := range []string{"Get", "Delete"} {
		client.On(method, mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(backendErr).Run(func(args mock.Arguments) {
			client.record(method, args)
		})
	}
	client.On("Post", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(backendErr).Run(func(args mock.Arguments) {
		client.record("Post", args)
	})
	cfg := newZoneSnapshotClusterConfig("cluster1", "System", true, true, client)

	_, err := getSnapshotForConfig(ctx, cfg, "12345", "tenant-a")
	assert.Same(t, backendErr, err)
	_, err = createSnapshotForConfig(ctx, cfg, "/ifs/tenant-b/data/vol1", "snap1", "tenant-a")
	assert.Same(t, backendErr, err)
	assert.Same(t, backendErr, deleteSnapshotForConfig(ctx, cfg, 12345, "tenant-a"))
	_, err = snapshotSourceVolumeIsiPathForConfig(ctx, cfg, "12345", "tenant-a")
	assert.EqualError(t, err, "failed to get snapshot id '12345', error 'Snapshot not found'")

	assert.Len(t, client.callsTo(v27SnapshotsPath), 4)
	assert.Empty(t, client.callsTo(v1SnapshotsPath), "a v27 failure must not be retried through v1")
}

func TestDeleteSnapshot_ZoneAwareNotFoundIsIdempotent(t *testing.T) {
	client := newSnapshotMockClient()
	client.On("Get", mock.Anything, onPath(v27SnapshotsPath), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(&isiapi.JSONError{StatusCode: 404, Err: []isiapi.Error{{Code: "AEC_NOT_FOUND", Message: "Snapshot not found"}}}).Run(func(args mock.Arguments) {
		client.record("GET", args)
	})
	cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "System", true, true, client), map[string]string{
		"System": "/ifs", "tenant-a": "/ifs/tenant-a",
	})
	s := newListSnapshotsService(cfg)

	resp, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "12345=_=_=cluster1=_=_=tenant-a"})

	require.NoError(t, err)
	assert.NotNil(t, resp)
	calls := client.callsTo(v27SnapshotsPath)
	if assert.Len(t, calls, 2) {
		assert.Equal(t, recordedCall{method: "GET", path: v27SnapshotsPath, id: "12345", zone: "tenant-a", hasZone: true}, calls[0])
		assert.Equal(t, recordedCall{method: "GET", path: v27SnapshotsPath, id: "12345", zone: "System", hasZone: true}, calls[1],
			"a 404 is only treated as deleted after the other zones are checked")
	}
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

// newLogRedactionSecret returns a random credential for tests that check credentials are never
// logged. It is generated at run time so the source contains no credential literal.
func newLogRedactionSecret(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return hex.EncodeToString(b)
}

func TestSnapshotChannelLogging(t *testing.T) {
	t.Run("ListSnapshots logs the selected channel, cluster, and zone", func(t *testing.T) {
		logs := captureLogs(t)
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath)
		cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
		secret := newLogRedactionSecret(t)
		cfg.User = "admin-user"
		cfg.Password = secret
		s := newListSnapshotsService(cfg)

		_, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})

		require.NoError(t, err)
		out := logs.String()
		assert.Contains(t, out, `"snapshotChannel":"v27"`)
		assert.Contains(t, out, `"targetCluster":"cluster1"`)
		assert.Contains(t, out, `"accessZone":"tenant-a"`)
		assert.NotContains(t, out, secret)
	})

	t.Run("snapshot operations log the channel and zone", func(t *testing.T) {
		oldLevel := csmlog.GetLevel()
		csmlog.SetLevel(csmlog.DebugLevel)
		t.Cleanup(func() { csmlog.SetLevel(oldLevel) })
		for _, tc := range []struct {
			zoneAware   bool
			wantChannel string
		}{{true, "v27"}, {false, "v1"}} {
			logs := captureLogs(t)
			client := newSnapshotMockClient()
			client.expectSnapshotPost(v27SnapshotsPath, apiv1.IsiSnapshot{ID: 1})
			client.expectSnapshotPost(v1SnapshotsPath, apiv1.IsiSnapshot{ID: 1})
			cfg := newZoneSnapshotClusterConfig("cluster1", "System", tc.zoneAware, true, client)
			secret := newLogRedactionSecret(t)
			cfg.Password = secret

			_, err := createSnapshotForConfig(context.Background(), cfg, "/ifs/tenant-a/data/vol1", "snap1", "tenant-a")

			require.NoError(t, err)
			out := logs.String()
			assert.Contains(t, out, `"snapshotChannel":"`+tc.wantChannel+`"`)
			assert.Contains(t, out, `"cluster":"cluster1"`)
			assert.Contains(t, out, `"accessZone":"tenant-a"`)
			assert.NotContains(t, out, secret)
		}
	})
}

func TestListSnapshots_ZoneAwareFiltersStayWithinSelectedClusterAndZone(t *testing.T) {
	cases := []struct {
		name       string
		snapshotID string
		sourceID   string
		wantCount  int
	}{
		{
			name:       "matching snapshot ID is returned",
			snapshotID: "101=_=_=cluster1=_=_=tenant-a",
			wantCount:  1,
		},
		{
			name:       "snapshot ID from another configured zone is routed to that zone",
			snapshotID: "102=_=_=cluster1=_=_=tenant-b",
			wantCount:  1,
		},
		{
			name:       "snapshot ID from another cluster returns empty",
			snapshotID: "101=_=_=cluster2=_=_=tenant-a",
			wantCount:  0,
		},
		{
			name:      "source volume from another configured zone is routed to that zone",
			sourceID:  "vol2=_=_=2=_=_=tenant-b=_=_=cluster1",
			wantCount: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newSnapshotMockClient()
			client.expectSnapshotGet(v27SnapshotsPath,
				apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"},
				apiv1.IsiSnapshot{ID: 102, Name: "snap2", Path: "/ifs/tenant-b/data/vol2"},
			)
			if tc.wantCount == 1 {
				client.expectExportGet(1, "tenant-a")
				client.expectExportGet(2, "tenant-b")
			}
			s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))

			resp, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{
				SnapshotId:     tc.snapshotID,
				SourceVolumeId: tc.sourceID,
			})

			require.NoError(t, err)
			assert.Len(t, resp.Entries, tc.wantCount)
			assert.Empty(t, client.callsTo(v1SnapshotsPath))
		})
	}
}

func TestListSnapshots_FiltersResolveTargetClusterAndZone(t *testing.T) {
	client1 := newSnapshotMockClient()
	client1.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"},
	)
	client1.expectExportGet(1, "tenant-a")

	client2 := newSnapshotMockClient()
	client2.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 202, Name: "snap2", Path: "/ifs/tenant-b/data/vol2"},
	)
	client2.expectExportGet(2, "tenant-b")

	cfg1 := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client1)
	cfg2 := newZoneSnapshotClusterConfig("cluster2", "tenant-b", true, false, client2)
	s := newListSnapshotsService(cfg1, cfg2)

	// Test 1: SnapshotID pointing to non-default cluster2 should query cluster2's v27 endpoint with tenant-b
	resp1, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{
		SnapshotId: "202=_=_=cluster2=_=_=tenant-b",
	})
	require.NoError(t, err)
	require.Len(t, resp1.Entries, 1)
	assert.NotEmpty(t, client2.callsTo(v27SnapshotsPath))
	assert.Empty(t, client1.callsTo(v27SnapshotsPath))

	// Reset calls
	client1 = newSnapshotMockClient()
	client1.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 101, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"},
	)
	client2 = newSnapshotMockClient()
	client2.expectSnapshotGet(v27SnapshotsPath,
		apiv1.IsiSnapshot{ID: 202, Name: "snap2", Path: "/ifs/tenant-b/data/vol2"},
	)
	client2.expectExportGet(2, "tenant-b")
	cfg1 = newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client1)
	cfg2 = newZoneSnapshotClusterConfig("cluster2", "tenant-b", true, false, client2)
	s = newListSnapshotsService(cfg1, cfg2)

	// Test 2: SourceVolumeID pointing to non-default cluster2 should query cluster2's v27 endpoint with tenant-b
	resp2, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{
		SourceVolumeId: "vol2=_=_=2=_=_=tenant-b=_=_=cluster2",
	})
	require.NoError(t, err)
	require.Len(t, resp2.Entries, 1)
	assert.NotEmpty(t, client2.callsTo(v27SnapshotsPath))
	assert.Empty(t, client1.callsTo(v27SnapshotsPath))
}

func TestSnapshotRouting_PAPI26RejectedWithZeroCalls(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotMockClient()
	cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
	client.setAPIVersion(26) // PAPI v26 (OneFS < 9.16)

	_, err := getSnapshotForConfig(ctx, cfg, "12345", "tenant-a")
	assert.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "zone-aware snapshots require OneFS 9.16 or later (PAPI v27); cluster 'cluster1' reports PAPI v26")

	_, err = createSnapshotForConfig(ctx, cfg, "/ifs/tenant-a/data/vol1", "snap1", "tenant-a")
	assert.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	err = deleteSnapshotForConfig(ctx, cfg, 12345, "tenant-a")
	assert.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	assert.Empty(t, client.callsTo(v27SnapshotsPath), "zero v27 snapshot calls should be made on unsupported PAPI version")
	assert.Empty(t, client.callsTo(v1SnapshotsPath), "zero v1 snapshot calls should be made when zoneAwareSnapshot=true")
}

// OneFS rejects zone (and every other argument) together with resume
// ("Args sort, dir, limit, type, schedule, state and zone not permitted with resume"),
// so continuation pages must carry only the resume token.
func TestGetSnapshotsWithZone_ResumePagesCarryOnlyResumeToken(t *testing.T) {
	for _, zone := range []string{"tenant-a", ""} {
		t.Run("zone="+zone, func(t *testing.T) {
			client := newSnapshotMockClient()
			var got []isiapi.OrderedValues
			pages := []*apiv1.GetIsiSnapshotsResp{
				{SnapshotList: []*apiv1.IsiSnapshot{{ID: 1}}, Resume: "tok1"},
				{SnapshotList: []*apiv1.IsiSnapshot{{ID: 2}}},
			}
			client.On("Get", mock.Anything, v27SnapshotsPath, "", mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
				got = append(got, args.Get(3).(isiapi.OrderedValues))
				*args.Get(5).(**apiv1.GetIsiSnapshotsResp) = pages[len(got)-1]
			}).Twice()

			svc := &isiService{client: &isi.Client{API: client}}
			snapshots, err := svc.GetSnapshotsWithZone(context.Background(), zone)
			require.NoError(t, err)
			assert.Len(t, snapshots, 2)
			require.Len(t, got, 2)
			if zone == "" {
				assert.Empty(t, got[0])
			} else {
				assert.Equal(t, isiapi.OrderedValues{{[]byte("zone"), []byte(zone)}}, got[0])
			}
			assert.Equal(t, isiapi.OrderedValues{{[]byte("resume"), []byte("tok1")}}, got[1])
		})
	}
}

func TestGetExportsWithZone_ContinuationSendsResumeOnly(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotMockClient()

	firstPageResp := apiv2.Exports{
		Exports: []*apiv2.Export{{ID: 1, Paths: &[]string{"/ifs/tenant-a/vol1"}}},
		Resume:  "token-123",
	}
	secondPageResp := apiv2.Exports{
		Exports: []*apiv2.Export{{ID: 2, Paths: &[]string{"/ifs/tenant-a/vol2"}}},
		Resume:  "",
	}

	// First page returns resume token
	client.On("Get", mock.Anything, v2ExportsPath, "", mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		zone, ok := params.StringGetOk("zone")
		_, hasResume := params.StringGetOk("resume")
		return ok && zone == "tenant-a" && !hasResume
	}), mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		resp := args.Get(5).(*v2.Exports)
		*resp = firstPageResp
	}).Once()

	// Continuation requests must send only the resume token.
	client.On("Get", mock.Anything, v2ExportsPath, "", mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		resume, hasResume := params.StringGetOk("resume")
		_, hasZone := params.StringGetOk("zone")
		return hasResume && resume == "token-123" && !hasZone
	}), mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		resp := args.Get(5).(*v2.Exports)
		*resp = secondPageResp
	}).Once()

	svc := &isiService{client: &isi.Client{API: client}}
	exports, err := svc.GetExportsWithZone(ctx, "tenant-a")
	require.NoError(t, err)
	assert.Len(t, exports, 2)
}

func TestDeleteSnapshot_LegacyIDInTenantZoneUsesTenantZoneForExport(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, apiv1.IsiSnapshot{ID: 12345, Name: "snap1", Path: "/ifs/tenant-a/data/vol1"})
	client.expectZone("tenant-a", "/ifs/tenant-a")
	client.expectSnapshotDelete(v27SnapshotsPath)

	// Expect export lookup in "tenant-a" (defaulted from cluster config), NOT "System" or ""
	client.On("Get", mock.Anything, v2ExportsPath, "", mock.MatchedBy(func(params isiapi.OrderedValues) bool {
		zone, ok := params.StringGetOk("zone")
		return ok && zone == "tenant-a"
	}), mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		resp := args.Get(5).(*v2.ExportList)
		*resp = v2.ExportList{}
	}).Once()

	cfg := newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client)
	s := newListSnapshotsService(cfg)

	// Request with legacy snapshot ID (no zone token)
	_, err := s.DeleteSnapshot(ctx, &csi.DeleteSnapshotRequest{SnapshotId: "12345"})
	require.NoError(t, err)

	deleteCalls := client.callsTo(v27SnapshotsPath)
	require.Len(t, deleteCalls, 3) // 2 GETs + 1 DELETE
	assert.Equal(t, "tenant-a", deleteCalls[2].zone)
}
