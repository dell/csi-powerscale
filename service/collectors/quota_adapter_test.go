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
	"errors"
	"testing"
	"time"

	isi "github.com/dell/gopowerscale"
	"github.com/dell/gopowerscale/api"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	isimocks "github.com/dell/gopowerscale/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func newQuotaAdapterWithMock(mockAPI *isimocks.Client) *QuotaAdapter {
	client := &isi.Client{API: mockAPI}
	return NewQuotaAdapter(client, "/ifs/data/csi")
}

func TestNewQuotaAdapter(t *testing.T) {
	client := &isi.Client{}
	adapter := NewQuotaAdapter(client, "/ifs/data/csi")
	assert.NotNil(t, adapter)
}

func TestQuotaAdapter_SetRuntime(t *testing.T) {
	client := &isi.Client{}
	adapter := NewQuotaAdapter(client, "/ifs/data/csi")
	rt := NewMetricsRuntime("cluster1", RuntimeConfig{
		Timeout: time.Second, CacheTTL: time.Minute,
		RateLimit: 100, CBThreshold: 10, CBResetTimeout: time.Minute,
	})

	// Set runtime
	adapter.SetRuntime(rt)
	assert.NotNil(t, adapter.runtime)
}

func TestQuotaAdapter_populateZoneCache_Error(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))

	// Mock zone API call returning error
	mockAPI.On("Get", anyArgs...).Return(errors.New("zone API error")).Once()

	adapter := newQuotaAdapterWithMock(mockAPI)
	// This should handle zone API error gracefully
	_, err := adapter.GetAllQuotas(context.Background())
	assert.Error(t, err)
}

func TestQuotaAdapter_populateZoneCache_DuplicateZones(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))

	// Mock zone API call returning duplicate zones
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
					{Name: "System", Path: "/ifs"}, // Duplicate
				},
			}
		} else {
			// Quota API call
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{}}
		}
	}).Maybe()

	adapter := newQuotaAdapterWithMock(mockAPI)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.NotNil(t, quotas)
}

func TestQuotaAdapter_populateZoneCache_RuntimeCacheHit(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))

	// Mock zone API call - should be called twice (once for zone, once for quota per call)
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
				},
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{}}
		}
	}).Maybe()

	rt := NewMetricsRuntime("cluster1", RuntimeConfig{
		Timeout: time.Second, CacheTTL: time.Minute,
		RateLimit: 100, CBThreshold: 10, CBResetTimeout: time.Minute,
	})
	adapter := newQuotaAdapterWithMock(mockAPI)
	adapter.SetRuntime(rt)

	// First call - should hit API
	_, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)

	// Second call - should use cache
	_, err = adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
}

func TestQuotaAdapter_populateZoneCache_RuntimeCacheMiss(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))

	// Mock zone API call
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
				},
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{}}
		}
	})

	rt := NewMetricsRuntime("cluster1", RuntimeConfig{
		Timeout: time.Second, CacheTTL: time.Nanosecond, // Very short TTL
		RateLimit: 100, CBThreshold: 10, CBResetTimeout: time.Minute,
	})
	adapter := newQuotaAdapterWithMock(mockAPI)
	adapter.SetRuntime(rt)

	// First call
	_, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)

	// Wait for cache to expire
	time.Sleep(10 * time.Millisecond)

	// Second call - should work even if cache expired
	_, err = adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
}

func TestQuotaAdapter_GetAllQuotas_Success(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))

	// Mock zone API call
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		// Check if this is a zone API call or quota API call
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			// GetIsiZoneList calls client.Get(..., &zonesResp) where zonesResp is *GetIsiZonesResp
			pp := args.Get(5).(interface{})
			if zonesResp, ok := pp.(*apiv1.GetIsiZonesResp); ok {
				*zonesResp = apiv1.GetIsiZonesResp{
					Zones: []*apiv1.IsiZone{
						{
							Name: "System",
							Path: "/ifs",
						},
					},
				}
			}
		} else {
			// GetAllIsiQuota calls client.Get(..., &quotaResp) where quotaResp is *IsiQuotaListRespResume
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{
						ID:   "q1",
						Path: "/ifs/data/csi/vol1",
					},
				},
			}
		}
	}).Maybe()

	adapter := newQuotaAdapterWithMock(mockAPI)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 1)
	assert.Equal(t, "/ifs/data/csi/vol1", quotas[0].VolumeID)
}

func TestQuotaAdapter_GetAllQuotas_Error(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(errors.New("quota API error")).Maybe()

	adapter := newQuotaAdapterWithMock(mockAPI)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.Error(t, err)
	assert.Nil(t, quotas)
}

func TestQuotaAdapter_GetAllQuotas_Empty(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(interface{})
			if zonesResp, ok := pp.(*apiv1.GetIsiZonesResp); ok {
				*zonesResp = apiv1.GetIsiZonesResp{
					Zones: []*apiv1.IsiZone{
						{Name: "System", Path: "/ifs"},
					},
				}
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{}}
		}
	}).Maybe()

	adapter := newQuotaAdapterWithMock(mockAPI)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Empty(t, quotas)
}

func TestQuotaAdapter_GetAllQuotas_WithNilEntries(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(interface{})
			if zonesResp, ok := pp.(*apiv1.GetIsiZonesResp); ok {
				*zonesResp = apiv1.GetIsiZonesResp{
					Zones: []*apiv1.IsiZone{
						{Name: "System", Path: "/ifs"},
					},
				}
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q1", Path: "/ifs/data/csi/vol1"},
					nil,
					{ID: "q2", Path: "/ifs/data/csi/vol2"},
				},
			}
		}
	}).Maybe()

	adapter := newQuotaAdapterWithMock(mockAPI)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 2)
	assert.Equal(t, "/ifs/data/csi/vol1", quotas[0].VolumeID)
	assert.Equal(t, "/ifs/data/csi/vol2", quotas[1].VolumeID)
}

// Mock implementation of VolumeValidator for testing
type mockVolumeValidator struct {
	csiManagedPaths map[string]bool
	err             error
	refreshCacheErr error
}

func (m *mockVolumeValidator) IsDriverManaged(_ context.Context, path string) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	return m.csiManagedPaths[path], nil
}

func (m *mockVolumeValidator) RefreshCache(_ context.Context) error {
	return m.refreshCacheErr
}

func TestQuotaAdapter_GetAllQuotas_WithValidator_Success(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(interface{})
			if zonesResp, ok := pp.(*apiv1.GetIsiZonesResp); ok {
				*zonesResp = apiv1.GetIsiZonesResp{
					Zones: []*apiv1.IsiZone{
						{Name: "System", Path: "/ifs"},
					},
				}
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q1", Path: "/ifs/data/csi/vol1"},
					{ID: "q2", Path: "/ifs/data/csi/vol2"},
				},
			}
		}
	}).Maybe()

	client := &isi.Client{API: mockAPI}
	validator := &mockVolumeValidator{
		csiManagedPaths: map[string]bool{
			"/ifs/data/csi/vol1": true,
			"/ifs/data/csi/vol2": false,
		},
	}

	adapter := NewQuotaAdapterWithValidator(client, validator)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 1)
	assert.Equal(t, "/ifs/data/csi/vol1", quotas[0].VolumeID)
}

func TestQuotaAdapter_GetAllQuotas_WithValidator_ValidationError(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
		*pp = &apiv1.IsiQuotaListRespResume{
			Quotas: []*apiv1.IsiQuota{
				{ID: "q1", Path: "/ifs/data/csi/vol1"},
			},
		}
	}).Once()

	client := &isi.Client{API: mockAPI}
	validator := &mockVolumeValidator{
		err: errors.New("validation failed"),
	}

	adapter := NewQuotaAdapterWithValidator(client, validator)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 0)
}

// U-QUOTA-REFRESH-CACHE-ERROR: Test fetchAllQuotas with RefreshCache error
func TestQuotaAdapter_GetAllQuotas_WithValidator_RefreshCacheError(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(interface{})
			if zonesResp, ok := pp.(*apiv1.GetIsiZonesResp); ok {
				*zonesResp = apiv1.GetIsiZonesResp{
					Zones: []*apiv1.IsiZone{
						{Name: "System", Path: "/ifs"},
					},
				}
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q1", Path: "/ifs/data/csi/vol1"},
				},
			}
		}
	}).Maybe()

	client := &isi.Client{API: mockAPI}
	validator := &mockVolumeValidator{
		csiManagedPaths: map[string]bool{
			"/ifs/data/csi/vol1": true,
		},
		refreshCacheErr: errors.New("refresh cache failed"),
	}

	adapter := NewQuotaAdapterWithValidator(client, validator)
	// Should continue with path-based validation even if RefreshCache fails
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 1)
}

func TestQuotaAdapter_GetAllQuotas_FiltersNonDriverPaths(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		path := args.Get(1).(string)
		if path == "platform/1/zones" {
			pp := args.Get(5).(interface{})
			if zonesResp, ok := pp.(*apiv1.GetIsiZonesResp); ok {
				*zonesResp = apiv1.GetIsiZonesResp{
					Zones: []*apiv1.IsiZone{
						{Name: "System", Path: "/ifs"},
					},
				}
			}
		} else {
			pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q1", Path: "/ifs/data/csi/vol1"},
					{ID: "q2", Path: "/ifs/data/other/vol2"},
					{ID: "q3", Path: "/ifs/data/csi/vol3"},
				},
			}
		}
	}).Maybe()

	adapter := newQuotaAdapterWithMock(mockAPI)
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 2)
	assert.Equal(t, "/ifs/data/csi/vol1", quotas[0].VolumeID)
	assert.Equal(t, "/ifs/data/csi/vol3", quotas[1].VolumeID)
}

func testRuntime() *MetricsRuntime {
	return NewMetricsRuntime("cluster1", RuntimeConfig{
		Timeout: time.Second, CacheTTL: time.Minute,
		RateLimit: 100, CBThreshold: 10, CBResetTimeout: time.Minute,
	})
}

// WithRuntime constructor
func TestNewQuotaAdapterWithRuntime(t *testing.T) {
	rt := testRuntime()
	adapter := NewQuotaAdapterWithRuntime(&isi.Client{}, rt)
	assert.NotNil(t, adapter)
	assert.NotNil(t, adapter.runtime)
}

// WithRuntime: success path routes through runtime.Do and returns result.
func TestQuotaAdapterWithRuntime_GetAllQuotas_SuccessPath(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	// Mock both zone list and quota list calls - distinguish by checking the response type
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		// Check if this is a zone list call or quota list call by examining the response parameter type
		respPtr := args.Get(5)
		// Try to cast to zone response first
		if zonesResp, ok := respPtr.(**apiv1.GetIsiZonesResp); ok {
			*zonesResp = &apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{{Path: "/ifs", Name: "System"}},
			}
			return
		}
		// Otherwise, assume it's a quota response
		if quotaResp, ok := respPtr.(**apiv1.IsiQuotaListRespResume); ok {
			*quotaResp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{{ID: "q1", Path: "/ifs/data/vol1"}},
			}
			return
		}
	}).Times(2)

	adapter := NewQuotaAdapterWithRuntime(&isi.Client{API: mockAPI}, testRuntime())
	quotas, err := adapter.GetAllQuotas(context.Background())
	require.NoError(t, err)
	assert.Len(t, quotas, 1)
	assert.Equal(t, "/ifs/data/vol1", quotas[0].VolumeID)
}

// WithRuntime: on downstream failure with warm cache, stale result is returned and reporter fires.
func TestQuotaAdapterWithRuntime_GetAllQuotas_StaleOnCacheHit(t *testing.T) {
	staleCalled := false
	rt := NewMetricsRuntime("cluster1", RuntimeConfig{
		Timeout: time.Second, CacheTTL: time.Minute,
		RateLimit: 100, CBThreshold: 10, CBResetTimeout: time.Minute,
		StaleReporter: func(_ string, s bool) { staleCalled = s },
	})

	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	// First call succeeds — warms the cache (zone list + quota list)
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		respPtr := args.Get(5)
		if zonesResp, ok := respPtr.(**apiv1.GetIsiZonesResp); ok {
			*zonesResp = &apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{{Path: "/ifs", Name: "System"}},
			}
			return
		}
		if quotaResp, ok := respPtr.(**apiv1.IsiQuotaListRespResume); ok {
			*quotaResp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{{ID: "q1", Path: "/ifs/data/vol1"}},
			}
			return
		}
	}).Times(2)
	// Second call fails.
	mockAPI.On("Get", anyArgs...).Return(errors.New("api down")).Once()

	adapter := NewQuotaAdapterWithRuntime(&isi.Client{API: mockAPI}, rt)

	_, err := adapter.GetAllQuotas(context.Background())
	require.NoError(t, err)

	quotas, err := adapter.GetAllQuotas(context.Background())
	require.NoError(t, err, "cache hit must not return error")
	assert.Len(t, quotas, 1, "cached result must be returned")
	assert.True(t, staleCalled, "stale reporter must have been called")
}

// TestQuotaAdapter_populateZoneCache_PrunesStaleZones verifies ISSUE-004: the zone
// cache is rebuilt from the current zone-list response rather than merged, so a
// zone removed from OneFS no longer lingers. A stale zone would otherwise keep
// failing GetAllQuotasWithZone and, because any per-zone failure fails the whole
// collection, pin the cluster stale and suppress all quota metrics every cycle.
func TestQuotaAdapter_populateZoneCache_PrunesStaleZones(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))

	adapter := newQuotaAdapterWithMock(mockAPI)
	// Seed the cache with a zone that no longer exists on OneFS.
	adapter.zoneCache = map[string]string{"/ifs/stale-tenant": "stale-tenant", "/ifs": "System"}

	// Zone-list now returns only System (stale-tenant was deleted).
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(*apiv1.GetIsiZonesResp)
		*pp = apiv1.GetIsiZonesResp{
			Zones: []*apiv1.IsiZone{
				{Name: "System", Path: "/ifs"},
			},
		}
	}).Once()

	_, err := adapter.populateZoneCache(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, map[string]string{"/ifs": "System"}, adapter.zoneCache, "stale zone should be pruned from the cache")
	if _, present := adapter.zoneCache["/ifs/stale-tenant"]; present {
		t.Errorf("stale zone /ifs/stale-tenant was not pruned")
	}
}

// Test populateZoneCache with nil zones
func TestQuotaAdapter_populateZoneCache_NilZones(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(*apiv1.GetIsiZonesResp)
		*pp = apiv1.GetIsiZonesResp{Zones: nil}
	}).Once()

	adapter := newQuotaAdapterWithMock(mockAPI)
	_, err := adapter.populateZoneCache(context.Background())
	assert.NoError(t, err)
}

// Test getZoneFromPath with populated cache
func TestQuotaAdapter_getZoneFromPath_WithCache(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(*apiv1.GetIsiZonesResp)
		*pp = apiv1.GetIsiZonesResp{
			Zones: []*apiv1.IsiZone{
				{Name: "System", Path: "/ifs"},
			},
		}
	}).Once()

	adapter := newQuotaAdapterWithMock(mockAPI)
	zone := adapter.getZoneFromPath(context.Background(), "/ifs/data/csi/vol1")
	assert.Equal(t, "System", zone)
}

// Test getZoneFromPath with cache miss
func TestQuotaAdapter_getZoneFromPath_CacheMiss(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.On("APIVersion").Return(uint8(5))
	mockAPI.On("Get", anyArgs...).Return(errors.New("zone api error")).Once()

	adapter := newQuotaAdapterWithMock(mockAPI)
	zone := adapter.getZoneFromPath(context.Background(), "/ifs/data/csi/vol1")
	assert.Equal(t, "", zone)
}

// Test SetRuntime with adapter
func TestQuotaAdapter_SetRuntime_WithAdapter(t *testing.T) {
	mockAPI := &isimocks.Client{}
	adapter := newQuotaAdapterWithMock(mockAPI)

	rt := NewMetricsRuntime("cluster1", RuntimeConfig{
		Timeout: time.Second, CacheTTL: time.Minute,
		RateLimit: 100, CBThreshold: 10, CBResetTimeout: time.Minute,
	})

	adapter.SetRuntime(rt)
	assert.NotNil(t, adapter.runtime)
}

// Test v27 zone-aware quota collection path
func TestQuotaAdapter_GetAllQuotas_V27ZoneAware(t *testing.T) {
	mockAPI := &isimocks.Client{}
	// Override APIVersion to return v27 (newQuotaAdapterWithMock defaults to v1)
	mockAPI.ExpectedCalls = nil // Clear default mock
	mockAPI.On("APIVersion").Return(uint8(27))

	// Mock zone list call
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		reqPath := args.Get(1).(string)
		if reqPath == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
					{Name: "tenant-a", Path: "/ifs/tenant-a"},
				},
			}
		}
	}).Once()

	// Mock GetAllQuotasWithZone calls per zone
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		params := args.Get(3).(api.OrderedValues)
		zone := params.StringGet("zone")
		pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
		if zone == "System" {
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q1", Path: "/ifs/data/csi/vol1"},
				},
			}
		} else if zone == "tenant-a" {
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q2", Path: "/ifs/tenant-a/vol2"},
				},
			}
		}
	}).Times(2)

	client := &isi.Client{API: mockAPI}
	// Use empty isiPath to accept all quotas (validator accepts all paths when isiPath is empty)
	adapter := NewQuotaAdapter(client, "")
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 2)
}

// TestQuotaAdapter_GetAllQuotas_V27SharedBasePath verifies the access_zone label fix:
// when several access zones share a base path (here System and analytics both at "/ifs"),
// every zone is still queried (the path-keyed cache would collapse them to one) and each
// quota is labelled with the zone whose response returned it, not a path-derived guess.
func TestQuotaAdapter_GetAllQuotas_V27SharedBasePath(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.ExpectedCalls = nil
	mockAPI.On("APIVersion").Return(uint8(27))

	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		if args.Get(1).(string) == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
					{Name: "analytics", Path: "/ifs"}, // same base path as System
				},
			}
		}
	}).Once()

	// A quota-aware deployment: each zone's endpoint returns only its own quota.
	queriedZones := map[string]bool{}
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		params := args.Get(3).(api.OrderedValues)
		zone := params.StringGet("zone")
		queriedZones[zone] = true
		pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
		switch zone {
		case "System":
			*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{{ID: "qS", Path: "/ifs/data/csi/volS"}}}
		case "analytics":
			*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{{ID: "qA", Path: "/ifs/data/csi/volA"}}}
		default:
			*pp = &apiv1.IsiQuotaListRespResume{}
		}
	}).Times(2)

	adapter := NewQuotaAdapter(&isi.Client{API: mockAPI}, "")
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.True(t, queriedZones["System"], "System zone must be queried even though analytics shares its path")
	assert.True(t, queriedZones["analytics"], "analytics zone must be queried")

	byID := map[string]string{}
	for _, q := range quotas {
		byID[q.VolumeID] = q.AccessZone
	}
	assert.Equal(t, "System", byID["/ifs/data/csi/volS"], "quota returned by System must be labelled System")
	assert.Equal(t, "analytics", byID["/ifs/data/csi/volA"], "quota returned by analytics must be labelled analytics")
}

// TestQuotaAdapter_GetAllQuotas_V27SharedPathDedup verifies that when a non-quota-aware
// OneFS returns the same quota for every zone query (zones sharing "/ifs"), the quota is
// reported once and labelled with the first zone that returned it, and all zones are still
// queried so no quota is dropped.
func TestQuotaAdapter_GetAllQuotas_V27SharedPathDedup(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.ExpectedCalls = nil
	mockAPI.On("APIVersion").Return(uint8(27))

	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		if args.Get(1).(string) == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
					{Name: "analytics", Path: "/ifs"},
				},
			}
		}
	}).Once()

	// Every zone query returns the same quota (non-quota-aware OneFS behaviour).
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
		*pp = &apiv1.IsiQuotaListRespResume{Quotas: []*apiv1.IsiQuota{{ID: "qX", Path: "/ifs/data/csi/volX"}}}
	}).Times(2)

	adapter := NewQuotaAdapter(&isi.Client{API: mockAPI}, "")
	quotas, err := adapter.GetAllQuotas(context.Background())
	assert.NoError(t, err)
	assert.Len(t, quotas, 1, "the same quota returned by two zones must be reported once")
	assert.Equal(t, "System", quotas[0].AccessZone, "first zone that returned the quota is the label")
}

// TestQuotaAdapter_GetAllQuotas_V27AllZonesFail verifies ISSUE-003: when every
// per-zone GetAllQuotasWithZone call fails the adapter returns a non-nil error so
// MetricsRuntime propagates it and sets the stale gauge (ER FR-12 / AC-008).
func TestQuotaAdapter_GetAllQuotas_V27AllZonesFail(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.ExpectedCalls = nil
	mockAPI.On("APIVersion").Return(uint8(27))

	// Return one zone from the zone-list call.
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		reqPath := args.Get(1).(string)
		if reqPath == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
				},
			}
		}
	}).Once()

	// Every per-zone quota fetch fails.
	mockAPI.On("Get", anyArgs...).Return(errors.New("quota API unavailable"))

	client := &isi.Client{API: mockAPI}
	adapter := NewQuotaAdapter(client, "")
	_, err := adapter.GetAllQuotas(context.Background())
	assert.Error(t, err, "expected error when all per-zone quota fetches fail")
	assert.Contains(t, err.Error(), "quota fetch failed for zone(s)")
}

// TestQuotaAdapter_GetAllQuotas_V27PartialZonesFail verifies that a partial zone
// failure (some but not all zones fail) also returns an error so MetricsRuntime
// propagates it and sets the stale gauge (ER FR-12 / AC-008). Previously only
// total failure triggered an error; partial failure silently under-reported
// capacity utilization for the failed zone without triggering staleness.
func TestQuotaAdapter_GetAllQuotas_V27PartialZonesFail(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.ExpectedCalls = nil
	mockAPI.On("APIVersion").Return(uint8(27))

	// Zone list returns two zones.
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(*apiv1.GetIsiZonesResp)
		*pp = apiv1.GetIsiZonesResp{
			Zones: []*apiv1.IsiZone{
				{Name: "System", Path: "/ifs"},
				{Name: "tenant-a", Path: "/ifs/tenant-a"},
			},
		}
	}).Once()

	// First per-zone quota call (whichever zone iterates first) returns a quota.
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		pp := args.Get(5).(**apiv1.IsiQuotaListRespResume)
		*pp = &apiv1.IsiQuotaListRespResume{
			Quotas: []*apiv1.IsiQuota{{ID: "q1", Path: "/ifs/data/csi/vol1"}},
		}
	}).Once()

	// Second per-zone quota call fails — simulates partial zone outage.
	mockAPI.On("Get", anyArgs...).Return(errors.New("zone unavailable"))

	client := &isi.Client{API: mockAPI}
	adapter := NewQuotaAdapter(client, "")
	_, err := adapter.GetAllQuotas(context.Background())
	assert.Error(t, err, "expected error when any per-zone quota fetch fails")
	assert.Contains(t, err.Error(), "quota fetch failed for zone(s)")
}

// TestQuotaAdapter_GetAllQuotas_V27DuplicateIDs verifies Q-1: quotas returned by
// multiple zone responses with the same ID are deduplicated so each quota is
// emitted only once (guards against potential double-counting across zones).
func TestQuotaAdapter_GetAllQuotas_V27DuplicateIDs(t *testing.T) {
	mockAPI := &isimocks.Client{}
	mockAPI.ExpectedCalls = nil
	mockAPI.On("APIVersion").Return(uint8(27))

	// Two zones share the same quota ID "q-dup".
	mockAPI.On("Get", anyArgs...).Return(nil).Run(func(args mock.Arguments) {
		reqPath := args.Get(1).(string)
		if reqPath == "platform/1/zones" {
			pp := args.Get(5).(*apiv1.GetIsiZonesResp)
			*pp = apiv1.GetIsiZonesResp{
				Zones: []*apiv1.IsiZone{
					{Name: "System", Path: "/ifs"},
					{Name: "tenant-a", Path: "/ifs/tenant-a"},
				},
			}
			return
		}
		// Both zone quota fetches return the same quota ID.
		if pp, ok := args.Get(5).(**apiv1.IsiQuotaListRespResume); ok {
			*pp = &apiv1.IsiQuotaListRespResume{
				Quotas: []*apiv1.IsiQuota{
					{ID: "q-dup", Path: "/ifs/data/csi/vol1"},
				},
			}
		}
	}).Times(3)

	client := &isi.Client{API: mockAPI}
	adapter := NewQuotaAdapter(client, "")
	quotas, err := adapter.GetAllQuotas(context.Background())
	require.NoError(t, err)
	assert.Len(t, quotas, 1, "duplicate quota ID should appear only once")
}

// TestQuotaAdapter_GetAllQuotas_NilClient verifies ISSUE-005: a nil client or API
// interface returns an error instead of panicking (consistent with oneFSAPIVersion()
// nil guard in zone_quota.go and access_control_adapter.go).
func TestQuotaAdapter_GetAllQuotas_NilClient(t *testing.T) {
	adapter := &QuotaAdapter{
		client:    nil,
		validator: NewHybridVolumeValidator("/ifs/data/csi"),
		zoneCache: make(map[string]string),
	}
	_, err := adapter.GetAllQuotas(context.Background())
	assert.Error(t, err, "expected error for nil client")
	assert.Contains(t, err.Error(), "nil")
}

// TestQuotaAdapter_GetAllQuotas_NilAPI verifies ISSUE-005: a client with a nil API
// interface returns an error instead of panicking.
func TestQuotaAdapter_GetAllQuotas_NilAPI(t *testing.T) {
	adapter := &QuotaAdapter{
		client:    &isi.Client{API: nil},
		validator: NewHybridVolumeValidator("/ifs/data/csi"),
		zoneCache: make(map[string]string),
	}
	_, err := adapter.GetAllQuotas(context.Background())
	assert.Error(t, err, "expected error for nil API")
	assert.Contains(t, err.Error(), "nil")
}
