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
	"testing"

	"github.com/dell/csmlog"
	isi "github.com/dell/gopowerscale"
	"github.com/dell/gopowerscale/api"
	isimocks "github.com/dell/gopowerscale/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// quotaLogEntry returns the first JSON log entry carrying the given structured event
// (or, when event is empty, the given message fragment), or nil.
func quotaLogEntry(t *testing.T, logs *bytes.Buffer, event, msgContains string) map[string]interface{} {
	t.Helper()
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		entry := map[string]interface{}{}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if event != "" && entry["event"] == event {
			return entry
		}
		if event == "" && msgContains != "" {
			if m, _ := entry["msg"].(string); strings.Contains(m, msgContains) {
				return entry
			}
		}
	}
	return nil
}

func setDebugLevel(t *testing.T) {
	t.Helper()
	old := csmlog.GetLevel()
	csmlog.SetLevel(csmlog.DebugLevel)
	t.Cleanup(func() { csmlog.SetLevel(old) })
}

// TestQuotaCreatedLogFields verifies ER FR-9.2 "Quota creation logged with zone context":
// an info event with event, targetZone, authZone, operation and outcome.
func TestQuotaCreatedLogFields(t *testing.T) {
	logs := captureLogs(t)
	svc, mockAPI := newMockedIsiService()
	mockAPI.On("Post", anyArgs...).Return(nil).Once()

	_, err := svc.CreateQuota(context.Background(), "/ifs/tenant-a/vol-1", "vol-1", "0", "0", "0", 100, true, "tenant-a", quotaModeV27Zone)
	require.NoError(t, err)

	entry := quotaLogEntry(t, logs, quotaEventCreated, "")
	require.NotNil(t, entry, "expected a quota_created event")
	assert.Equal(t, "info", entry["level"])
	assert.Equal(t, "tenant-a", entry["targetZone"])
	assert.Equal(t, "System", entry["authZone"])
	assert.Equal(t, "create", entry["operation"])
	assert.Equal(t, "success", entry["outcome"])
}

// TestQuotaLifecycleSuccessEvents verifies update, modify and delete emit the same
// structured fields with their own event name.
func TestQuotaLifecycleSuccessEvents(t *testing.T) {
	cases := []struct {
		name      string
		run       func(*isiService) error
		wantEvent string
		wantOp    string
	}{
		{"update", func(s *isiService) error {
			return s.UpdateQuotaSize(context.Background(), "Q-1", 200, 160, 120, 0, "tenant-a", quotaModeV27Zone)
		}, quotaEventUpdated, "update"},
		{"modify", func(s *isiService) error {
			return s.ModifyQuota(context.Background(), "Q-1", map[string]interface{}{"AdvisoryLimit": int64(60)}, "tenant-a", quotaModeV27Zone)
		}, quotaEventModified, "modify"},
		{"delete", func(s *isiService) error {
			return s.ClearQuotaByID(context.Background(), "Q-1", "tenant-a", quotaModeV27Zone)
		}, quotaEventDeleted, "delete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			svc, mockAPI := newMockedIsiService()
			for _, m := range []string{"Put", "Patch", "Delete"} {
				mockAPI.On(m, anyArgs...).Return(nil).Maybe()
			}
			mockAPI.On("DoWithHeaders", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
			require.NoError(t, tc.run(svc))

			entry := quotaLogEntry(t, logs, tc.wantEvent, "")
			require.NotNil(t, entry, "expected event %s", tc.wantEvent)
			assert.Equal(t, "info", entry["level"])
			assert.Equal(t, "tenant-a", entry["targetZone"])
			assert.Equal(t, "System", entry["authZone"])
			assert.Equal(t, tc.wantOp, entry["operation"])
			assert.Equal(t, "success", entry["outcome"])
		})
	}
}

// TestQuotaZoneModeDebugLog verifies ER FR-9.2 "Zone-scoped vs existing behavior logged":
// a debug record with zoneScopedMode, targetZone and oneFSVersion. oneFSVersion reports the
// cluster's detected PAPI version, not the quota mode: replication deliberately uses the v1
// non-zone mode on a 9.16+ remote when only one cluster opts in (ER FR-6.1).
func TestQuotaZoneModeDebugLog(t *testing.T) {
	cases := []struct {
		name       string
		mode       quotaMode
		apiVersion uint8
		wantScoped bool
		wantOneFS  string
	}{
		{"zone scoped on 9.16+", quotaModeV27Zone, 27, true, "9.16+"},
		{"v27 with zone omitted", quotaModeV27ZoneOmitted, 27, false, "9.16+"},
		{"legacy v1 on pre-9.16", quotaModeV1NonZone, 26, false, "<9.16"},
		{"v1 non-zone on a 9.16+ cluster reports the real version", quotaModeV1NonZone, 27, false, "9.16+"},
		{"unknown version falls back to the mode floor", quotaModeV1NonZone, 0, false, "<9.16"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			setDebugLevel(t)
			logQuotaZoneMode(context.Background(), "create", "tenant-a", tc.mode, tc.apiVersion)

			entry := quotaLogEntry(t, logs, "", "quota operation zone mode")
			require.NotNil(t, entry)
			assert.Equal(t, "debug", entry["level"])
			assert.Equal(t, tc.wantScoped, entry["zoneScopedMode"])
			assert.Equal(t, "tenant-a", entry["targetZone"])
			assert.Equal(t, tc.wantOneFS, entry["oneFSVersion"])
		})
	}
}

// TestQuotaCreatedLogReportsClusterVersion is the regression for the live REP-02 finding:
// the v1 non-zone remote create on a OneFS 9.16 cluster logged oneFSVersion "<9.16".
func TestQuotaCreatedLogReportsClusterVersion(t *testing.T) {
	logs := captureLogs(t)
	setDebugLevel(t)
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(27))
	mockAPI.On("Post", anyArgs...).Return(nil).Once()
	svc := &isiService{endpoint: "http://localhost:8080", client: &isi.Client{API: mockAPI}}

	_, err := svc.CreateQuota(context.Background(), "/ifs/data/vg/vol-1", "vol-1", "0", "0", "0", 100, true, "System", quotaModeV1NonZone)
	require.NoError(t, err)

	entry := quotaLogEntry(t, logs, "", "quota operation zone mode")
	require.NotNil(t, entry)
	assert.Equal(t, "9.16+", entry["oneFSVersion"])
	assert.Equal(t, "v1-non-zone", entry["quotaMode"])
}

// TestReplicationQuotaModeDebugLog verifies ER FR-6.1 "the driver SHALL log a debug message
// indicating non-zone mode due to remote cluster flag", and names whichever cluster(s)
// disabled zone-scoped replication quota.
func TestReplicationQuotaModeDebugLog(t *testing.T) {
	src := func(aware bool) replicationQuotaClusterState {
		return replicationQuotaClusterState{aware: aware, apiVer: 27, name: "ECHO"}
	}
	remote := func(aware bool) replicationQuotaClusterState {
		return replicationQuotaClusterState{aware: aware, apiVer: 27, name: "FLUX"}
	}
	cases := []struct {
		name        string
		src, remote replicationQuotaClusterState
		zoneAware   bool
		wantMsg     string
		wantReason  string
	}{
		{"remote flag disables zone mode", src(true), remote(false), false, "replication quota using non-zone mode", "zoneAwareQuota is false on remote cluster 'FLUX'"},
		{"source flag disables zone mode", src(false), remote(true), false, "replication quota using non-zone mode", "zoneAwareQuota is false on source cluster 'ECHO'"},
		{"both flags off", src(false), remote(false), false, "replication quota using non-zone mode", "zoneAwareQuota is false on source cluster 'ECHO' and remote cluster 'FLUX'"},
		{"both flags on", src(true), remote(true), true, "replication quota using zone-scoped mode", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			setDebugLevel(t)
			logReplicationQuotaMode(context.Background(), tc.src, tc.remote, tc.zoneAware)

			entry := quotaLogEntry(t, logs, "", tc.wantMsg)
			require.NotNil(t, entry, "expected debug message %q", tc.wantMsg)
			assert.Equal(t, "debug", entry["level"])
			assert.Equal(t, tc.zoneAware, entry["zoneScopedMode"])
			assert.Equal(t, "ECHO", entry["sourceCluster"])
			assert.Equal(t, tc.src.aware, entry["sourceZoneAwareQuota"])
			assert.Equal(t, "FLUX", entry["remoteCluster"])
			assert.Equal(t, tc.remote.aware, entry["remoteZoneAwareQuota"])
			if tc.wantReason == "" {
				assert.Nil(t, entry["reason"])
			} else {
				assert.Equal(t, tc.wantReason, entry["reason"])
			}
		})
	}
}

// TestQuotaOpErrorEvents verifies ER FR-9.2 "Cross-zone rejection logged with zone context"
// and the failure events, together with the gRPC code mapping.
func TestQuotaOpErrorEvents(t *testing.T) {
	notFound := &api.JSONError{StatusCode: http.StatusNotFound, Err: []api.Error{{Message: "not found"}}}
	capErr := &api.JSONError{StatusCode: http.StatusBadRequest, Err: []api.Error{{Message: "Quota operations are not enabled for this access zone"}}}
	cases := []struct {
		name      string
		err       error
		mode      quotaMode
		wantCode  codes.Code
		wantEvent string
		wantLevel string
	}{
		{"not found in zone-scoped mode is a cross-zone rejection", notFound, quotaModeV27Zone, codes.NotFound, quotaEventCrossZoneRejected, "info"},
		{"not found without zone scoping is a plain failure", notFound, quotaModeV27ZoneOmitted, codes.NotFound, quotaEventOperationFailed, "info"},
		{"capability rejection", capErr, quotaModeV27Zone, codes.FailedPrecondition, quotaEventOperationFailed, "info"},
		{"transient failure", errors.New("context deadline exceeded"), quotaModeV27Zone, codes.Internal, quotaEventOperationFailed, "warn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			got := quotaOpError(context.Background(), tc.err, "volume expansion", quotaOperationUpdate, "tenant-a", tc.mode)
			assert.Equal(t, tc.wantCode, status.Code(got))

			entry := quotaLogEntry(t, logs, tc.wantEvent, "")
			require.NotNil(t, entry, "expected event %s", tc.wantEvent)
			assert.Equal(t, tc.wantLevel, entry["level"])
			assert.Equal(t, "tenant-a", entry["targetZone"])
			assert.Equal(t, "update", entry["operation"])
			assert.Equal(t, "failure", entry["outcome"])
			if tc.wantEvent == quotaEventCrossZoneRejected {
				assert.Equal(t, true, entry["crossZoneRejection"])
				assert.Equal(t, "undisclosed", entry["quotaZone"], "the other zone must not be disclosed")
			} else {
				assert.Nil(t, entry["crossZoneRejection"])
			}
		})
	}

	assert.Nil(t, quotaOpError(context.Background(), nil, "x", quotaOperationUpdate, "z", quotaModeV27Zone))
}
