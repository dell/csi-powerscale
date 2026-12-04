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
	"context"
	"strings"
	"testing"

	isi "github.com/dell/gopowerscale"
	"github.com/dell/gopowerscale/api"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	apiv2 "github.com/dell/gopowerscale/api/v2"
	isimocks "github.com/dell/gopowerscale/mocks"
	"github.com/stretchr/testify/mock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// zoneFromParams extracts the value of the "zone" query parameter from an
// OrderedValues, or "" when it is absent (the zone-omitted / non-zone case).
func zoneFromParams(params api.OrderedValues) string {
	for _, kv := range params {
		if len(kv) == 2 && string(kv[0]) == "zone" {
			return string(kv[1])
		}
	}
	return ""
}

func newMockedIsiService() (*isiService, *isimocks.Client) {
	mockAPI := &isimocks.Client{}
	// Quota lifecycle success logs read the cached PAPI version for their oneFSVersion field.
	mockAPI.On("APIVersion").Return(uint8(27)).Maybe()
	return &isiService{endpoint: "http://localhost:8080", client: &isi.Client{API: mockAPI}}, mockAPI
}

// TestCreateQuotaZoneRouting verifies CreateQuota dispatches to the correct
// PAPI endpoint and zone per the resolved quota mode (ER FR-2.1, Cases 1/3/4).
func TestCreateQuotaZoneRouting(t *testing.T) {
	cases := []struct {
		name       string
		mode       quotaMode
		accessZone string
		wantPath   string
		wantZone   string
	}{
		{name: "v1 non-zone -> platform/1, no zone", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPath: "platform/1/quota/quotas", wantZone: ""},
		{name: "v27 zone omitted -> platform/27, no zone", mode: quotaModeV27ZoneOmitted, accessZone: "tenant-a", wantPath: "platform/27/quota/quotas", wantZone: ""},
		{name: "v27 zone -> platform/27, ?zone=tenant-a", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPath: "platform/27/quota/quotas", wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var gotPath, gotZone string
			mockAPI.On("Post", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(1).(string)
				gotZone = zoneFromParams(args.Get(3).(api.OrderedValues))
			}).Once()

			_, err := svc.CreateQuota(context.Background(), "/ifs/tenant-a/vol-1", "vol-1", "0", "0", "0", 100, true, tc.accessZone, tc.mode)
			if err != nil {
				t.Fatalf("CreateQuota error: %v", err)
			}
			if gotPath != tc.wantPath {
				t.Errorf("path = %q, want %q", gotPath, tc.wantPath)
			}
			if gotZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", gotZone, tc.wantZone)
			}
		})
	}
}

// TestGetQuotaByPathZoneRouting verifies GetQuotaByPath dispatches to the v27
// zone-aware endpoint on the zone-scoped path (ER FR-3.3) and preserves the v1
// path lookup otherwise.
func TestGetQuotaByPathZoneRouting(t *testing.T) {
	cases := []struct {
		name          string
		mode          quotaMode
		accessZone    string
		wantPathHas27 bool
		wantZone      string
	}{
		{name: "v1 non-zone -> v1 path lookup", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPathHas27: false, wantZone: ""},
		{name: "v27 zone omitted -> v27, no zone", mode: quotaModeV27ZoneOmitted, accessZone: "tenant-a", wantPathHas27: true, wantZone: ""},
		{name: "v27 zone -> v27, zone=tenant-a", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPathHas27: true, wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var gotPath, gotZone string
			mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(1).(string)
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					gotZone = zoneFromParams(p)
				}
				// Populate a quota in the response for the v27 list-shaped reply.
				if resp, ok := args.Get(5).(*apiv1.IsiQuotaListResp); ok {
					*resp = apiv1.IsiQuotaListResp{Quotas: []apiv1.IsiQuota{{ID: "Q-1"}}}
				}
			}).Once()

			_, err := svc.GetQuotaByPath(context.Background(), "/ifs/tenant-a/vol-1", tc.accessZone, tc.mode)
			if err != nil {
				t.Fatalf("GetQuotaByPath error: %v", err)
			}
			if strings.Contains(gotPath, "platform/27") != tc.wantPathHas27 {
				t.Errorf("path = %q, want contains platform/27 = %v", gotPath, tc.wantPathHas27)
			}
			if gotZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", gotZone, tc.wantZone)
			}
		})
	}
}

// TestClearQuotaByIDZoneRouting verifies ClearQuotaByID dispatches to the v27
// zone-aware delete on the zone-scoped path (ER FR-4.2) and the v1 delete
// otherwise.
func TestClearQuotaByIDZoneRouting(t *testing.T) {
	cases := []struct {
		name          string
		mode          quotaMode
		accessZone    string
		wantPathHas27 bool
		wantZone      string
	}{
		{name: "v1 non-zone -> v1 delete", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPathHas27: false, wantZone: ""},
		{name: "v27 zone omitted -> v27 delete, no zone", mode: quotaModeV27ZoneOmitted, accessZone: "tenant-a", wantPathHas27: true, wantZone: ""},
		{name: "v27 zone -> v27 delete, zone=tenant-a", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPathHas27: true, wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var gotPath, gotZone string
			mockAPI.On("Delete", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(1).(string)
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					gotZone = zoneFromParams(p)
				}
			}).Once()

			if err := svc.ClearQuotaByID(context.Background(), "Q-1", tc.accessZone, tc.mode); err != nil {
				t.Fatalf("ClearQuotaByID error: %v", err)
			}
			if strings.Contains(gotPath, "platform/27") != tc.wantPathHas27 {
				t.Errorf("path = %q, want contains platform/27 = %v", gotPath, tc.wantPathHas27)
			}
			if gotZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", gotZone, tc.wantZone)
			}
		})
	}
}

// TestUpdateQuotaSizeZoneRouting verifies ControllerExpandVolume's hard-threshold
// update dispatches to UpdateQuotaSizeByIDWithZone (v27, ?zone=) on the zone-scoped
// path and UpdateQuotaSizeByID (v1) otherwise (ER FR-4.1).
func TestUpdateQuotaSizeZoneRouting(t *testing.T) {
	cases := []struct {
		name          string
		mode          quotaMode
		accessZone    string
		wantPathHas27 bool
		wantZone      string
	}{
		{name: "v1 non-zone -> v1 put", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPathHas27: false, wantZone: ""},
		{name: "v27 zone omitted -> v27 put, no zone", mode: quotaModeV27ZoneOmitted, accessZone: "tenant-a", wantPathHas27: true, wantZone: ""},
		{name: "v27 zone -> v27 put, zone=tenant-a", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPathHas27: true, wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var gotPath, gotZone string
			mockAPI.On("Put", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(1).(string)
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					gotZone = zoneFromParams(p)
				}
			}).Once()

			if err := svc.UpdateQuotaSize(context.Background(), "Q-1", 200, 160, 120, 0, tc.accessZone, tc.mode); err != nil {
				t.Fatalf("UpdateQuotaSize error: %v", err)
			}
			if strings.Contains(gotPath, "platform/27") != tc.wantPathHas27 {
				t.Errorf("path = %q, want contains platform/27 = %v", gotPath, tc.wantPathHas27)
			}
			if gotZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", gotZone, tc.wantZone)
			}
		})
	}
}

// TestModifyQuotaZoneRouting verifies ControllerModifyVolume's soft/advisory
// threshold update dispatches to UpdateQuotaThresholdsByIDWithZone (v27, ?zone=)
// on the zone-scoped path and ModifyQuotaByID (v1) otherwise (ER FR-4.4).
func TestModifyQuotaZoneRouting(t *testing.T) {
	cases := []struct {
		name          string
		mode          quotaMode
		accessZone    string
		wantPathHas27 bool
		wantZone      string
	}{
		{name: "v1 non-zone -> v1 put", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPathHas27: false, wantZone: ""},
		{name: "v27 zone omitted -> v27 put, no zone", mode: quotaModeV27ZoneOmitted, accessZone: "tenant-a", wantPathHas27: true, wantZone: ""},
		{name: "v27 zone -> v27 put, zone=tenant-a", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPathHas27: true, wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var gotPath, gotZone string
			// v27 UpdateQuotaThresholdsByIDWithZone uses Put(path, id, params, ...);
			// v1 ModifyQuotaByID uses DoWithHeaders(method, path, id, params, ...).
			mockAPI.On("Put", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(1).(string)
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					gotZone = zoneFromParams(p)
				}
			}).Maybe()
			mockAPI.On("DoWithHeaders", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(2).(string)
				if p, ok := args.Get(4).(api.OrderedValues); ok {
					gotZone = zoneFromParams(p)
				}
			}).Maybe()

			params := map[string]interface{}{"SoftLimit": int64(80), "AdvisoryLimit": int64(60)}
			if err := svc.ModifyQuota(context.Background(), "Q-1", params, tc.accessZone, tc.mode); err != nil {
				t.Fatalf("ModifyQuota error: %v", err)
			}
			if strings.Contains(gotPath, "platform/27") != tc.wantPathHas27 {
				t.Errorf("path = %q, want contains platform/27 = %v", gotPath, tc.wantPathHas27)
			}
			if gotZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", gotZone, tc.wantZone)
			}
		})
	}
}

// TestDeleteQuotaByExportZoneRouting verifies the export-backed DeleteVolume quota
// clear dispatches to ClearQuotaByIDWithZone (v27, ?zone=) on the zone-scoped path
// and ClearQuotaByID (v1) otherwise (ER FR-4.2). The export (carrying the quota ID
// in its description) is resolved first via GetExportByIDWithZone.
func TestDeleteQuotaByExportZoneRouting(t *testing.T) {
	cases := []struct {
		name          string
		mode          quotaMode
		accessZone    string
		wantPathHas27 bool
		wantZone      string
	}{
		{name: "v1 non-zone -> v1 delete", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPathHas27: false, wantZone: ""},
		{name: "v27 zone -> v27 delete, zone=tenant-a", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPathHas27: true, wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				if resp, ok := args.Get(5).(*apiv2.ExportList); ok {
					*resp = apiv2.ExportList{&apiv2.Export{ID: 557, Description: "CSI_QUOTA_ID:Q-1"}}
				}
			})
			var gotPath, gotZone string
			mockAPI.On("Delete", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				gotPath = args.Get(1).(string)
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					gotZone = zoneFromParams(p)
				}
			}).Once()

			if err := svc.DeleteQuotaByExportIDWithZone(context.Background(), "vol-1", 557, tc.accessZone, tc.mode); err != nil {
				t.Fatalf("DeleteQuotaByExportIDWithZone error: %v", err)
			}
			if strings.Contains(gotPath, "platform/27") != tc.wantPathHas27 {
				t.Errorf("path = %q, want contains platform/27 = %v", gotPath, tc.wantPathHas27)
			}
			if gotZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", gotZone, tc.wantZone)
			}
		})
	}
}

// TestGetVolumeQuotaZoneRouting verifies the export-backed quota ID lookup used
// by the CreateVolume idempotency re-check / expand / modify paths is zone-scoped
// on the zone-scoped path: GetQuotaByIDWithZone (v27, ?zone=) vs GetQuotaByID (v1).
func TestGetVolumeQuotaZoneRouting(t *testing.T) {
	cases := []struct {
		name          string
		mode          quotaMode
		accessZone    string
		wantPathHas27 bool
		wantZone      string
	}{
		{name: "v1 non-zone -> GetQuotaByID v1", mode: quotaModeV1NonZone, accessZone: "tenant-a", wantPathHas27: false, wantZone: ""},
		{name: "v27 zone -> GetQuotaByIDWithZone v27 zone", mode: quotaModeV27Zone, accessZone: "tenant-a", wantPathHas27: true, wantZone: "tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var quotaGetPath, quotaGetZone string
			// First Get resolves the export (carrying the quota ID); second Get is
			// the zone-scoped quota ID lookup under test.
			mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				if resp, ok := args.Get(5).(*apiv2.ExportList); ok {
					*resp = apiv2.ExportList{&apiv2.Export{ID: 456, Description: "CSI_QUOTA_ID:Q-1"}}
					return
				}
				if resp, ok := args.Get(5).(*apiv1.IsiQuotaListResp); ok {
					quotaGetPath = args.Get(1).(string)
					if p, ok := args.Get(3).(api.OrderedValues); ok {
						quotaGetZone = zoneFromParams(p)
					}
					*resp = apiv1.IsiQuotaListResp{Quotas: []apiv1.IsiQuota{{ID: "Q-1"}}}
				}
			})

			_, err := svc.GetVolumeQuota(context.Background(), "vol-1", 456, tc.accessZone, tc.mode)
			if err != nil {
				t.Fatalf("GetVolumeQuota error: %v", err)
			}
			if strings.Contains(quotaGetPath, "platform/27") != tc.wantPathHas27 {
				t.Errorf("quota lookup path = %q, want contains platform/27 = %v", quotaGetPath, tc.wantPathHas27)
			}
			if quotaGetZone != tc.wantZone {
				t.Errorf("zone = %q, want %q", quotaGetZone, tc.wantZone)
			}
		})
	}
}

// TestGetVolumeQuotaCrossZoneNotFound verifies the cross-zone rejection contract
// (ER FR-3.1 / FR-9.1, plan Phase 4/6): on the zone-scoped path a quota that lives
// in another access zone is reported by the v27 PAPI as not-found, so the
// zone-scoped GetQuotaByIDWithZone lookup surfaces a not-found error that the
// controller maps to codes.NotFound without disclosing the other zone's quota.
func TestGetVolumeQuotaCrossZoneNotFound(t *testing.T) {
	svc, mockAPI := newMockedIsiService()
	// First Get resolves the export (carrying the quota ID); the second Get is the
	// zone-scoped quota lookup, which returns an empty list for the wrong zone and
	// thus the v27 "quota not found for id ... in zone ..." error.
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		if resp, ok := args.Get(5).(*apiv2.ExportList); ok {
			*resp = apiv2.ExportList{&apiv2.Export{ID: 456, Description: "CSI_QUOTA_ID:Q-1"}}
			return
		}
		if resp, ok := args.Get(5).(*apiv1.IsiQuotaListResp); ok {
			// Empty quota list => the quota is not in the requested (tenant-a) zone.
			*resp = apiv1.IsiQuotaListResp{Quotas: []apiv1.IsiQuota{}}
		}
	})

	_, err := svc.GetVolumeQuota(context.Background(), "vol-1", 456, "tenant-a", quotaModeV27Zone)
	if err == nil {
		t.Fatalf("expected a not-found error for a cross-zone quota, got nil")
	}
	if !isQuotaNotFoundErr(err) {
		t.Errorf("error %q is not classified as quota-not-found (controller would not map it to NotFound)", err.Error())
	}
}

// TestDeleteQuotaByExportBrownfieldFallback verifies the path fallback on delete for an
// adopted export without a CSI_QUOTA_ID marker (ER AC-007): the quota is found by a
// zone-scoped path lookup and cleared with its zone, only when the caller asks for the
// fallback; a quota-less volume stays a no-op; a capability rejection is returned.
func TestDeleteQuotaByExportBrownfieldFallback(t *testing.T) {
	path := "/ifs/data/IREN/vol-1"
	capErr := &api.JSONError{StatusCode: 400, Err: []api.Error{{Message: "Quota operations are not enabled for this access zone"}}}
	cases := []struct {
		name         string
		fallback     bool
		quotas       []apiv1.IsiQuota
		lookupErr    error
		wantDelete   bool
		wantQuotaGet bool
		wantErr      bool
	}{
		{name: "fallback off: no marker means no quota call", fallback: false, wantDelete: false, wantQuotaGet: false},
		{name: "fallback on: quota found by path is cleared", fallback: true, quotas: []apiv1.IsiQuota{{ID: "Q-brown", Path: path}}, wantDelete: true, wantQuotaGet: true},
		{name: "fallback on: no quota at path is a no-op", fallback: true, quotas: []apiv1.IsiQuota{}, wantDelete: false, wantQuotaGet: true},
		{name: "fallback on: capability rejection is returned", fallback: true, lookupErr: capErr, wantDelete: false, wantQuotaGet: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var quotaGet, deleted bool
			var deletedID, deletedZone, lookupZone string
			// 1st Get resolves the export (no CSI_QUOTA_ID marker), 2nd is the path lookup.
			mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				*(args.Get(5).(*apiv2.ExportList)) = apiv2.ExportList{&apiv2.Export{ID: 557, Description: "manually created", Paths: &[]string{path}}}
			}).Once()
			mockAPI.On("Get", anyArgs...).Return(tc.lookupErr).Run(func(args mock.Arguments) {
				quotaGet = true
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					lookupZone = zoneFromParams(p)
				}
				if resp, ok := args.Get(5).(*apiv1.IsiQuotaListResp); ok {
					*resp = apiv1.IsiQuotaListResp{Quotas: tc.quotas}
				}
			}).Maybe()
			mockAPI.On("Delete", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				deleted = true
				deletedID = args.Get(2).(string)
				if p, ok := args.Get(3).(api.OrderedValues); ok {
					deletedZone = zoneFromParams(p)
				}
			}).Maybe()

			err := svc.DeleteQuotaByExportIDWithZoneFallback(context.Background(), "vol-1", 557, "IREN", quotaModeV27Zone, tc.fallback)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantQuotaGet != quotaGet {
				t.Errorf("quota path lookup happened = %v, want %v", quotaGet, tc.wantQuotaGet)
			}
			if deleted != tc.wantDelete {
				t.Errorf("quota deleted = %v, want %v", deleted, tc.wantDelete)
			}
			if tc.wantDelete {
				if deletedID != "Q-brown" || deletedZone != "IREN" {
					t.Errorf("deleted id/zone = %q/%q, want Q-brown/IREN", deletedID, deletedZone)
				}
				if lookupZone != "IREN" {
					t.Errorf("path lookup zone = %q, want IREN (zone-scoped)", lookupZone)
				}
			}
		})
	}
}

// TestDeleteQuotaStaleMarkerClearsOwnQuota verifies a marker whose quota ID does not exist
// (deleted out of band or malformed, OneFS answers 404) does not orphan the volume's own
// quota: with the fallback on, the quota found at the exact export path is cleared; a quota
// at another path is never touched; with the fallback off, or when no quota exists at the
// path, the 404 is returned for the caller's idempotent handling.
func TestDeleteQuotaStaleMarkerClearsOwnQuota(t *testing.T) {
	path := "/ifs/data/IREN/vol-1"
	notFound := &api.JSONError{StatusCode: 404, Err: []api.Error{{Message: "not found"}}}
	cases := []struct {
		name        string
		fallback    bool
		pathQuotas  []apiv1.IsiQuota
		wantDeleted []string
		wantErr     bool
	}{
		{name: "own quota at export path is cleared", fallback: true, pathQuotas: []apiv1.IsiQuota{{ID: "Q-own", Path: path}}, wantDeleted: []string{"Q-stale", "Q-own"}},
		{name: "no quota at the path: 404 returned for idempotent handling", fallback: true, pathQuotas: []apiv1.IsiQuota{}, wantDeleted: []string{"Q-stale"}, wantErr: true},
		{name: "quota at a different path is never cleared", fallback: true, pathQuotas: []apiv1.IsiQuota{{ID: "Q-other", Path: "/ifs/data/IREN/other"}}, wantDeleted: []string{"Q-stale"}, wantErr: true},
		{name: "fallback off: no path probe", fallback: false, wantDeleted: []string{"Q-stale"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mockAPI := newMockedIsiService()
			var deleted []string
			mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				switch resp := args.Get(5).(type) {
				case *apiv2.ExportList:
					*resp = apiv2.ExportList{&apiv2.Export{ID: 557, Description: "CSI_QUOTA_ID:Q-stale", Paths: &[]string{path}}}
				case *apiv1.IsiQuotaListResp:
					*resp = apiv1.IsiQuotaListResp{Quotas: tc.pathQuotas}
				}
			})
			mockAPI.On("Delete", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
				deleted = append(deleted, args.Get(2).(string))
			}).Maybe()
			// the first DELETE (the marker's ID) is a 404
			mockAPI.ExpectedCalls = append([]*mock.Call{{Method: "Delete", Arguments: anyArgs, ReturnArguments: mock.Arguments{notFound}, Repeatability: 1,
				RunFn: func(args mock.Arguments) { deleted = append(deleted, args.Get(2).(string)) }}}, mockAPI.ExpectedCalls...)

			err := svc.DeleteQuotaByExportIDWithZoneFallback(context.Background(), "vol-1", 557, "IREN", quotaModeV27Zone, tc.fallback)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if strings.Join(deleted, ",") != strings.Join(tc.wantDeleted, ",") {
				t.Errorf("deleted quota IDs = %v, want %v", deleted, tc.wantDeleted)
			}
		})
	}
}

// TestGetVolumeQuotaBrownfieldPathFallback verifies the ER AC-007 brownfield
// fallback: when an adopted export carries no CSI_QUOTA_ID marker, GetVolumeQuota
// falls back to a zone-scoped lookup by the export's backing path so a pre-existing
// quota is still discovered (instead of reporting "No quota set on the volume").
func TestGetVolumeQuotaBrownfieldPathFallback(t *testing.T) {
	svc, mockAPI := newMockedIsiService()
	var sawPathLookup bool
	var pathLookupZone string
	brownfieldPath := "/ifs/data/IREN/vol-1"
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		if resp, ok := args.Get(5).(*apiv2.ExportList); ok {
			// Adopted export: real backing path, but no CSI_QUOTA_ID marker.
			*resp = apiv2.ExportList{&apiv2.Export{ID: 456, Description: "manually created", Paths: &[]string{brownfieldPath}}}
			return
		}
		if resp, ok := args.Get(5).(*apiv1.IsiQuotaListResp); ok {
			sawPathLookup = true
			if p, ok := args.Get(3).(api.OrderedValues); ok {
				pathLookupZone = zoneFromParams(p)
			}
			*resp = apiv1.IsiQuotaListResp{Quotas: []apiv1.IsiQuota{{ID: "Q-brown", Path: brownfieldPath}}}
		}
	})

	quota, err := svc.GetVolumeQuota(context.Background(), "vol-1", 456, "IREN", quotaModeV27Zone)
	if err != nil {
		t.Fatalf("GetVolumeQuota error: %v", err)
	}
	if !sawPathLookup {
		t.Fatalf("expected a path-based quota lookup fallback, none happened")
	}
	if pathLookupZone != "IREN" {
		t.Errorf("fallback lookup zone = %q, want IREN (must stay zone-scoped)", pathLookupZone)
	}
	if quota == nil || quota.ID != "Q-brown" {
		t.Fatalf("expected quota Q-brown from path fallback, got %+v", quota)
	}
}

// TestGetVolumeQuotaNoMarkerNoQuotaStillNotFound verifies that when an export has
// no CSI_QUOTA_ID marker AND the path fallback finds no quota, GetVolumeQuota still
// returns the "No quota set on the volume" not-found condition (so a genuinely
// quota-less volume behaves as before).
func TestGetVolumeQuotaNoMarkerNoQuotaStillNotFound(t *testing.T) {
	svc, mockAPI := newMockedIsiService()
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		if resp, ok := args.Get(5).(*apiv2.ExportList); ok {
			*resp = apiv2.ExportList{&apiv2.Export{ID: 456, Description: "no marker", Paths: &[]string{"/ifs/data/IREN/vol-1"}}}
			return
		}
		if resp, ok := args.Get(5).(*apiv1.IsiQuotaListResp); ok {
			*resp = apiv1.IsiQuotaListResp{Quotas: []apiv1.IsiQuota{}} // path lookup finds nothing
		}
	})

	_, err := svc.GetVolumeQuota(context.Background(), "vol-1", 456, "IREN", quotaModeV27Zone)
	if err == nil {
		t.Fatalf("expected a not-found error when no quota exists, got nil")
	}
	if !strings.Contains(err.Error(), "No quota set on the volume") {
		t.Errorf("error %q is not the expected no-quota-set condition", err.Error())
	}
	// The controller routes this through classifyQuotaError, which maps the
	// driver's "No quota set" phrasing to codes.NotFound.
	if code := status.Code(classifyQuotaError(err, "volume expansion", "IREN")); code != codes.NotFound {
		t.Errorf("classifyQuotaError code = %v, want NotFound", code)
	}
}

// TestResolveQuotaZoneModeUnsupportedNoSDKCall verifies ISSUE-001 / ISSUE-002:
// s.resolveQuotaZoneMode returns FailedPrecondition for the true+<27 cell with no
// SDK call, so the writable-snapshot path, DeleteVolume, ControllerExpandVolume, and
// ControllerModifyVolume all fail fast before reaching any quota SDK method.
func TestResolveQuotaZoneModeUnsupportedNoSDKCall(t *testing.T) {
	svc := &service{}
	mockAPI := &isimocks.Client{}
	// Confirm no Post/Get/Put/Delete calls are made.
	mockAPI.On("Post", anyArgs...).Return(nil).Maybe()
	mockAPI.On("Get", anyArgs...).Return(nil).Maybe()
	mockAPI.On("Put", anyArgs...).Return(nil).Maybe()
	mockAPI.On("Delete", anyArgs...).Return(nil).Maybe()

	cfg := &IsilonClusterConfig{
		ClusterName:    "cluster1",
		ZoneAwareQuota: boolPtr(true),
		isiSvc:         &isiService{client: &isi.Client{API: mockAPI}},
	}
	// true + APIVersion 25 (<27) => quotaModeUnsupported
	mode, err := svc.resolveQuotaZoneMode(cfg, 25)
	if err == nil {
		t.Fatalf("expected FailedPrecondition error for true+<27, got nil (mode=%v)", mode)
	}
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition {
		t.Errorf("expected FailedPrecondition, got %v", err)
	}
	if !strings.Contains(err.Error(), "OneFS 9.16 or later") {
		t.Errorf("error message missing version hint: %q", err.Error())
	}
	mockAPI.AssertNotCalled(t, "Post")
	mockAPI.AssertNotCalled(t, "Get")
	mockAPI.AssertNotCalled(t, "Put")
	mockAPI.AssertNotCalled(t, "Delete")
}

// TestValidateResolvedZoneEmptyTokenBlocksSDKCall verifies ISSUE-002 Case 4-empty:
// validateResolvedZone rejects an empty accessZone on the zone-scoped path with
// FailedPrecondition before any SDK call, covering DeleteVolume, ControllerExpandVolume,
// and ControllerModifyVolume when ParseNormalizedVolumeID yields an empty zone token.
func TestValidateResolvedZoneEmptyTokenBlocksSDKCall(t *testing.T) {
	cases := []struct {
		name       string
		mode       quotaMode
		zone       string
		wantErrMsg string
	}{
		{
			name:       "zone-scoped + empty zone (Delete/Expand/Modify) -> FailedPrecondition",
			mode:       quotaModeV27Zone,
			zone:       "",
			wantErrMsg: "cannot determine access zone for volume",
		},
		{
			name:       "zone-scoped + whitespace zone -> FailedPrecondition",
			mode:       quotaModeV27Zone,
			zone:       "   ",
			wantErrMsg: "cannot determine access zone for volume",
		},
		{
			name: "zone-omitted (Case 3) + empty zone -> no error (deliberate)",
			mode: quotaModeV27ZoneOmitted,
			zone: "",
		},
		{
			name: "v1 non-zone + empty zone -> no error",
			mode: quotaModeV1NonZone,
			zone: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateResolvedZone(tc.mode, tc.zone)
			if tc.wantErrMsg != "" {
				if err == nil {
					t.Fatalf("validateResolvedZone(%v, %q) = nil, want error", tc.mode, tc.zone)
				}
				st, ok := status.FromError(err)
				if !ok || st.Code() != codes.FailedPrecondition {
					t.Errorf("code = %v, want FailedPrecondition", st.Code())
				}
				if !strings.Contains(err.Error(), tc.wantErrMsg) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.wantErrMsg)
				}
			} else if err != nil {
				t.Errorf("validateResolvedZone(%v, %q) = %v, want nil", tc.mode, tc.zone, err)
			}
		})
	}
}
