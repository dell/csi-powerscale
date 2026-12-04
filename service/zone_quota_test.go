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
	"errors"
	"net/http"
	"strings"
	"testing"

	isi "github.com/dell/gopowerscale"
	isiApi "github.com/dell/gopowerscale/api"
	isimocks "github.com/dell/gopowerscale/mocks"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestIsZoneAwareQuotaEnabled verifies the per-cluster opt-in resolution:
// non-nil returns its value, nil (omitted) resolves to false. No env/config fallback.
func TestIsZoneAwareQuotaEnabled(t *testing.T) {
	cases := []struct {
		name string
		cfg  IsilonClusterConfig
		want bool
	}{
		{name: "explicit true", cfg: IsilonClusterConfig{ZoneAwareQuota: boolPtr(true)}, want: true},
		{name: "explicit false", cfg: IsilonClusterConfig{ZoneAwareQuota: boolPtr(false)}, want: false},
		{name: "omitted resolves false", cfg: IsilonClusterConfig{ZoneAwareQuota: nil}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.isZoneAwareQuotaEnabled(); got != tc.want {
				t.Errorf("isZoneAwareQuotaEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestResolveQuotaMode verifies the 4-cell (resolved zoneAwareQuota x APIVersion) matrix.
func TestResolveQuotaMode(t *testing.T) {
	cases := []struct {
		name       string
		zoneAware  bool
		apiVersion uint8
		want       quotaMode
	}{
		{name: "false + <27 -> v1 non-zone", zoneAware: false, apiVersion: 5, want: quotaModeV1NonZone},
		{name: "false + >=27 -> v27 zone omitted", zoneAware: false, apiVersion: 27, want: quotaModeV27ZoneOmitted},
		{name: "false + >27 -> v27 zone omitted", zoneAware: false, apiVersion: 28, want: quotaModeV27ZoneOmitted},
		{name: "true + <27 -> unsupported", zoneAware: true, apiVersion: 3, want: quotaModeUnsupported},
		{name: "true + >=27 -> v27 zone", zoneAware: true, apiVersion: 27, want: quotaModeV27Zone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveQuotaMode(tc.zoneAware, tc.apiVersion); got != tc.want {
				t.Errorf("resolveQuotaMode(%v, %d) = %v, want %v", tc.zoneAware, tc.apiVersion, got, tc.want)
			}
		})
	}
}

// TestResolveQuotaModeUsesZone reports whether the resolved mode targets the v27
// endpoint and whether a zone should be passed on the wire.
func TestResolveQuotaModeUsesZone(t *testing.T) {
	if !quotaModeV27Zone.usesZone() {
		t.Errorf("quotaModeV27Zone.usesZone() = false, want true")
	}
	for _, m := range []quotaMode{quotaModeV1NonZone, quotaModeV27ZoneOmitted, quotaModeUnsupported} {
		if m.usesZone() {
			t.Errorf("%v.usesZone() = true, want false", m)
		}
	}
	for _, m := range []quotaMode{quotaModeV27ZoneOmitted, quotaModeV27Zone} {
		if !m.usesV27() {
			t.Errorf("%v.usesV27() = false, want true", m)
		}
	}
	if quotaModeV1NonZone.usesV27() {
		t.Errorf("quotaModeV1NonZone.usesV27() = true, want false")
	}
}

// TestRescaleThreshold verifies the overflow-safe multiply-before-divide rescale
// used on expand (ER FR-4.1). The prior integer-division form collapsed to a
// stale value; the naive int64 multiply overflows at byte scale.
func TestRescaleThreshold(t *testing.T) {
	const gi = int64(1073741824)
	cases := []struct {
		name                           string
		threshold, requiredBytes, hard int64
		want                           int64
	}{
		{name: "100Gi->150Gi soft 80Gi->120Gi", threshold: 80 * gi, requiredBytes: 150 * gi, hard: 100 * gi, want: 120 * gi},
		{name: "100Gi->200Gi soft 80Gi->160Gi (no overflow)", threshold: 80 * gi, requiredBytes: 200 * gi, hard: 100 * gi, want: 160 * gi},
		{name: "advisory 60Gi 100->200 -> 120Gi", threshold: 60 * gi, requiredBytes: 200 * gi, hard: 100 * gi, want: 120 * gi},
		{name: "zero hard -> 0", threshold: 80 * gi, requiredBytes: 150 * gi, hard: 0, want: 0},
		{name: "zero threshold -> 0", threshold: 0, requiredBytes: 200 * gi, hard: 100 * gi, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rescaleThreshold(tc.threshold, tc.requiredBytes, tc.hard); got != tc.want {
				t.Errorf("rescaleThreshold(%d, %d, %d) = %d, want %d", tc.threshold, tc.requiredBytes, tc.hard, got, tc.want)
			}
		})
	}
}

// TestQuotaModeString verifies the human-readable rendering used in logs.
func TestQuotaModeString(t *testing.T) {
	cases := map[quotaMode]string{
		quotaModeV1NonZone:      "v1-non-zone",
		quotaModeV27ZoneOmitted: "v27-zone-omitted",
		quotaModeV27Zone:        "v27-zone",
		quotaModeUnsupported:    "unsupported",
		quotaMode(99):           "unknown",
	}
	for m, want := range cases {
		if got := m.String(); got != want {
			t.Errorf("quotaMode(%d).String() = %q, want %q", int(m), got, want)
		}
	}
}

// TestOneFSAPIVersion verifies the nil-safe PAPI version accessor.
func TestOneFSAPIVersion(t *testing.T) {
	var nilSvc *isiService
	if got := nilSvc.oneFSAPIVersion(); got != 0 {
		t.Errorf("nil svc oneFSAPIVersion() = %d, want 0", got)
	}
	if got := (&isiService{}).oneFSAPIVersion(); got != 0 {
		t.Errorf("nil client oneFSAPIVersion() = %d, want 0", got)
	}
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(27))
	svc := &isiService{client: &isi.Client{API: mockAPI}}
	if got := svc.oneFSAPIVersion(); got != 27 {
		t.Errorf("mocked oneFSAPIVersion() = %d, want 27", got)
	}
}

// TestValidateResolvedZone verifies the Case 4-empty guard: a zone-scoped call
// with a missing/empty target zone is rejected with FailedPrecondition before any
// SDK call, while all other modes (incl. the deliberate zone-omitted Case 3) pass.
func TestValidateResolvedZone(t *testing.T) {
	cases := []struct {
		name      string
		mode      quotaMode
		zone      string
		wantErr   bool
		wantInMsg string
	}{
		{name: "v27 zone with resolved zone passes", mode: quotaModeV27Zone, zone: "tenant-a", wantErr: false},
		{name: "v27 zone with empty zone rejected", mode: quotaModeV27Zone, zone: "", wantErr: true, wantInMsg: "cannot determine access zone for volume"},
		{name: "v27 zone with whitespace zone rejected", mode: quotaModeV27Zone, zone: "  ", wantErr: true, wantInMsg: "cannot determine access zone for volume"},
		{name: "v27 zone omitted (case 3) passes with empty zone", mode: quotaModeV27ZoneOmitted, zone: "", wantErr: false},
		{name: "v1 non-zone passes with empty zone", mode: quotaModeV1NonZone, zone: "", wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateResolvedZone(tc.mode, tc.zone)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("validateResolvedZone(%v, %q) = nil, want error", tc.mode, tc.zone)
				}
				if status.Code(err) != codes.FailedPrecondition {
					t.Errorf("code = %v, want FailedPrecondition", status.Code(err))
				}
				if !strings.Contains(err.Error(), tc.wantInMsg) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.wantInMsg)
				}
			} else if err != nil {
				t.Errorf("validateResolvedZone(%v, %q) = %v, want nil", tc.mode, tc.zone, err)
			}
		})
	}
}

// TestResolveReplicationQuotaZone verifies the dual-cluster replication matrix
// (ER FR-6.1): zone-aware only when both clusters opt in and both >=27; either
// opted-in cluster pre-9.16 -> FailedPrecondition; either opted-in cluster in CSM
// Authorization proxy mode -> proxy FailedPrecondition; either false -> non-zone.
func TestResolveReplicationQuotaZone(t *testing.T) {
	cases := []struct {
		name        string
		srcAware    bool
		srcVer      uint8
		srcProxy    bool
		remoteAware bool
		remoteVer   uint8
		remoteProxy bool
		wantZone    bool
		wantErr     bool
		wantInMsg   string
	}{
		{name: "both true + both 27 -> zone", srcAware: true, srcVer: 27, remoteAware: true, remoteVer: 27, wantZone: true},
		{name: "both false -> non-zone", srcAware: false, srcVer: 27, remoteAware: false, remoteVer: 27, wantZone: false},
		{name: "src true remote false -> non-zone", srcAware: true, srcVer: 27, remoteAware: false, remoteVer: 27, wantZone: false},
		{name: "src false remote true -> non-zone", srcAware: false, srcVer: 27, remoteAware: true, remoteVer: 27, wantZone: false},
		{name: "src true <27 -> error (src)", srcAware: true, srcVer: 5, remoteAware: true, remoteVer: 27, wantErr: true, wantInMsg: "src"},
		{name: "remote true <27 -> error (remote)", srcAware: true, srcVer: 27, remoteAware: true, remoteVer: 5, wantErr: true, wantInMsg: "remote"},
		// FR-9: src=false, remote=true, remoteVer<27 — remote opted in but is pre-9.16; must error naming remote cluster.
		{name: "src false remote true <27 -> error (remote)", srcAware: false, srcVer: 27, remoteAware: true, remoteVer: 5, wantErr: true, wantInMsg: "remote"},
		// ER FR-7.1: an opted-in cluster in proxy mode fails with the proxy-specific message (takes precedence over version gate).
		{name: "src true proxy -> proxy error", srcAware: true, srcVer: 27, srcProxy: true, remoteAware: true, remoteVer: 27, wantErr: true, wantInMsg: authorizationProxyUnsupportedMsg},
		{name: "remote true proxy -> proxy error", srcAware: true, srcVer: 27, remoteAware: true, remoteVer: 27, remoteProxy: true, wantErr: true, wantInMsg: authorizationProxyUnsupportedMsg},
		{name: "src false proxy -> non-zone (proxy ignored when not opted in)", srcAware: false, srcVer: 27, srcProxy: true, remoteAware: false, remoteVer: 27, wantZone: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveReplicationQuotaZone(
				replicationQuotaClusterState{aware: tc.srcAware, apiVer: tc.srcVer, proxy: tc.srcProxy, name: "src"},
				replicationQuotaClusterState{aware: tc.remoteAware, apiVer: tc.remoteVer, proxy: tc.remoteProxy, name: "remote"})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if status.Code(err) != codes.FailedPrecondition {
					t.Errorf("code = %v, want FailedPrecondition", status.Code(err))
				}
				if !strings.Contains(err.Error(), tc.wantInMsg) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.wantInMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantZone {
				t.Errorf("zone-aware = %v, want %v", got, tc.wantZone)
			}
		})
	}
}

func TestClassifyRemoteAccessZoneNotFoundAsFailedPrecondition(t *testing.T) {
	err := errors.New(`access zone "pr850nozone" not found`)

	got := classifyQuotaError(err, "remote replication quota", "pr850nozone")
	if status.Code(got) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition, got %s", status.Code(got))
	}
	if !strings.Contains(got.Error(), "remote array does not have access zone 'pr850nozone' required for replication quota") {
		t.Fatalf("unexpected error: %v", got)
	}
}

// TestIsQuotaNotFoundErr verifies ISSUE-001: not-found is classified independently
// of the SDK message layout. v1 lookups return "Quota not found: <path>" and v27
// zone-aware lookups return `quota not found for path ... in zone ...`; both must
// be recognised so first-time zone-aware replication creates the remote quota
// instead of failing with codes.Internal (ER FR-6.1).
func TestIsQuotaNotFoundErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil -> false", err: nil, want: false},
		{name: "v1 message -> true", err: errors.New("Quota not found: /ifs/tenant-a/vol-1"), want: true},
		{name: "v27 path message -> true", err: errors.New(`quota not found for path "/ifs/tenant-a/vol-1" in zone "tenant-a"`), want: true},
		{name: "v27 id message -> true", err: errors.New(`quota not found for id "Q-1" in zone "tenant-a"`), want: true},
		{name: "unrelated error -> false", err: errors.New("connection refused"), want: false},
		{name: "other not-found (no colon/for) -> false", err: errors.New("export not found"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isQuotaNotFoundErr(tc.err); got != tc.want {
				t.Errorf("isQuotaNotFoundErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestIsAuthorizationProxyMode verifies the CSM Authorization proxy-mode signal
// used to gate zone-scoped quota (ER FR-7.1): a localhost endpoint (the injected
// sidecar) means proxy mode, a real array endpoint does not.
func TestIsAuthorizationProxyMode(t *testing.T) {
	cases := []struct {
		name string
		cfg  IsilonClusterConfig
		want bool
	}{
		{name: "localhost endpoint -> proxy", cfg: IsilonClusterConfig{Endpoint: "localhost", MountEndpoint: "10.0.0.1"}, want: true},
		{name: "localhost endpointURL -> proxy", cfg: IsilonClusterConfig{EndpointURL: "https://localhost:8080"}, want: true},
		{name: "real endpoint -> not proxy", cfg: IsilonClusterConfig{Endpoint: "10.0.0.1", EndpointURL: "https://10.0.0.1:8080"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.isAuthorizationProxyMode(); got != tc.want {
				t.Errorf("isAuthorizationProxyMode() = %v, want %v", got, tc.want)
			}
		})
	}
}

// jsonErr builds an *isiApi.JSONError with the given HTTP status and message, as
// returned by gopowerscale for a PAPI error response.
func jsonErr(status int, msg string) error {
	return &isiApi.JSONError{StatusCode: status, Err: []isiApi.Error{{Message: msg}}}
}

// TestIsZoneQuotaCapabilityErr verifies detection of the OneFS "quota feature not
// usable in this access zone" rejections (quota_zone_aware=false, zone-switch),
// which the quota lifecycle surfaces as FailedPrecondition with no System fallback.
func TestIsZoneQuotaCapabilityErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil -> false", err: nil, want: false},
		{name: "not enabled for zone -> true", err: errors.New("Quota operations are not enabled for this access zone"), want: true},
		{name: "cannot change access zones -> true", err: errors.New("cannot change access zones unless starting from the System access zone"), want: true},
		{name: "JSONError not-enabled -> true", err: jsonErr(http.StatusBadRequest, "Quota operations are not enabled for this access zone"), want: true},
		{name: "plain not-found -> false", err: errors.New("Quota not found: /ifs/x"), want: false},
		{name: "transient -> false", err: errors.New("context deadline exceeded"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isZoneQuotaCapabilityErr(tc.err); got != tc.want {
				t.Errorf("isZoneQuotaCapabilityErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestClassifyQuotaError verifies the ER FR-9.1 / NFR-2 / Req-SEC-I-3 gRPC code
// mapping: cross-zone/absent quota -> NotFound (no disclosure), zone-capability /
// zone-switch / auth / other 4xx -> FailedPrecondition (no System fallback),
// transient or 5xx PAPI failures -> Internal (sidecar-retryable).
func TestClassifyQuotaError(t *testing.T) {
	const zone = "tenant-a"
	cases := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantSub  string
		wantZone bool
	}{
		{name: "nil -> nil", err: nil, wantCode: codes.OK},
		{name: "v27 not-found -> NotFound", err: errors.New(`quota not found for path "/ifs/tenant-a/v" in zone "tenant-a"`), wantCode: codes.NotFound, wantSub: "quota not found", wantZone: true},
		{name: "driver no-quota-set -> NotFound", err: errors.New("failed to get quota: No quota set on the volume 'v'"), wantCode: codes.NotFound, wantSub: "quota not found", wantZone: true},
		{name: "404 JSONError -> NotFound", err: jsonErr(http.StatusNotFound, "not here"), wantCode: codes.NotFound, wantZone: true},
		{name: "zone not quota-aware -> FailedPrecondition", err: jsonErr(http.StatusBadRequest, "Quota operations are not enabled for this access zone"), wantCode: codes.FailedPrecondition, wantSub: "no System-zone fallback", wantZone: true},
		{name: "zone switch -> FailedPrecondition", err: errors.New("cannot change access zones unless starting from the System access zone"), wantCode: codes.FailedPrecondition, wantSub: "no System-zone fallback", wantZone: true},
		{name: "403 -> FailedPrecondition", err: jsonErr(http.StatusForbidden, "denied"), wantCode: codes.FailedPrecondition, wantSub: "not authorized", wantZone: true},
		{name: "other 4xx -> FailedPrecondition", err: jsonErr(http.StatusConflict, "conflict"), wantCode: codes.FailedPrecondition, wantSub: "no System-zone fallback", wantZone: true},
		{name: "500 -> Internal", err: jsonErr(http.StatusInternalServerError, "boom"), wantCode: codes.Internal, wantZone: true},
		{name: "transient -> Internal", err: errors.New("context deadline exceeded"), wantCode: codes.Internal, wantZone: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyQuotaError(tc.err, "volume expansion", zone)
			if tc.wantCode == codes.OK {
				if got != nil {
					t.Fatalf("expected nil, got %v", got)
				}
				return
			}
			if status.Code(got) != tc.wantCode {
				t.Fatalf("code = %v, want %v (err=%v)", status.Code(got), tc.wantCode, got)
			}
			if tc.wantSub != "" && !strings.Contains(got.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", got.Error(), tc.wantSub)
			}
			if tc.wantZone && !strings.Contains(got.Error(), zone) {
				t.Errorf("error %q does not name access zone %q", got.Error(), zone)
			}
			// Req-SEC-I-3: never echo another zone's quota detail. The not-found
			// message must not leak the raw backend path/id text.
			if tc.wantCode == codes.NotFound && strings.Contains(got.Error(), "/ifs/") {
				t.Errorf("NotFound message %q leaks a backend path", got.Error())
			}
		})
	}
}

// TestResolveQuotaZoneModeProxy verifies ISSUE-005: on the resolved-true path in
// CSM Authorization proxy mode, resolveQuotaZoneMode returns the proxy-specific
// FailedPrecondition message (not the generic "requires OneFS 9.16" message),
// while the resolved-false path is unaffected (ER FR-7.1).
func TestResolveQuotaZoneModeProxy(t *testing.T) {
	s := &service{}

	// resolved-true + proxy -> proxy-specific message, regardless of APIVersion.
	proxyCfg := &IsilonClusterConfig{ClusterName: "cluster1", Endpoint: "localhost", MountEndpoint: "10.0.0.1", ZoneAwareQuota: boolPtr(true)}
	mode, err := s.resolveQuotaZoneMode(proxyCfg, 27)
	if err == nil {
		t.Fatalf("expected FailedPrecondition in proxy mode, got nil (mode=%v)", mode)
	}
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), authorizationProxyUnsupportedMsg) {
		t.Errorf("error %q does not contain %q", err.Error(), authorizationProxyUnsupportedMsg)
	}

	// resolved-false + proxy -> no error, legacy non-zone behavior (v27-zone-omitted here).
	falseCfg := &IsilonClusterConfig{ClusterName: "cluster1", Endpoint: "localhost", MountEndpoint: "10.0.0.1", ZoneAwareQuota: boolPtr(false)}
	if mode, err := s.resolveQuotaZoneMode(falseCfg, 27); err != nil {
		t.Errorf("resolved-false proxy should not error, got %v (mode=%v)", err, mode)
	}
}

// TestResolveQuotaZoneMode verifies the service-level resolver surfaces the
// version-gate FailedPrecondition for the true+<27 cell with cluster diagnostics,
// and returns the correct mode (nil error) for the other cells.
func TestResolveQuotaZoneMode(t *testing.T) {
	cases := []struct {
		name       string
		zoneAware  *bool
		apiVersion uint8
		wantMode   quotaMode
		wantErr    bool
	}{
		{name: "omitted + 27 -> zone omitted, no error", zoneAware: nil, apiVersion: 27, wantMode: quotaModeV27ZoneOmitted},
		{name: "false + 5 -> v1, no error", zoneAware: boolPtr(false), apiVersion: 5, wantMode: quotaModeV1NonZone},
		{name: "true + 27 -> zone, no error", zoneAware: boolPtr(true), apiVersion: 27, wantMode: quotaModeV27Zone},
		{name: "true + 3 -> unsupported error", zoneAware: boolPtr(true), apiVersion: 3, wantMode: quotaModeUnsupported, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &service{}
			cfg := &IsilonClusterConfig{ClusterName: "cluster1", ZoneAwareQuota: tc.zoneAware}
			mode, err := s.resolveQuotaZoneMode(cfg, tc.apiVersion)
			if mode != tc.wantMode {
				t.Errorf("mode = %v, want %v", mode, tc.wantMode)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if status.Code(err) != codes.FailedPrecondition {
					t.Errorf("code = %v, want FailedPrecondition", status.Code(err))
				}
				if !strings.Contains(err.Error(), "OneFS 9.16 or later") || !strings.Contains(err.Error(), "cluster1") {
					t.Errorf("error %q missing expected diagnostics", err.Error())
				}
			} else if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}
