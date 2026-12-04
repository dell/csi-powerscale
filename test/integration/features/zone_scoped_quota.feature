# Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#      http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Zone-Scoped Quota Integration Tests (ER-K8S-BR71972-001)
#
# Access-zone aliases used in Gherkin steps are resolved at runtime by
# resolveZoneName / resolveZonePath in step_defs_test.go:
#
#   AZ1 → X_CSI_ISI_ACCESS_ZONE      (primary zone, e.g. "tenant-b")
#   AZ2 → X_CSI_QUOTA_ZONE_B         (secondary zone, e.g. "QTEST")
#   AZS → X_CSI_QUOTA_ZONE_SYSTEM    (backward-compat zone; falls back to AZ1)
#
# This makes the same feature file runnable under both:
#   - Tenant-credential runs: AZ1=tenant-b, AZ2=QTEST, AZS=tenant-b
#     (env_Quota_ZoneScoped_TenantRun.sh + config_tenant_run)
#   - Admin-credential runs:  AZ1=tenant-a, AZ2=tenant-b, AZS=System
#     (env_Quota_ZoneScoped.sh + config)
#
# The isilon-creds config must have zoneAwareQuota: true for the target cluster.
# Run via run.sh with RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true.

Feature: Zone-scoped quota management

  # ---------------------------------------------------------------------------
  # AC-001: Zone-scoped quota creation
  # Create a quota-enforced volume in AZ1; verify the quota is owned by AZ1.
  # An empty StorageClass AccessZone uses the configured cluster default.
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-001a — Create a quota-enforced volume in AZ1 and verify AZ1-owned quota
    Given a Isilon service
    And a basic volume request "zq-ac001-create" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac001-create"
    And there is an export "zq-ac001-create"
    And there is a quota in zone "AZ1" for volume "zq-ac001-create"
    When I call DeleteVolume
    Then there is not a directory "zq-ac001-create"
    And there is not an export "zq-ac001-create"
    And there is not a quota "zq-ac001-create"
    Then there are no errors

  @zone-scoped-quota
  Scenario: AC-001b — Empty AccessZone uses the configured cluster default
    Given a Isilon service
    And a basic volume request "zq-ac001-nozone" "8"
    And the access zone is cleared from the volume request
    When I call CreateVolume
    Then there is a directory "zq-ac001-nozone"
    And there is an export "zq-ac001-nozone"
    And there is a quota in zone "AZ1" for volume "zq-ac001-nozone"
    When I call DeleteVolume
    Then there is not a directory "zq-ac001-nozone"
    And there is not an export "zq-ac001-nozone"
    And there is not a quota "zq-ac001-nozone"
    Then there are no errors

  # ---------------------------------------------------------------------------
  # AC-002: Zone-scoped quota visibility
  # List quotas in AZ1; verify only AZ1 quotas are returned.
  # Verify that AZ2 quotas are not disclosed to AZ1.
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-002a — Listing quotas in AZ1 returns only AZ1 quotas
    Given a Isilon service
    And a basic volume request "zq-ac002-az1" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac002-az1"
    And there is a quota in zone "AZ1" for volume "zq-ac002-az1"
    When I list quotas for zone "AZ1"
    Then the quota list contains quota for "zq-ac002-az1"
    When I call DeleteVolume
    Then there is not an export "zq-ac002-az1"
    And there is not a quota "zq-ac002-az1"
    Then there are no errors

  @zone-scoped-quota
  Scenario: AC-002b — AZ2 quotas are not disclosed when listing AZ1 quotas
    Given a Isilon service
    And a basic volume request "zq-ac002-az2" "8"
    And the volume request access zone is "AZ2" with path "AZ2"
    When I call CreateVolume
    Then there is a directory "zq-ac002-az2"
    And there is a quota in zone "AZ2" for volume "zq-ac002-az2"
    When I list quotas for zone "AZ1"
    Then the quota list does not contain quota for "zq-ac002-az2"
    When I call DeleteVolume
    Then there is not an export "zq-ac002-az2"
    And there is not a quota "zq-ac002-az2"
    Then there are no errors

  # ---------------------------------------------------------------------------
  # AC-003: Cross-zone quota update/delete rejection
  # Expand an AZ1 quota from AZ1 (succeeds).
  # Attempt to expand the same quota from AZ2 context (rejected).
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-003a — Expanding a volume in its own zone succeeds
    Given a Isilon service
    And a basic volume request "zq-ac003-expand" "8"
    And the volume request quota thresholds are soft "80" advisory "60" grace "3600"
    When I call CreateVolume
    Then there is a directory "zq-ac003-expand"
    And there is a quota in zone "AZ1" for volume "zq-ac003-expand"
    And the quota thresholds in zone "AZ1" for volume "zq-ac003-expand" are soft 80 and advisory 60 percent of 8 GB
    When I expand the volume "zq-ac003-expand" to "16" GB in zone "AZ1"
    Then there are no errors
    And the quota thresholds in zone "AZ1" for volume "zq-ac003-expand" are soft 80 and advisory 60 percent of 16 GB
    When I call DeleteVolume
    Then there is not an export "zq-ac003-expand"
    And there is not a quota "zq-ac003-expand"
    Then there are no errors

  @zone-scoped-quota
  Scenario: AC-003b — Expanding a volume from a different zone is rejected
    Given a Isilon service
    And a basic volume request "zq-ac003-xzone" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac003-xzone"
    And there is a quota in zone "AZ1" for volume "zq-ac003-xzone"
    # Real ControllerExpandVolume RPC with the volume handle re-pointed at AZ2.  ER FR-4.1 /
    # Req-SEC-I-3 require NotFound when the identity can see the zone but the quota is not
    # in it; FR-5.2 requires FailedPrecondition when the identity is not authorised for
    # that zone (the case for a tenant credential).  Success or any other code fails.
    When I attempt to expand volume "zq-ac003-xzone" from zone "AZ2"
    Then the cross-zone request is rejected as NotFound or FailedPrecondition
    And the hard quota in zone "AZ1" for volume "zq-ac003-xzone" is 8589934592 bytes
    When I call DeleteVolume
    Then there is not an export "zq-ac003-xzone"
    And there is not a quota "zq-ac003-xzone"

  # ---------------------------------------------------------------------------
  # AC-004: Target volume zone alignment
  # Every lifecycle operation (create, expand, delete) uses the target volume's zone.
  # A mismatched zone on delete is rejected.
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-004a — All lifecycle operations resolve zone from volume metadata
    Given a Isilon service
    And a basic volume request "zq-ac004-lifecycle" "8"
    And the volume request quota thresholds are soft "80" advisory "60" grace "3600"
    When I call CreateVolume
    Then there is a directory "zq-ac004-lifecycle"
    And the volume zone context is "AZ1"
    And there is a quota in zone "AZ1" for volume "zq-ac004-lifecycle"
    When I expand the volume "zq-ac004-lifecycle" to "12" GB in zone "AZ1"
    Then there are no errors
    And the quota thresholds in zone "AZ1" for volume "zq-ac004-lifecycle" are soft 80 and advisory 60 percent of 12 GB
    When I call DeleteVolume
    Then there is not a directory "zq-ac004-lifecycle"
    And there is not an export "zq-ac004-lifecycle"
    And there is not a quota "zq-ac004-lifecycle"
    Then there are no errors

  @zone-scoped-quota @tenant-required
  Scenario: AC-004b — Mismatched-zone delete is rejected; original quota and export remain intact
    Given a Isilon service
    And a basic volume request "zq-ac004b-xzone" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac004b-xzone"
    And there is a quota in zone "AZ1" for volume "zq-ac004b-xzone"
    And there is an export "zq-ac004b-xzone"
    # Real DeleteVolume RPC with the volume handle re-pointed at AZ2 (see AC-003b for the
    # accepted codes); the quota, export and directory must be untouched afterwards.
    When I attempt to delete volume "zq-ac004b-xzone" from zone "AZ2"
    Then the cross-zone request is rejected as NotFound or FailedPrecondition
    And there is a quota in zone "AZ1" for volume "zq-ac004b-xzone"
    And there is an export "zq-ac004b-xzone"
    When I call DeleteVolume
    Then there is not a directory "zq-ac004b-xzone"
    And there is not an export "zq-ac004b-xzone"
    And there is not a quota "zq-ac004b-xzone"
    Then there are no errors

  # ---------------------------------------------------------------------------
  # AC-005: Replication quota zone preservation
  # Replication creates the remote quota in the remote volume zone.
  # Zone mismatch between source and remote is rejected.
  #
  # MANUAL: AC-005a and AC-005b call the real CreateRemoteVolume RPC.  The driver first
  # runs a SyncIQ policy sync for the source path, so they need a SyncIQ policy plus
  # SyncIQ privileges and a second array whose zone contains the same path.  Configure:
  #   X_CSI_REPL_REMOTE_CLUSTER  remote cluster name in the driver config
  #   X_CSI_REPL_REMOTE_ZONE     access zone on the remote array holding the source path
  # Without that environment the scenarios FAIL (they are not simulated).  They are
  # excluded from the default run by @manual.
  # Reference: REP-01 through REP-04 in zone-aware-quota-functional-test-cases.pdf
  # ---------------------------------------------------------------------------

  @zone-scoped-quota @manual
  Scenario: AC-005a — Replication creates the remote quota in the remote volume zone
    Given a Isilon service
    And a basic volume request "zq-ac005-repl-src" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac005-repl-src"
    And there is a quota in zone "AZ1" for volume "zq-ac005-repl-src"
    When I replicate the volume to the configured remote cluster and zone
    Then there are no errors
    And the remote volume is in the configured remote zone
    And the remote cluster has a quota in the remote zone for volume "zq-ac005-repl-src"
    When I delete the remote volume
    And I call DeleteVolume
    Then there are no errors

  @zone-scoped-quota @manual
  Scenario: AC-005b — Replication to a remote zone that does not exist is rejected
    Given a Isilon service
    And a basic volume request "zq-ac005-mismatch" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac005-mismatch"
    When I replicate the volume to the configured remote cluster with a non-existent remote zone
    Then the replication request is rejected with "FailedPrecondition"
    When I call DeleteVolume
    Then there is not an export "zq-ac005-mismatch"
    And there is not a quota "zq-ac005-mismatch"

  # ---------------------------------------------------------------------------
  # AC-006: Backward compatibility — System-zone-only deployment
  # Upgrade a System-zone-only deployment (zoneAwareQuota omitted/false).
  # Existing System-zone integration tests remain green.
  #
  # AC-006a uses zoneAwareQuota: true (the standard test-cluster setting) to
  # confirm that AZS-zone volumes still work when zone-aware mode is active.
  # With tenant credentials, AZS falls back to AZ1 (both zone-aware).
  #
  # AC-006b hot-reloads the driver config with zoneAwareQuota: false and
  # verifies the System-zone backward-compatibility lifecycle: create (directory,
  # export, quota with the requested hard limit), delete and cleanup.
  # Requires admin/root credentials and X_CSI_QUOTA_ZONE_SYSTEM=System.
  # Run with RUN_ZONE_SCOPED_QUOTA_ADMIN=true.
  # NOTE: an earlier "OneFS must reject a zone-omitted create inside a zone-aware
  # zone" probe was removed: neither the ER nor a run on this cluster supports it.
  #
  # AC-006c hot-reloads the driver config with zoneAwareQuota: false and verifies
  # the tenant lifecycle with tenant credentials: the volume is created, its quota
  # exists in the tenant zone with the requested hard limit, and delete cleans up.
  # The outcome is asserted (quota present and sized), not the wire shape of the
  # request (whether ?zone= is sent when the flag is false is covered by the
  # service unit tests, see TestResolveQuotaModeUsesZone).
  # Runs with tenant credentials in the default suite (no @admin-required).
  # The restoreOriginalClusterConfig step re-applies the original config so
  # subsequent scenarios are unaffected.
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-006a — System-zone deployment with zoneAwareQuota true is unchanged
    Given a Isilon service with System zone configuration
    And a basic volume request "zq-ac006a-compat" "8"
    And the volume request access zone is "AZS" with path "AZS"
    When I call CreateVolume
    Then there is a directory "zq-ac006a-compat"
    Then there is an export "zq-ac006a-compat"
    And there is a quota in zone "AZS" for volume "zq-ac006a-compat"
    And the hard quota in zone "AZS" for volume "zq-ac006a-compat" is 8589934592 bytes
    When I call DeleteVolume
    Then there is not a directory "zq-ac006a-compat"
    And there is not an export "zq-ac006a-compat"
    And there is not a quota "zq-ac006a-compat"
    Then there are no errors

  @zone-scoped-quota @admin-required
  Scenario: AC-006b — System-zone deployment with zoneAwareQuota omitted/false is backward-compatible
    Given a Isilon service with compatibility configuration
    # AZS resolves to X_CSI_QUOTA_ZONE_SYSTEM (System in an admin run).  The
    # System zone is not zone-aware, so the driver's System-scope quota API
    # call succeeds, verifying that pre-existing System-zone deployments
    # remain operational after the upgrade.
    And a basic volume request "zq-ac006b-compat" "8"
    And the volume request access zone is "AZS" with path "AZS"
    When I call CreateVolume
    Then there is a directory "zq-ac006b-compat"
    Then there is an export "zq-ac006b-compat"
    And there is a quota in zone "AZS" for volume "zq-ac006b-compat"
    And the hard quota in zone "AZS" for volume "zq-ac006b-compat" is 8589934592 bytes
    When I call DeleteVolume
    Then there is not a directory "zq-ac006b-compat"
    And there is not an export "zq-ac006b-compat"
    And there is not a quota "zq-ac006b-compat"
    Then there are no errors
    When the cluster configuration is restored
    Then there are no errors

  @zone-scoped-quota @tenant-required
  Scenario: AC-006c — Tenant-zone deployment with zoneAwareQuota false remains backward-compatible
    Given a Isilon service with compatibility configuration
    # With zoneAwareQuota: false the driver uses the zone-omitted (System-scope)
    # quota API (quotaMode: v27-zone-omitted).  Volume creation succeeds because
    # the cluster still accepts System-scope quota operations; volume deletion and
    # quota cleanup also succeed, confirming that tenant deployments without
    # zoneAwareQuota: true continue to work (backward-compatibility lifecycle).
    # AZ1 resolves to the primary tenant zone (e.g. tenant-b).
    And a basic volume request "zq-ac006c-compat" "8"
    And the volume request access zone is "AZ1" with path "AZ1"
    When I call CreateVolume
    Then there is a directory "zq-ac006c-compat"
    Then there is an export "zq-ac006c-compat"
    And there is a quota in zone "AZ1" for volume "zq-ac006c-compat"
    And the hard quota in zone "AZ1" for volume "zq-ac006c-compat" is 8589934592 bytes
    When I call DeleteVolume
    Then there is not a directory "zq-ac006c-compat"
    And there is not an export "zq-ac006c-compat"
    And there is not a quota "zq-ac006c-compat"
    Then there are no errors
    When the cluster configuration is restored
    Then there are no errors

  # ---------------------------------------------------------------------------
  # AC-007: Zone-scoped adoption
  # Adopt zone-scoped behavior on a cluster that previously used System-only quotas.
  # Verify no data movement and that pre-existing quota ownership is preserved.
  #
  # The scenario starts from a pre-adoption deployment (zoneAwareQuota: false via the
  # config hot-reload), creates a volume, records its quota ID, then switches the driver
  # to zoneAwareQuota: true through a second hot-reload (the real adoption step) and
  # checks that the quota keeps the same ID, nothing moved, and the volume can still be
  # expanded and deleted by the now zone-aware driver.
  # Under tenant credentials AZS resolves to the tenant zone; with admin credentials and
  # X_CSI_QUOTA_ZONE_SYSTEM=System it exercises a genuine System-zone brownfield volume.
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-007 — Existing volumes retain their quota identity after adoption
    Given a Isilon service with compatibility configuration
    And a basic volume request "zq-ac007-adopt" "8"
    And the volume request access zone is "AZS" with path "AZS"
    When I call CreateVolume
    Then there is a directory "zq-ac007-adopt"
    And there is an export "zq-ac007-adopt"
    And there is a quota in zone "AZS" for volume "zq-ac007-adopt"
    And the quota ID of volume "zq-ac007-adopt" in zone "AZS" is recorded
    When zone-scoped quota is enabled on the cluster
    Then the quota of volume "zq-ac007-adopt" in zone "AZS" has the recorded ID
    And the hard quota in zone "AZS" for volume "zq-ac007-adopt" is 8589934592 bytes
    And no data movement occurred for volume "zq-ac007-adopt"
    And there is an export "zq-ac007-adopt"
    When I expand the volume "zq-ac007-adopt" to "16" GB in zone "AZS"
    Then there are no errors
    And the quota of volume "zq-ac007-adopt" in zone "AZS" has the recorded ID
    And the hard quota in zone "AZS" for volume "zq-ac007-adopt" is 17179869184 bytes
    When I call DeleteVolume
    Then there is not a directory "zq-ac007-adopt"
    And there is not an export "zq-ac007-adopt"
    And there is not a quota "zq-ac007-adopt"
    Then there are no errors

  # ---------------------------------------------------------------------------
  # AC-008: Prometheus metrics via the production pipeline
  #
  # The driver is started with X_CSI_METRICS_ENABLED=true (set in env_Quota_ZoneScoped.sh)
  # so the CollectorManager and QuotaCollector goroutine are live during the test run.
  # X_CSI_METRICS_PORT defaults to :9009 and X_CSI_METRICS_COLLECTION_INTERVAL to 5s.
  #
  # AC-008a scrapes the real /metrics HTTP endpoint after a full collection cycle and
  # asserts that quota labels for AZ1 are present while AZ2 is absent.
  #
  # AC-008b/AC-008c exercise the staleness gauge (ER FR-8.1) through a private
  # pipeline built from the production MetricsRuntime and csm-metrics-common server
  # (port X_CSI_AC008_RUNTIME_PORT, default :19009), driven by real OneFS calls.
  # The driver's own :9009 gauge is shared by ALL collectors per cluster; under
  # tenant credentials the node-pool and NFS collectors fail every cycle on missing
  # privileges and keep setting it to 1, so that gauge cannot prove quota freshness.
  #
  # Note: AC-008 requires X_CSI_METRICS_ENABLED=true and X_CSI_METRICS_PORT set.
  # For tenant-credential runs, ISI_PRIV_AUTH_ZONES is also needed for zone-cache
  # initialization (zone-cache failures cause collection errors that make AC-008a
  # and AC-008c fail).  Grant ISI_PRIV_AUTH_ZONES to the tenant user or run AC-008
  # with admin credentials to exercise the full metrics pipeline.
  # ---------------------------------------------------------------------------

  @zone-scoped-quota
  Scenario: AC-008a — Metrics expose only quotas in the configured access zone (real Prometheus pipeline)
    # The driver is run without a Kubernetes client (no kubeconfig is provided to the
    # test process), so QuotaAdapter uses path-based driver-managed filtering and the
    # test-created volume IS a driver-managed quota that must appear in the scrape.
    # This gives AC-008a a real POSITIVE assertion (the AZ1 quota series is
    # present with the authoritative access_zone label) so the cross-zone-absence
    # check for AZ2 is no longer vacuous: the suite proves the real collector
    # exports the AZ1 quota through the production Prometheus pipeline AND that
    # AZ2 quotas do not leak into the AZ1 view.
    Given a Isilon service
    And a basic volume request "zq-ac008-metrics" "8"
    When I call CreateVolume
    Then there is a directory "zq-ac008-metrics"
    And there is a quota in zone "AZ1" for volume "zq-ac008-metrics"
    When I wait for the metrics collection cycle
    And I scrape the metrics endpoint
    Then the metrics collector is active for cluster "cluster1"
    And the metrics contain a quota entry for zone "AZ1" and volume "zq-ac008-metrics"
    And the metrics do not contain a quota entry for zone "AZ2"
    Then there are no errors
    When I call DeleteVolume
    Then there is not an export "zq-ac008-metrics"
    And there is not a quota "zq-ac008-metrics"
    Then there are no errors

  @zone-scoped-quota
  Scenario: AC-008b — Quota metrics staleness gauge is 0 when collection succeeds (real Prometheus pipeline)
    # ER FR-8.1: a successful Collect() leaves dell_powerscale_metrics_stale at 0.
    # Uses the private MetricsRuntime pipeline (see AC-008 header) because the driver's
    # shared :9009 gauge is also written by the node-pool/NFS collectors, which fail
    # on missing privileges under tenant credentials and would mask quota freshness.
    Given a Isilon service
    When the metrics runtime records a successful quota collection for cluster "cluster1"
    And I scrape the runtime staleness endpoint
    Then the scraped staleness gauge for cluster "cluster1" is 0
    Then there are no errors

  @zone-scoped-quota
  Scenario: AC-008c — Staleness gauge is driven by the real MetricsRuntime pipeline on failure and recovery
    # ER FR-8.1.  A real zone-scoped quota listing against OneFS is run through a real
    # collectors.MetricsRuntime whose StaleReporter feeds a real csm-metrics-common
    # metrics server.  The failure is a genuine PAPI error (non-existent access zone),
    # the recovery a genuine successful listing; the gauge is scraped over HTTP.
    # Nothing is simulated with a local variable.
    Given a Isilon service
    When the metrics runtime records a failed quota collection for cluster "cluster1"
    And I scrape the runtime staleness endpoint
    Then the scraped staleness gauge for cluster "cluster1" is 1
    When the metrics runtime records a successful quota collection for cluster "cluster1"
    And I scrape the runtime staleness endpoint
    Then the scraped staleness gauge for cluster "cluster1" is 0
    Then there are no errors
