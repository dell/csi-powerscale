// Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//      http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/client-go/kubernetes/fake"

	id "github.com/dell/csi-powerscale/v2/common/utils/identifiers"
	isi "github.com/dell/gopowerscale"
	isiApi "github.com/dell/gopowerscale/api"
	v2 "github.com/dell/gopowerscale/api/v2"
	isimocks "github.com/dell/gopowerscale/mocks"
)

// handleLogLine returns the decoded structured log entry for event invalid_volume_handle,
// or nil when none was logged.
func handleLogLine(t *testing.T, logs *bytes.Buffer) map[string]interface{} {
	t.Helper()
	for _, line := range strings.Split(logs.String(), "\n") {
		if !strings.Contains(line, "invalid_volume_handle") {
			continue
		}
		entry := map[string]interface{}{}
		require.NoError(t, json.Unmarshal([]byte(line), &entry), "log line must be JSON: %s", line)
		return entry
	}
	return nil
}

func newHandleTestService() (*service, *isimocks.Client) {
	mockClient := &isimocks.Client{}
	mockClient.On("APIVersion").Return(uint8(5))
	isiConfig := &IsilonClusterConfig{
		Endpoint:    "http://testendpoint:8080",
		ClusterName: "system",
		isiSvc:      &isiService{client: &isi.Client{API: mockClient}},
	}
	s := &service{
		k8sclient:             fake.NewSimpleClientset(),
		defaultIsiClusterName: "system",
		isiClusters:           &sync.Map{},
		opts:                  Opts{QuotaEnabled: true, AutoProbe: true},
	}
	s.isiClusters.Store("system", isiConfig)
	return s, mockClient
}

// TestParseNormalizedVolumeIDInvalidReasons verifies each malformed-handle class is
// reported as *InvalidVolumeIDError naming the field and a stable reason.
func TestParseNormalizedVolumeIDInvalidReasons(t *testing.T) {
	cases := []struct {
		name       string
		volID      string
		wantField  string
		wantReason string
	}{
		{"too few tokens", "volume1=_=_=43", "volume_id", id.InvalidVolumeIDReasonTokenCount},
		{"non-numeric export id", "vol=_=_=BADQUOTAID=_=_=IREN=_=_=IREN", "export_id", id.InvalidVolumeIDReasonNonNumericExportID},
		{"empty export id", "vol=_=_==_=_=IREN=_=_=IREN", "export_id", id.InvalidVolumeIDReasonEmptyExportID},
		{"negative export id", "vol=_=_=-5=_=_=IREN=_=_=IREN", "export_id", id.InvalidVolumeIDReasonNegativeExportID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, err := id.ParseNormalizedVolumeID(context.Background(), tc.volID)
			var invalid *id.InvalidVolumeIDError
			require.True(t, errors.As(err, &invalid), "want *InvalidVolumeIDError, got %T (%v)", err, err)
			assert.Equal(t, tc.wantField, invalid.Field)
			assert.Equal(t, tc.wantReason, invalid.Reason)
		})
	}
}

// TestLogInvalidVolumeHandle verifies the structured warn-level diagnostic.
func TestLogInvalidVolumeHandle(t *testing.T) {
	logs := captureLogs(t)
	volID := "vol=_=_=BADQUOTAID=_=_=IREN=_=_=IREN"
	_, _, _, _, err := id.ParseNormalizedVolumeID(context.Background(), volID)
	logInvalidVolumeHandle(context.Background(), "controller_publish", volID, err)

	entry := handleLogLine(t, logs)
	require.NotNil(t, entry, "expected an invalid_volume_handle log entry")
	assert.Equal(t, "warn", entry["level"])
	assert.Equal(t, "invalid_volume_handle", entry["event"])
	assert.Equal(t, "controller_publish", entry["operation"])
	assert.Equal(t, "non_numeric_export_id", entry["reason"])
	assert.Equal(t, "export_id", entry["field"])
	assert.Equal(t, "IREN", entry["targetZone"])
	assert.Equal(t, "rejected", entry["outcome"])
}

// TestExportLookupError verifies an accurate status for a failed export lookup.
func TestExportLookupError(t *testing.T) {
	jsonErr := func(code int, msg string) error {
		return &isiApi.JSONError{StatusCode: code, Err: []isiApi.Error{{Message: msg}}}
	}
	cases := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantMsg  string
	}{
		{"404 -> NotFound", jsonErr(http.StatusNotFound, "no such export"), codes.NotFound, "export ID 9999 was not found in access zone 'IREN'"},
		{"nil error / empty response -> NotFound", nil, codes.NotFound, "export ID 9999 was not found in access zone 'IREN'"},
		{"4xx with not found text -> NotFound", jsonErr(http.StatusBadRequest, "Export not found"), codes.NotFound, "was not found"},
		{"403 -> FailedPrecondition", jsonErr(http.StatusForbidden, "denied"), codes.FailedPrecondition, "not authorized"},
		{"500 -> Internal", jsonErr(http.StatusInternalServerError, "boom"), codes.Internal, "IREN"},
		{"transport failure -> Internal", errors.New("context deadline exceeded"), codes.Internal, "IREN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := exportLookupError(tc.err, 9999, "IREN")
			assert.Equal(t, tc.wantCode, status.Code(got))
			assert.Contains(t, got.Error(), tc.wantMsg)
			assert.NotContains(t, got.Error(), "already has other clients", "must not be reported as a client conflict")
		})
	}
}

// TestMalformedHandleRegression covers the BF-04 pointers across the controller RPCs:
// non-numeric and empty export IDs return InvalidArgument (Publish/Expand/Modify) with a
// warn-level structured log; Unpublish treats an unparseable handle as already detached.
func TestMalformedHandleRegression(t *testing.T) {
	handles := map[string]string{
		"non-numeric export id": "brownfield-04a=_=_=BADQUOTAID=_=_=IREN=_=_=system",
		"empty export id":       "brownfield-04a=_=_==_=_=IREN=_=_=system",
		"missing tokens":        "brownfield-04a=_=_=9999",
	}
	nodeID := "node1=#=#=node1.a.b.com=#=#=1.1.1.1"
	vcap := &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
	}

	for name, handle := range handles {
		t.Run(name+"/publish", func(t *testing.T) {
			logs := captureLogs(t)
			s, _ := newHandleTestService()
			_, err := s.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
				VolumeId: handle, NodeId: nodeID, VolumeCapability: vcap,
			})
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			entry := handleLogLine(t, logs)
			require.NotNil(t, entry)
			assert.Equal(t, "warn", entry["level"])
			assert.Equal(t, "controller_publish", entry["operation"])
		})
		t.Run(name+"/unpublish is idempotent", func(t *testing.T) {
			logs := captureLogs(t)
			s, _ := newHandleTestService()
			resp, err := s.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
				VolumeId: handle, NodeId: nodeID,
			})
			require.NoError(t, err, "a malformed handle must not leave a permanent VolumeAttachment finalizer")
			assert.NotNil(t, resp)
			entry := handleLogLine(t, logs)
			require.NotNil(t, entry)
			assert.Equal(t, "warn", entry["level"])
			assert.Equal(t, "controller_unpublish", entry["operation"])
		})
		t.Run(name+"/expand", func(t *testing.T) {
			logs := captureLogs(t)
			s, _ := newHandleTestService()
			_, err := s.ControllerExpandVolume(context.Background(), &csi.ControllerExpandVolumeRequest{
				VolumeId: handle, CapacityRange: &csi.CapacityRange{RequiredBytes: 2 << 30},
			})
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			require.NotNil(t, handleLogLine(t, logs))
		})
		t.Run(name+"/modify", func(t *testing.T) {
			logs := captureLogs(t)
			s, _ := newHandleTestService()
			_, err := s.ControllerModifyVolume(context.Background(), &csi.ControllerModifyVolumeRequest{
				VolumeId: handle, MutableParameters: map[string]string{"AdvisoryLimit": "50"},
			})
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			require.NotNil(t, handleLogLine(t, logs))
		})
	}
}

// TestNonexistentAndWrongZoneExport verifies that a syntactically valid handle whose export
// does not exist in the target zone (nonexistent ID, or an export that lives in another
// zone, which OneFS reports as 404 for a zone-scoped lookup) is reported as NotFound
// naming the export and zone, never as a client-conflict message.
func TestNonexistentAndWrongZoneExport(t *testing.T) {
	notFound := &isiApi.JSONError{StatusCode: http.StatusNotFound, Err: []isiApi.Error{{Message: "export not found"}}}
	exportGet := mock.Arguments{mock.Anything, "platform/2/protocols/nfs/exports", mock.Anything, mock.Anything, mock.Anything, mock.Anything}

	handles := map[string]string{
		"nonexistent numeric id": "brownfield-04b=_=_=9999=_=_=IREN=_=_=system",
		"wrong zone id":          "brownfield-04b=_=_=19=_=_=tenant-b=_=_=system",
	}
	for name, handle := range handles {
		zone := strings.Split(handle, "=_=_=")[2]
		expID := strings.Split(handle, "=_=_=")[1]
		want := "export ID " + expID + " was not found in access zone '" + zone + "'"

		t.Run(name+"/expand", func(t *testing.T) {
			s, mc := newHandleTestService()
			mc.On("Get", exportGet...).Return(notFound)
			_, err := s.ControllerExpandVolume(context.Background(), &csi.ControllerExpandVolumeRequest{
				VolumeId: handle, CapacityRange: &csi.CapacityRange{RequiredBytes: 2 << 30},
			})
			assert.Equal(t, codes.NotFound, status.Code(err))
			assert.Contains(t, err.Error(), want)
		})
		t.Run(name+"/modify", func(t *testing.T) {
			s, mc := newHandleTestService()
			mc.On("Get", exportGet...).Return(notFound)
			_, err := s.ControllerModifyVolume(context.Background(), &csi.ControllerModifyVolumeRequest{
				VolumeId: handle, MutableParameters: map[string]string{"AdvisoryLimit": "50"},
			})
			assert.Equal(t, codes.NotFound, status.Code(err))
			assert.Contains(t, err.Error(), want)
		})
	}
}

// TestExpandEmptyExportResponse verifies an empty (nil, nil) export response no longer
// dereferences a nil export and is reported as NotFound.
func TestExpandEmptyExportResponse(t *testing.T) {
	s, mc := newHandleTestService()
	mc.On("Get", mock.Anything, "platform/2/protocols/nfs/exports", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(nil).Run(func(args mock.Arguments) {
		*(args.Get(5).(*v2.ExportList)) = v2.ExportList{}
	})
	_, err := s.ControllerExpandVolume(context.Background(), &csi.ControllerExpandVolumeRequest{
		VolumeId: "vol=_=_=19=_=_=System=_=_=system", CapacityRange: &csi.CapacityRange{RequiredBytes: 2 << 30},
	})
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Contains(t, err.Error(), "export ID 19 was not found in access zone 'System'")
}
