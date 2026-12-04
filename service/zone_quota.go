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
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"

	"github.com/dell/csmlog"
	isiApi "github.com/dell/gopowerscale/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// oneFSZoneAwareQuotaAPIVersion is the minimum PAPI platform version (OneFS 9.16)
// that supports zone-scoped quota operations via /platform/27/quota/quotas.
const oneFSZoneAwareQuotaAPIVersion uint8 = 27

// quotaMode is the resolved quota-call strategy produced by applying the
// (resolved zoneAwareQuota x APIVersion) matrix (ER FR-7.1).
type quotaMode int

const (
	// quotaModeV1NonZone: resolved false, APIVersion < 27 -> existing v1 non-zone
	// quota methods, no ?zone= (Case 1).
	quotaModeV1NonZone quotaMode = iota
	// quotaModeV27ZoneOmitted: resolved false, APIVersion >= 27 -> v27 ...WithZone
	// methods invoked with an empty zone so the SDK omits ?zone= (Case 3).
	quotaModeV27ZoneOmitted
	// quotaModeV27Zone: resolved true, APIVersion >= 27 -> v27 ...WithZone methods
	// with ?zone=<zone> (Case 4).
	quotaModeV27Zone
	// quotaModeUnsupported: resolved true, APIVersion < 27 -> reject with
	// codes.FailedPrecondition before any SDK call (Case 2).
	quotaModeUnsupported
)

// String renders the mode for structured logging/diagnostics.
func (m quotaMode) String() string {
	switch m {
	case quotaModeV1NonZone:
		return "v1-non-zone"
	case quotaModeV27ZoneOmitted:
		return "v27-zone-omitted"
	case quotaModeV27Zone:
		return "v27-zone"
	case quotaModeUnsupported:
		return "unsupported"
	default:
		return "unknown"
	}
}

// usesV27 reports whether the mode targets the v27 zone-aware quota endpoint
// (whether or not a zone is actually passed on the wire).
func (m quotaMode) usesV27() bool {
	return m == quotaModeV27ZoneOmitted || m == quotaModeV27Zone
}

// usesZone reports whether the mode passes a non-empty zone (?zone=<zone>) on the
// wire. Only the resolved-true + OneFS >= 9.16 cell does.
func (m quotaMode) usesZone() bool {
	return m == quotaModeV27Zone
}

// resolveQuotaMode applies the 4-cell (resolved zoneAwareQuota x APIVersion) matrix.
func resolveQuotaMode(zoneAware bool, apiVersion uint8) quotaMode {
	if zoneAware {
		if apiVersion >= oneFSZoneAwareQuotaAPIVersion {
			return quotaModeV27Zone
		}
		return quotaModeUnsupported
	}
	if apiVersion >= oneFSZoneAwareQuotaAPIVersion {
		return quotaModeV27ZoneOmitted
	}
	return quotaModeV1NonZone
}

// isZoneAwareQuotaEnabled resolves the per-cluster zoneAwareQuota opt-in: a non-nil
// field returns its value, an omitted (nil) field resolves to false. There is no
// environment-variable or config-loading fallback (ER FR-2).
func (s IsilonClusterConfig) isZoneAwareQuotaEnabled() bool {
	if s.ZoneAwareQuota == nil {
		return false
	}
	return *s.ZoneAwareQuota
}

// oneFSAPIVersion returns the PAPI platform version cached by gopowerscale at
// client construction (GET /platform/latest). It is nil-safe so callers can
// resolve a mode even when the isiService/client is not initialised (returns 0,
// which drives the pre-9.16 path).
func (svc *isiService) oneFSAPIVersion() uint8 {
	if svc == nil || svc.client == nil || svc.client.API == nil {
		return 0
	}
	return svc.client.API.APIVersion()
}

// authorizationProxyUnsupportedMsg is the ER FR-7.1-mandated failure message for
// the zone-scoped (resolved-true) path under CSM Authorization proxy mode. The
// PAPI version is indeterminate through the proxy (APIVersion() reports 2 because
// gopowerscale skips /platform/latest), so the driver fails fast with this
// proxy-specific message rather than the generic "requires OneFS 9.16 or later"
// (which would be misleading when the backing array is actually 9.16+) and never
// silently downgrades to non-zone behaviour.
const authorizationProxyUnsupportedMsg = "zone-scoped quota is not supported in CSM Authorization proxy mode"

// isAuthorizationProxyMode reports whether the cluster is reached through the CSM
// Authorization sidecar proxy. CSM Authorization injects a localhost endpoint and
// preserves the real array endpoint in MountEndpoint; this is the same signal the
// rest of the driver uses to detect proxy mode (e.g. controller.go azServiceIP and
// replication.go management-address rewrites). In proxy mode gopowerscale skips the
// /platform/latest probe, so APIVersion() is not a reliable OneFS-version signal.
func (s IsilonClusterConfig) isAuthorizationProxyMode() bool {
	return strings.Contains(s.Endpoint, "localhost") || strings.Contains(s.EndpointURL, "localhost")
}

// resolveQuotaZoneMode resolves the quota-call mode for a cluster by combining the
// resolved per-cluster zoneAwareQuota flag with the detected PAPI version. For the
// unsupported true + <27 cell it returns a codes.FailedPrecondition error carrying
// the cluster name and version for diagnostics and makes no SDK call (ER FR-7.1).
// On the resolved-true path under CSM Authorization proxy mode it returns the
// proxy-specific FailedPrecondition message instead, because the PAPI version is
// indeterminate through the proxy (ER FR-7.1, FR-10).
func (s *service) resolveQuotaZoneMode(isiConfig *IsilonClusterConfig, apiVersion uint8) (quotaMode, error) {
	if isiConfig.isZoneAwareQuotaEnabled() && isiConfig.isAuthorizationProxyMode() {
		return quotaModeUnsupported, status.Error(codes.FailedPrecondition, authorizationProxyUnsupportedMsg)
	}
	mode := resolveQuotaMode(isiConfig.isZoneAwareQuotaEnabled(), apiVersion)
	if mode == quotaModeUnsupported {
		return mode, status.Errorf(codes.FailedPrecondition,
			"zone-scoped quota requires OneFS 9.16 or later; cluster '%s' reports PAPI version %d (< 27)",
			isiConfig.ClusterName, apiVersion)
	}
	return mode, nil
}

// wireZone returns the zone to pass to a ...WithZone SDK method for the resolved
// mode: the resolved access zone on the zone-scoped path (quotaModeV27Zone), or ""
// otherwise so the SDK omits ?zone= (the deliberate Case 3 zone-omitted call, and
// a no-op for v1). Callers must have already run validateResolvedZone, so on the
// zone-scoped path the access zone is guaranteed non-empty here.
func wireZone(mode quotaMode, accessZone string) string {
	if mode.usesZone() {
		return accessZone
	}
	return ""
}

// rescaleThreshold proportionally rescales a soft/advisory quota threshold to a
// new hard limit, preserving the ratio with multiply-before-divide (ER FR-4.1):
// (threshold * requiredBytes) / hardBytes. The previous integer-division form
// threshold * (requiredBytes / hardBytes) collapsed to a stale value because the
// requiredBytes/hardBytes division truncates to an integer. The multiply is done
// with math/big so realistic byte-scale operands (e.g. 80Gi * 150Gi ~ 1.4e22,
// which exceeds int64) do not overflow; the final quotient is back within int64.
// A zero hard limit (no proportional base) rescales to 0.
func rescaleThreshold(threshold, requiredBytes, hardBytes int64) int64 {
	if hardBytes == 0 {
		return 0
	}
	product := new(big.Int).Mul(big.NewInt(threshold), big.NewInt(requiredBytes))
	product.Div(product, big.NewInt(hardBytes))
	return product.Int64()
}

// replicationQuotaClusterState captures a single cluster's inputs to the
// dual-cluster replication quota-zone decision (ER FR-6.1): its resolved
// zoneAwareQuota opt-in, its detected PAPI version, whether it is reached through
// the CSM Authorization proxy, and its name for diagnostics.
type replicationQuotaClusterState struct {
	aware  bool
	apiVer uint8
	proxy  bool
	name   string
}

// resolveReplicationQuotaZone decides whether CreateRemoteVolume's quota
// operations use the zone-aware variants (ER FR-6.1). Zone-scoped replication is
// active ONLY when BOTH the source and remote clusters opt in (zoneAwareQuota=
// true) AND both run OneFS >= 9.16. If either opted-in cluster is in CSM
// Authorization proxy mode it returns the proxy-specific FailedPrecondition; if
// either opted-in cluster is pre-9.16 it returns a codes.FailedPrecondition naming
// that cluster (no silent downgrade); if either resolves false, it returns false
// (all three calls use non-zone variants).
func resolveReplicationQuotaZone(src, remote replicationQuotaClusterState) (bool, error) {
	for _, c := range []replicationQuotaClusterState{src, remote} {
		if !c.aware {
			continue
		}
		if c.proxy {
			return false, status.Error(codes.FailedPrecondition, authorizationProxyUnsupportedMsg)
		}
		if c.apiVer < oneFSZoneAwareQuotaAPIVersion {
			return false, status.Errorf(codes.FailedPrecondition,
				"zone-scoped quota requires OneFS 9.16 or later; cluster '%s' reports PAPI version %d (< 27)", c.name, c.apiVer)
		}
	}
	return src.aware && remote.aware, nil
}

// logReplicationQuotaMode emits the ER FR-6.1 debug record for the replication quota
// decision. When zone-scoped mode is off it names the cluster(s) whose zoneAwareQuota
// flag disabled it, so support can tell "remote cluster flag" from "source cluster flag".
func logReplicationQuotaMode(ctx context.Context, src, remote replicationQuotaClusterState, zoneAware bool) {
	fields := csmlog.Fields{
		"zoneScopedMode":       zoneAware,
		"sourceCluster":        src.name,
		"sourceZoneAwareQuota": src.aware,
		"remoteCluster":        remote.name,
		"remoteZoneAwareQuota": remote.aware,
	}
	if zoneAware {
		csmlog.WithContext(ctx).WithFields(fields).Debug("replication quota using zone-scoped mode")
		return
	}
	var off []string
	if !src.aware {
		off = append(off, fmt.Sprintf("source cluster '%s'", src.name))
	}
	if !remote.aware {
		off = append(off, fmt.Sprintf("remote cluster '%s'", remote.name))
	}
	fields["reason"] = "zoneAwareQuota is false on " + strings.Join(off, " and ")
	csmlog.WithContext(ctx).WithFields(fields).Debug("replication quota using non-zone mode")
}

// isQuotaNotFoundErr reports whether err is a "quota does not exist" error from
// either the v1 or the v27 gopowerscale quota lookup. The two SDK code paths use
// different, format-incompatible messages:
//
//	v1  (GetQuotaWithPath / GetQuotaByID):            "Quota not found: <path>"
//	v27 (GetQuotaWithPathAndZone / ...ByIDWithZone):  quota not found for path "<path>" in zone "<zone>"
//
// The legacy replication check strings.Contains(err, "not found:") only matched
// the v1 form, so on the zone-aware replication path a missing remote quota was
// misclassified as codes.Internal instead of triggering quota creation, breaking
// first-time zone-aware replication (ER FR-6.1). This helper recognises both forms
// so not-found is classified independently of the SDK message layout.
func isQuotaNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found:") || strings.Contains(msg, "not found for")
}

// isZoneQuotaCapabilityErr reports whether err is an OneFS "the quota feature is
// not usable in this access zone" rejection, as opposed to a genuine not-found or a
// transient failure. Two forms are recognised:
//
//	"Quota operations are not enabled for this access zone" — the zone has
//	    quota_zone_aware=false (an administrator setting the driver does not manage).
//	"Cannot change access zones ..."                        — a non-System identity
//	    cannot pivot into another zone.
//
// These are deployment preconditions the driver surfaces verbatim (no System-zone
// fallback), mirroring the zone-scoped snapshot ER's backend-authoritative boundary.
func isZoneQuotaCapabilityErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not enabled for this access zone") ||
		strings.Contains(msg, "cannot change access zones")
}

// isRemoteAccessZoneNotFoundErr identifies the OneFS response for a zone name
// that is absent on the remote array. This is a deployment precondition, not a
// missing volume or quota, so replication must not expose it as NotFound.
func isRemoteAccessZoneNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "access zone") && strings.Contains(msg, "not found")
}

// classifyQuotaError maps a quota lookup/mutation backend error to the gRPC status
// code mandated by ER FR-9.1, NFR-2 and Req-SEC-I-3. It keeps the four conditions
// the quota lifecycle must distinguish separate, and never falls back to System:
//
//	cross-zone / genuinely-absent quota  -> codes.NotFound (no other-zone disclosure)
//	zone lacks quota capability / switch -> codes.FailedPrecondition (admin precondition)
//	identity not authorized for the zone -> codes.FailedPrecondition
//	transient / unreachable PAPI         -> codes.Internal (CSI sidecar retries)
//
// operation is a short verb phrase (e.g. "volume expansion") and accessZone is the
// target volume's zone; both are included for support triage. The message never
// echoes quota IDs, paths, or sizes from another zone (Req-SEC-I-3).
func classifyQuotaError(err error, operation, accessZone string) error {
	if err == nil {
		return nil
	}
	if isRemoteAccessZoneNotFoundErr(err) {
		return status.Errorf(codes.FailedPrecondition,
			"remote array does not have access zone '%s' required for replication quota", accessZone)
	}
	// A wrong-zone lookup is answered by OneFS as 404/"not found", and the driver's
	// own "No quota set on the volume" path is likewise a not-found condition. Report
	// NotFound without revealing whether the quota exists in some other zone.
	if isQuotaNotFoundErr(err) || strings.Contains(strings.ToLower(err.Error()), "no quota set on the volume") {
		return status.Errorf(codes.NotFound,
			"quota not found for %s in access zone '%s'", operation, accessZone)
	}
	// Zone-capability / zone-switch rejection: an OneFS deployment precondition the
	// driver does not own (e.g. quota_zone_aware=false on a non-System zone). Surface
	// it as FailedPrecondition with the zone named and no System-zone fallback.
	if isZoneQuotaCapabilityErr(err) {
		return status.Errorf(codes.FailedPrecondition,
			"%s rejected for access zone '%s': %s; no System-zone fallback was attempted",
			operation, accessZone, err.Error())
	}
	var jsonErr *isiApi.JSONError
	if errors.As(err, &jsonErr) {
		switch {
		case jsonErr.StatusCode == http.StatusNotFound:
			return status.Errorf(codes.NotFound,
				"quota not found for %s in access zone '%s'", operation, accessZone)
		case jsonErr.StatusCode == http.StatusUnauthorized || jsonErr.StatusCode == http.StatusForbidden:
			return status.Errorf(codes.FailedPrecondition,
				"identity not authorized to manage quotas in zone '%s' for %s; no System-zone fallback was attempted",
				accessZone, operation)
		case jsonErr.StatusCode >= http.StatusInternalServerError:
			return status.Errorf(codes.Internal,
				"%s failed for access zone '%s': %s", operation, accessZone, err.Error())
		default:
			// Any other 4xx the driver cannot resolve on the caller's behalf: a
			// precondition the request must satisfy, still without System fallback.
			return status.Errorf(codes.FailedPrecondition,
				"%s rejected for access zone '%s': %s; no System-zone fallback was attempted",
				operation, accessZone, err.Error())
		}
	}
	// Non-JSON transport/connectivity failure (timeout, reset, context deadline):
	// a transient PAPI failure. Internal so the CSI sidecar retries with backoff
	// (ER FR-9.1 PAPI-failure cell, NFR-2) rather than treating it as not-found.
	return status.Errorf(codes.Internal,
		"%s failed for access zone '%s': %v", operation, accessZone, err)
}

// validateResolvedZone enforces the Case 4-empty guard: on the zone-scoped path
// (quotaModeV27Zone) a missing/empty/unresolved target zone is rejected with
// codes.FailedPrecondition before any SDK call, so the driver never passes an empty
// zone to a ...WithZone method (which would silently degrade to non-zone behavior).
// All other modes — including the deliberate zone-omitted Case 3 — pass through.
func validateResolvedZone(mode quotaMode, zone string) error {
	if mode == quotaModeV27Zone && strings.TrimSpace(zone) == "" {
		return status.Error(codes.FailedPrecondition, "cannot determine access zone for volume")
	}
	return nil
}

// Quota lifecycle event names (ER FR-9.2).
const (
	quotaEventCreated            = "quota_created"
	quotaEventUpdated            = "quota_updated"
	quotaEventModified           = "quota_modified"
	quotaEventDeleted            = "quota_deleted"
	quotaEventCrossZoneRejected  = "cross_zone_quota_rejected"
	quotaEventOperationFailed    = "quota_operation_failed"
	quotaOperationCreate         = "create"
	quotaOperationUpdate         = "update"
	quotaOperationModify         = "modify"
	quotaOperationDelete         = "delete"
	quotaOutcomeSuccess          = "success"
	quotaOutcomeFailure          = "failure"
	quotaZoneUndisclosed         = "undisclosed"
	quotaReasonNotFoundInZone    = "quota_not_found_in_target_zone"
	quotaOneFSVersionZoneCapable = "9.16+"
	quotaOneFSVersionLegacy      = "<9.16"
)

// oneFSVersionLabel reports the OneFS generation from the cluster's PAPI version cached at
// client construction (no extra array request). The quota mode alone is not a reliable
// signal: replication uses the v1 non-zone mode on a 9.16+ cluster when only one side opts
// in (ER FR-6.1). An unknown version (0, no client) falls back to the floor implied by mode.
func oneFSVersionLabel(apiVersion uint8, mode quotaMode) string {
	if apiVersion >= oneFSZoneAwareQuotaAPIVersion || (apiVersion == 0 && mode.usesV27()) {
		return quotaOneFSVersionZoneCapable
	}
	return quotaOneFSVersionLegacy
}

func quotaLogFields(event, operation, targetZone string, mode quotaMode) csmlog.Fields {
	return csmlog.Fields{
		"event":      event,
		"operation":  operation,
		"targetZone": targetZone,
		"authZone":   papiAuthZone,
		"quotaMode":  mode.String(),
	}
}

// logQuotaZoneMode emits the debug zone-mode record (ER FR-9.2 "zone-scoped vs existing
// behavior"): whether the zone is passed on the wire, the target zone, and the cluster's
// OneFS generation.
func logQuotaZoneMode(ctx context.Context, operation, targetZone string, mode quotaMode, apiVersion uint8) {
	csmlog.WithContext(ctx).WithFields(csmlog.Fields{
		"operation":      operation,
		"zoneScopedMode": mode.usesZone(),
		"targetZone":     targetZone,
		"oneFSVersion":   oneFSVersionLabel(apiVersion, mode),
		"quotaMode":      mode.String(),
	}).Debug("quota operation zone mode")
}

// logQuotaSuccess emits the info-level structured event for a successful quota lifecycle
// operation (ER FR-9.2: event, targetZone, authZone, operation, outcome) after the debug
// zone-mode record.
func logQuotaSuccess(ctx context.Context, event, operation, targetZone string, mode quotaMode, apiVersion uint8) {
	logQuotaZoneMode(ctx, operation, targetZone, mode, apiVersion)
	fields := quotaLogFields(event, operation, targetZone, mode)
	fields["outcome"] = quotaOutcomeSuccess
	csmlog.WithContext(ctx).WithFields(fields).Info("quota operation succeeded")
}

// quotaOpError classifies a quota backend error (classifyQuotaError) and logs the matching
// structured event. A quota that is not found in the volume's own zone, in a zone-scoped
// mode, is the rejection mechanism for a quota that belongs to another zone (ER FR-4.3): it
// is logged as cross_zone_quota_rejected with the other zone left "undisclosed", because the
// driver neither can nor may query other zones (Req-SEC-I-3) and OneFS answers an absent
// quota and a foreign quota identically. Other failures are logged as quota_operation_failed.
func quotaOpError(ctx context.Context, err error, description, operation, accessZone string, mode quotaMode) error {
	out := classifyQuotaError(err, description, accessZone)
	if out == nil {
		return nil
	}
	code := status.Code(out)
	var fields csmlog.Fields
	switch {
	case code == codes.NotFound && mode.usesZone():
		fields = quotaLogFields(quotaEventCrossZoneRejected, operation, accessZone, mode)
		fields["quotaZone"] = quotaZoneUndisclosed
		fields["crossZoneRejection"] = true
		fields["reason"] = quotaReasonNotFoundInZone
	default:
		fields = quotaLogFields(quotaEventOperationFailed, operation, accessZone, mode)
		fields["reason"] = code.String()
	}
	fields["outcome"] = quotaOutcomeFailure
	entry := csmlog.WithContext(ctx).WithFields(fields)
	if code == codes.Internal {
		entry.Warn("quota operation failed")
	} else {
		entry.Info("quota operation rejected")
	}
	return out
}
