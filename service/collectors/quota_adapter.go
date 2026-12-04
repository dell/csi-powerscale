/*
 Copyright © 2025-2026 Dell Inc. or its subsidiaries. All Rights Reserved.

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

package collectors

import (
	"context"
	"fmt"
	"strings"

	"github.com/dell/csmlog"
	gopowerscale "github.com/dell/gopowerscale"
)

// populateZoneCache fetches all access zones from PowerScale, populates the zone
// path->name cache (used by getZoneFromPath), and returns the distinct zone names in
// OneFS list order. The returned name list is the authoritative set of zones to query:
// unlike the path-keyed cache it does not collapse zones that share a base path (e.g.
// several zones rooted at "/ifs"), which would otherwise drop every zone but one from
// the per-zone quota collection.
func (a *QuotaAdapter) populateZoneCache(ctx context.Context) ([]string, error) {
	zones, err := a.client.GetIsiZoneList(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get zone list: %w", err)
	}

	// Rebuild the cache from the current zone-list response instead of merging into
	// the existing map, so a zone removed from OneFS no longer lingers in the cache.
	// Because any per-zone quota failure now fails the whole collection (ER FR-8 /
	// AC-008), a stale/deleted zone would otherwise keep failing GetAllQuotasWithZone
	// on every cycle, pinning the cluster stale and suppressing all quota metrics
	// until a process restart.
	refreshed := make(map[string]string, len(zones.Zones))
	names := make([]string, 0, len(zones.Zones))
	seen := make(map[string]struct{}, len(zones.Zones))
	for _, zone := range zones.Zones {
		if zone != nil {
			refreshed[zone.Path] = zone.Name
			if _, dup := seen[zone.Name]; !dup {
				seen[zone.Name] = struct{}{}
				names = append(names, zone.Name)
			}
		}
	}
	a.zoneCache = refreshed
	return names, nil
}

// getZoneFromPath determines the access zone for a volume path by matching against zone paths.
func (a *QuotaAdapter) getZoneFromPath(ctx context.Context, path string) string {
	// Populate cache if empty
	if len(a.zoneCache) == 0 {
		if _, err := a.populateZoneCache(ctx); err != nil {
			// Return empty string if zone API fails
			return ""
		}
	}

	// Find the longest matching zone path
	var matchedZone string
	var longestMatch string
	for zonePath, zoneName := range a.zoneCache {
		if strings.HasPrefix(path, zonePath) && len(zonePath) > len(longestMatch) {
			longestMatch = zonePath
			matchedZone = zoneName
		}
	}

	if matchedZone != "" {
		return matchedZone
	}

	// Return empty string if no match found
	return ""
}

// QuotaAdapter implements QuotaClient using a gopowerscale Client.
type QuotaAdapter struct {
	client    *gopowerscale.Client
	validator VolumeValidator
	zoneCache map[string]string // zone path -> zone name cache
	runtime   *MetricsRuntime
}

// NewQuotaAdapter creates a QuotaAdapter wrapping the provided gopowerscale client.
// Deprecated: Use NewQuotaAdapterWithPath instead to explicitly specify the isiPath.
func NewQuotaAdapter(client *gopowerscale.Client, isiPath string) *QuotaAdapter {
	return NewQuotaAdapterWithPath(client, isiPath)
}

// NewQuotaAdapterWithPath creates a QuotaAdapter with path-based filtering for driver-managed volumes.
func NewQuotaAdapterWithPath(client *gopowerscale.Client, isiPath string) *QuotaAdapter {
	return &QuotaAdapter{
		client:    client,
		validator: NewHybridVolumeValidator(isiPath),
		zoneCache: make(map[string]string),
	}
}

// NewQuotaAdapterWithValidator creates a QuotaAdapter with a custom volume validator.
func NewQuotaAdapterWithValidator(client *gopowerscale.Client, validator VolumeValidator) *QuotaAdapter {
	return &QuotaAdapter{
		client:    client,
		validator: validator,
		zoneCache: make(map[string]string),
	}
}

// NewQuotaAdapterWithRuntime creates a QuotaAdapter that routes collection calls
// through the provided MetricsRuntime for timeout, rate limiting, circuit
// breaking, and caching.
func NewQuotaAdapterWithRuntime(client *gopowerscale.Client, rt *MetricsRuntime) *QuotaAdapter {
	return &QuotaAdapter{
		client:    client,
		validator: NewHybridVolumeValidator(""),
		zoneCache: make(map[string]string),
		runtime:   rt,
	}
}

// SetRuntime sets the MetricsRuntime on the adapter for timeout, rate limiting,
// circuit breaking, and caching.
func (a *QuotaAdapter) SetRuntime(rt *MetricsRuntime) {
	a.runtime = rt
}

// GetAllQuotas fetches all directory quotas from OneFS and maps them to QuotaInfo.
// Uses hybrid validation: fast path-based filtering with optional Kubernetes validation.
func (a *QuotaAdapter) GetAllQuotas(ctx context.Context) ([]QuotaInfo, error) {
	if a.runtime == nil {
		return a.fetchAllQuotas(ctx)
	}
	v, err := a.runtime.Do(ctx, "quotas", "all_quotas", func(callCtx context.Context) (any, error) {
		return a.fetchAllQuotas(callCtx)
	})
	if err != nil {
		return nil, err
	}
	result, _ := v.([]QuotaInfo)
	return result, nil
}

func (a *QuotaAdapter) fetchAllQuotas(ctx context.Context) ([]QuotaInfo, error) {
	// Refresh validator cache upfront (fetches all K8s PVs at once)
	if err := a.validator.RefreshCache(ctx); err != nil {
		// Log error but continue with path-based validation only
		csmlog.WithContext(ctx).Warnf("QuotaAdapter: RefreshCache failed, will use path-based validation: %v", err)
	}

	// Guard against a nil client or API interface to prevent a panic, consistent
	// with oneFSAPIVersion() in zone_quota.go and access_control_adapter.go.
	if a.client == nil || a.client.API == nil {
		return nil, fmt.Errorf("QuotaAdapter: client or API interface is nil")
	}
	apiVersion := int(a.client.API.APIVersion())
	csmlog.WithContext(ctx).Debugf("QuotaAdapter: OneFS API version %d", apiVersion)

	var allQuotas gopowerscale.QuotaList
	// quotaSourceZone records the access zone whose GetAllQuotasWithZone response returned
	// each quota (keyed by quota ID). That zone is the authoritative access_zone label: the
	// quota was retrieved through that zone's endpoint. Deriving the zone from the path
	// instead (getZoneFromPath) is wrong when zones share a base path, because the
	// path->name cache keeps only one of them. Empty on the <27 non-zone path.
	quotaSourceZone := make(map[string]string)
	// On OneFS >=27, use zone-aware quota collection per zone (flag-independent)
	if apiVersion >= 27 {
		// Populate the zone cache and get the distinct zone names to query. The name list
		// (not the path-keyed cache) is iterated so zones sharing a base path are all
		// queried rather than collapsed to one.
		zoneNames, err := a.populateZoneCache(ctx)
		if err != nil {
			return nil, fmt.Errorf("QuotaAdapter: failed to populate zone cache: %w", err)
		}

		// Fetch quotas per zone using v27 zone-aware API.
		// Track failed zones and return an error for ANY zone failure (not just total
		// failure) so MetricsRuntime propagates the error and sets the stale gauge even
		// when only some zones are unavailable (ER FR-12 / AC-008). A partial quota list
		// silently under-reports capacity utilization for the failed zone(s) without
		// triggering the staleness alert, which violates the spec requirement.
		//
		// A quota ID already attributed to an earlier zone is skipped, which both
		// deduplicates (a non-quota-aware OneFS returns every quota for any zone query,
		// ER FR-8.2) and keeps the first-returning zone as the label.
		var failedZones []string
		for _, zoneName := range zoneNames {
			zoneQuotaList, err := a.client.GetAllQuotasWithZone(ctx, zoneName)
			if err != nil {
				csmlog.WithContext(ctx).Warnf("QuotaAdapter: failed to get quotas for zone %s: %v", zoneName, err)
				failedZones = append(failedZones, zoneName)
				continue
			}
			csmlog.WithContext(ctx).Debugf("QuotaAdapter: fetched %d quotas from zone %s", len(zoneQuotaList), zoneName)
			for _, q := range zoneQuotaList {
				if q == nil {
					continue
				}
				if _, dup := quotaSourceZone[q.ID]; dup {
					csmlog.WithContext(ctx).Debugf("QuotaAdapter: quota ID %s already attributed to zone %s, skipping duplicate from zone %s", q.ID, quotaSourceZone[q.ID], zoneName)
					continue
				}
				quotaSourceZone[q.ID] = zoneName
				allQuotas = append(allQuotas, q)
			}
		}
		if len(failedZones) > 0 {
			return nil, fmt.Errorf("QuotaAdapter: quota fetch failed for zone(s) %v (%d of %d zone(s) successful)",
				failedZones, len(zoneNames)-len(failedZones), len(zoneNames))
		}
	} else {
		// OneFS <27: use legacy non-zone API
		quotaList, err := a.client.GetAllQuotas(ctx)
		if err != nil {
			return nil, fmt.Errorf("QuotaAdapter: failed to get quotas: %w", err)
		}
		allQuotas = quotaList
		csmlog.WithContext(ctx).Debugf("QuotaAdapter: fetched %d quotas from PowerScale (non-zone)", len(allQuotas))
	}

	result := make([]QuotaInfo, 0, len(allQuotas))
	for _, q := range allQuotas {
		if q == nil {
			continue
		}

		// Use hybrid validator: path-based filtering + optional K8s validation
		isManaged, _ := a.validator.IsDriverManaged(ctx, q.Path)
		if !isManaged {
			csmlog.WithContext(ctx).Debugf("QuotaAdapter: quota path %s is not driver-managed, skipping", q.Path)
			continue
		}
		csmlog.WithContext(ctx).Debugf("QuotaAdapter: quota path %s is driver-managed, including in results", q.Path)

		// Prefer the zone whose v27 response returned this quota (authoritative, and
		// correct when zones share a base path). Fall back to path matching for the
		// <27 non-zone collection path, where no source zone was recorded.
		accessZone := quotaSourceZone[q.ID]
		if accessZone == "" {
			accessZone = a.getZoneFromPath(ctx, q.Path)
		}

		result = append(result, QuotaInfo{
			VolumeID:     q.Path,
			AccessZone:   accessZone,
			UsedBytes:    q.Usage.Physical,
			HardBytes:    q.Thresholds.Hard,
			HardExceeded: q.Thresholds.HardExceeded,
		})
	}
	return result, nil
}
