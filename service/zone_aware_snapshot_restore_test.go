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
	"net/http"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	isi "github.com/dell/gopowerscale"
	isiapi "github.com/dell/gopowerscale/api"
	apiv1 "github.com/dell/gopowerscale/api/v1"
)

const zonesPath = "platform/1/zones"

// tenantSnapshot is a snapshot of /ifs/tenant-a/csi/vol1 owned by access zone tenant-a.
var tenantSnapshot = apiv1.IsiSnapshot{ID: 12345, Name: "snap1", Path: "/ifs/tenant-a/csi/vol1"}

// expectZone answers GET platform/1/zones/<name> with a zone rooted at zonePath.
func (m *snapshotMockClient) expectZone(name, zonePath string) {
	m.On("Get", mock.Anything, zonesPath, name, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		*args.Get(5).(*apiv1.GetIsiZonesResp) = apiv1.GetIsiZonesResp{Zones: []*apiv1.IsiZone{{Name: name, Path: zonePath}}}
	})
}

// expectNamespace answers namespace GET (size or metadata) and PUT (copy) requests.
func (m *snapshotMockClient) expectNamespace() {
	isNamespace := mock.MatchedBy(func(p string) bool { return strings.HasPrefix(p, "namespace") })
	m.On("Get", mock.Anything, isNamespace, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("GET", args)
		switch resp := args.Get(5).(type) {
		case **apiv1.GetIsiVolumeSizeResp:
			*resp = &apiv1.GetIsiVolumeSizeResp{AttributeMap: []struct {
				Name string `json:"name"`
				Size int64  `json:"size"`
			}{{Name: "a", Size: 100}, {Name: "b", Size: 23}}}
		case **apiv1.GetIsiVolumeAttributesResp:
			*resp = &apiv1.GetIsiVolumeAttributesResp{}
		}
	})
	m.On("Put", mock.Anything, isNamespace, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		m.record("PUT", args)
	})
}

func TestIsiServiceZoneAwareSnapshotPathSizeAndCopy(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
	client.expectZone("tenant-a", "/ifs/tenant-a")
	client.expectNamespace()
	client.rejectUnexpected()
	svc := &isiService{client: &isi.Client{API: client}}

	snapshotPath, err := svc.GetSnapshotIsiPathWithZone(ctx, "/ifs/tenant-a/csi", "12345", "tenant-a", "tenant-a")
	assert.NoError(t, err)
	assert.Equal(t, "/ifs/tenant-a/.snapshot/snap1/csi/vol1", snapshotPath)

	assert.Equal(t, int64(123), svc.GetSnapshotSizeWithZone(ctx, "/ifs/tenant-a/csi", "snap1", "tenant-a", "tenant-a"))

	_, err = svc.CopySnapshotWithZone(ctx, "/ifs/tenant-a/csi", "/ifs/tenant-a/csi", 12345, "restored-vol", "tenant-a", "tenant-a")
	assert.NoError(t, err)

	lookups := client.callsTo(v27SnapshotsPath)
	if assert.Len(t, lookups, 3) {
		assert.Equal(t, []string{"12345", "snap1", "12345"}, []string{lookups[0].id, lookups[1].id, lookups[2].id})
		for _, c := range lookups {
			assert.Equal(t, "tenant-a", c.zone)
		}
	}
	assert.Empty(t, client.callsTo(v1SnapshotsPath), "zone-aware restore helpers must not look snapshots up through v1")
	assert.NotEmpty(t, client.callsTo("namespace/ifs/tenant-a/csi"), "copy must write the restored volume under the target isiPath")
}

func TestIsiServiceZoneAwareSnapshotPath_LookupFailure(t *testing.T) {
	client := newSnapshotMockClient()
	client.rejectUnexpected()
	svc := &isiService{client: &isi.Client{API: client}}

	_, err := svc.GetSnapshotIsiPathWithZone(context.Background(), "/ifs/tenant-a/csi", "12345", "tenant-a", "tenant-a")
	assert.Error(t, err)
	assert.Equal(t, 0, int(svc.GetSnapshotSizeWithZone(context.Background(), "/ifs/tenant-a/csi", "snap1", "tenant-a", "tenant-a")))
	_, err = svc.CopySnapshotWithZone(context.Background(), "/ifs/tenant-a/csi", "/ifs/tenant-a/csi", 12345, "restored-vol", "tenant-a", "tenant-a")
	assert.Error(t, err)
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

func TestRestoreAndDeleteHelpersRouting(t *testing.T) {
	for _, tc := range []struct {
		name       string
		zoneAware  bool
		modern     bool
		wantPath   string
		unwantPath string
		wantZone   bool
	}{
		{name: "enabled uses v27", zoneAware: true, wantPath: v27SnapshotsPath, unwantPath: v1SnapshotsPath, wantZone: true},
		{name: "disabled uses v1", zoneAware: false, wantPath: v1SnapshotsPath, unwantPath: v27SnapshotsPath, wantZone: false},
		{name: "disabled on OneFS 9.16+ uses v27 without zone query", zoneAware: false, modern: true, wantPath: v27SnapshotsPath, unwantPath: v1SnapshotsPath, wantZone: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := newSnapshotMockClient()
			client.expectSnapshotGet(tc.wantPath, tenantSnapshot)
			client.expectZone("tenant-a", "/ifs/tenant-a")
			client.expectNamespace()
			cfg := newZoneSnapshotClusterConfig("cluster1", "System", tc.zoneAware, true, client)
			if tc.modern {
				client.setAPIVersion(mockModernPAPIVersion)
			}

			snapshotPath, err := snapshotIsiPathForConfig(ctx, cfg, "/ifs/tenant-a/csi", "12345", "tenant-a")
			assert.NoError(t, err)
			assert.Equal(t, "/ifs/tenant-a/.snapshot/snap1/csi/vol1", snapshotPath)

			assert.Equal(t, int64(123), getSnapshotSizeFunc(cfg)(ctx, "/ifs/tenant-a/csi", "snap1", "tenant-a"))

			_, err = copySnapshotFunc(cfg)(ctx, "/ifs/tenant-a/csi", "/ifs/tenant-a/csi", 12345, "restored-vol", "tenant-a")
			assert.NoError(t, err)

			lookups := client.callsTo(tc.wantPath)
			assert.Len(t, lookups, 3)
			for _, c := range lookups {
				assert.Equal(t, tc.wantZone, c.hasZone)
			}
			assert.Empty(t, client.callsTo(tc.unwantPath))
		})
	}
}

// snapshotAPIError builds the JSON error OneFS returns for a failed snapshot request.
func snapshotAPIError(statusCode int, message string) *isiapi.JSONError {
	return &isiapi.JSONError{StatusCode: statusCode, Err: []isiapi.Error{{Code: "AEC_ERROR", Message: message}}}
}

// expectSnapshotError answers every request on the given snapshot path with err.
func (m *snapshotMockClient) expectSnapshotError(path string, err error) {
	for _, method := range []string{"Get", "Delete"} {
		method := method
		m.On(method, mock.Anything, onPath(path), mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(err).Run(func(args mock.Arguments) {
			m.record(strings.ToUpper(method), args)
		})
	}
	m.On("Post", mock.Anything, onPath(path), mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(err).Run(func(args mock.Arguments) {
		m.record("POST", args)
	})
}

func zoneAwareRestoreRequest(snapshotID string) *csi.CreateVolumeRequest {
	return &csi.CreateVolumeRequest{
		Name:          "restored-vol",
		CapacityRange: &csi.CapacityRange{RequiredBytes: 1 << 30},
		VolumeCapabilities: []*csi.VolumeCapability{{
			AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
			AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
		}},
		Parameters: map[string]string{
			ClusterNameParam: "cluster1",
			AccessZoneParam:  "tenant-a",
			IsiPathParam:     "/ifs/tenant-a/csi",
		},
		VolumeContentSource: &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Snapshot{
			Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: snapshotID},
		}},
	}
}

// TestZoneAwareSnapshotErrorTranslation pins the CSI status returned for v27
// backend failures on each snapshot operation, and that none is retried via v1.
func TestZoneAwareSnapshotErrorTranslation(t *testing.T) {
	type outcome struct {
		code codes.Code // codes.OK means the request must succeed
	}
	for _, tc := range []struct {
		name    string
		backend *isiapi.JSONError
		call    func(s *service) error
		want    outcome
	}{
		{
			name:    "restore from a snapshot not visible in the zone is NotFound",
			backend: snapshotAPIError(http.StatusNotFound, "Snapshot not found"),
			call: func(s *service) error {
				_, err := s.CreateVolume(context.Background(), zoneAwareRestoreRequest("12345=_=_=cluster1=_=_=tenant-a"))
				return err
			},
			want: outcome{codes.NotFound},
		},
		{
			name:    "restore lookup backend failure is Internal",
			backend: snapshotAPIError(http.StatusInternalServerError, "Internal error"),
			call: func(s *service) error {
				_, err := s.CreateVolume(context.Background(), zoneAwareRestoreRequest("12345=_=_=cluster1=_=_=tenant-a"))
				return err
			},
			want: outcome{codes.Internal},
		},
		{
			name:    "delete of a snapshot not visible in the zone is idempotent",
			backend: snapshotAPIError(http.StatusNotFound, "Snapshot not found"),
			call: func(s *service) error {
				_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "12345=_=_=cluster1=_=_=tenant-a"})
				return err
			},
			want: outcome{codes.OK},
		},
		{
			name:    "delete lookup backend failure is Internal",
			backend: snapshotAPIError(http.StatusInternalServerError, "Internal error"),
			call: func(s *service) error {
				_, err := s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "12345=_=_=cluster1=_=_=tenant-a"})
				return err
			},
			want: outcome{codes.Internal},
		},
		{
			name:    "list against an unsupported or missing v27 endpoint is Internal",
			backend: snapshotAPIError(http.StatusNotFound, "Path not found"),
			call: func(s *service) error {
				_, err := s.ListSnapshots(context.Background(), &csi.ListSnapshotsRequest{})
				return err
			},
			want: outcome{codes.Internal},
		},
		{
			name:    "create rejected for privilege is FailedPrecondition",
			backend: snapshotAPIError(http.StatusForbidden, "Privilege check failed"),
			call: func(s *service) error {
				cfg := s.getIsilonClusterConfig("cluster1")
				_, err := createSnapshotForConfig(context.Background(), cfg, "/ifs/tenant-b/csi/vol1", "snap1", "tenant-a")
				return mapSnapshotCreationError("req-1", err)
			},
			want: outcome{codes.FailedPrecondition},
		},
		{
			name:    "create outside the caller zone is Internal",
			backend: snapshotAPIError(http.StatusNotFound, "Path not found"),
			call: func(s *service) error {
				cfg := s.getIsilonClusterConfig("cluster1")
				_, err := createSnapshotForConfig(context.Background(), cfg, "/ifs/tenant-b/csi/vol1", "snap1", "tenant-a")
				return mapSnapshotCreationError("req-1", err)
			},
			want: outcome{codes.Internal},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newSnapshotMockClient()
			client.expectSnapshotError(v27SnapshotsPath, tc.backend)
			client.expectZone("tenant-a", "/ifs/tenant-a")
			// The identity sees only its own zone, so a snapshot missing there has no other zone to be in.
			cfg := withZonePaths(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client), map[string]string{"tenant-a": "/ifs/tenant-a"})
			s := newListSnapshotsService(cfg)

			err := tc.call(s)

			if tc.want.code == codes.OK {
				require.NoError(t, err)
			} else {
				st, ok := status.FromError(err)
				if assert.True(t, ok, "expected a gRPC status error, got %v", err) {
					assert.Equal(t, tc.want.code, st.Code(), st.Message())
				}
			}
			assert.NotEmpty(t, client.callsTo(v27SnapshotsPath))
			assert.Empty(t, client.callsTo(v1SnapshotsPath), "a v27 failure must not be retried through v1")
		})
	}
}

// TestZoneAwareRestoreAndDeleteNeverUseV1 drives the CreateVolume restore and
// DeleteSnapshot RPCs with zone-aware snapshots enabled and asserts every
// snapshot lookup goes through v27. Later, unrelated backend calls are rejected,
// so the RPCs may fail after the snapshot lookups; only the channel is asserted.
func TestZoneAwareRestoreAndDeleteNeverUseV1(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(s *service)
	}{
		{
			name: "CreateVolume from snapshot",
			call: func(s *service) {
				_, _ = s.CreateVolume(context.Background(), zoneAwareRestoreRequest("12345=_=_=cluster1=_=_=tenant-a"))
			},
		},
		{
			name: "DeleteSnapshot",
			call: func(s *service) {
				_, _ = s.DeleteSnapshot(context.Background(), &csi.DeleteSnapshotRequest{SnapshotId: "12345=_=_=cluster1=_=_=tenant-a"})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newSnapshotMockClient()
			client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
			client.expectZone("tenant-a", "/ifs/tenant-a")
			s := newListSnapshotsService(newZoneSnapshotClusterConfig("cluster1", "tenant-a", true, true, client))

			tc.call(s)

			assert.GreaterOrEqual(t, len(client.callsTo(v27SnapshotsPath)), 2, "both the snapshot lookup and the snapshot path lookup must use v27")
			for _, c := range client.callsTo(v27SnapshotsPath) {
				assert.Equal(t, "tenant-a", c.zone)
			}
			assert.Empty(t, client.callsTo(v1SnapshotsPath), "zone-aware restore and delete must not look snapshots up through v1")
		})
	}
}

func TestIsiServiceZoneAwareSnapshotPath_ZoneBranches(t *testing.T) {
	ctx := context.Background()

	t.Run("isiPath equal to the zone base path", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, apiv1.IsiSnapshot{ID: 12345, Name: "snap1", Path: "/ifs/tenant-a/vol1"})
		client.expectZone("tenant-a", "/ifs/tenant-a")
		client.rejectUnexpected()
		svc := &isiService{client: &isi.Client{API: client}}

		snapshotPath, err := svc.GetSnapshotIsiPathWithZone(ctx, "/ifs/tenant-a", "12345", "tenant-a", "tenant-a")

		assert.NoError(t, err)
		assert.Equal(t, "/ifs/tenant-a/.snapshot/snap1/vol1", snapshotPath)
	})

	t.Run("zone lookup failure", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
		client.rejectUnexpected()
		svc := &isiService{client: &isi.Client{API: client}}

		_, err := svc.GetSnapshotIsiPathWithZone(ctx, "/ifs/tenant-a/csi", "12345", "tenant-a", "tenant-a")

		assert.EqualError(t, err, "unexpected OneFS request")
	})

	t.Run("zone not found", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
		client.On("Get", mock.Anything, zonesPath, "tenant-a", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		client.rejectUnexpected()
		svc := &isiService{client: &isi.Client{API: client}}

		_, err := svc.GetSnapshotIsiPathWithZone(ctx, "/ifs/tenant-a/csi", "12345", "tenant-a", "tenant-a")

		assert.EqualError(t, err, "access zone 'tenant-a' not found")
	})
}

func TestIsiServiceZoneAwareSnapshotSize_FolderFailure(t *testing.T) {
	client := newSnapshotMockClient()
	client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
	client.rejectUnexpected()
	svc := &isiService{client: &isi.Client{API: client}}

	assert.Equal(t, int64(0), svc.GetSnapshotSizeWithZone(context.Background(), "/ifs/tenant-a/csi", "snap1", "tenant-a", "tenant-a"))
	assert.Empty(t, client.callsTo(v1SnapshotsPath))
}

func TestIsiServiceZoneAwareSnapshotCopy_Failures(t *testing.T) {
	ctx := context.Background()

	t.Run("copy reports per-file errors", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
		client.expectZone("tenant-a", "/ifs/tenant-a")
		client.On("Put", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
			*args.Get(6).(**apiv1.IsiCopySnapshotResp) = &apiv1.IsiCopySnapshotResp{
				Success: false,
				Errors: []struct {
					ErrorErc string `json:"error_src"`
					Message  string `json:"message"`
					Source   string `json:"source"`
					Target   string `json:"target"`
				}{{Message: "copy failed", Source: "/src", Target: "/dst"}},
			}
		})
		client.rejectUnexpected()
		svc := &isiService{client: &isi.Client{API: client}}

		_, err := svc.CopySnapshotWithZone(ctx, "/ifs/tenant-a/csi", "/ifs/tenant-a/csi", 12345, "restored-vol", "tenant-a", "tenant-a")

		if assert.Error(t, err) {
			assert.Contains(t, err.Error(), "Message = copy failed")
			assert.Contains(t, err.Error(), "Target = /dst")
		}
	})

	t.Run("copy request failure", func(t *testing.T) {
		client := newSnapshotMockClient()
		client.expectSnapshotGet(v27SnapshotsPath, tenantSnapshot)
		client.expectZone("tenant-a", "/ifs/tenant-a")
		client.rejectUnexpected()
		svc := &isiService{client: &isi.Client{API: client}}

		_, err := svc.CopySnapshotWithZone(ctx, "/ifs/tenant-a/csi", "/ifs/tenant-a/csi", 12345, "restored-vol", "tenant-a", "tenant-a")

		assert.EqualError(t, err, "unexpected OneFS request")
		assert.Empty(t, client.callsTo(v1SnapshotsPath))
	})
}
