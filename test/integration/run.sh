#!/bin/sh
# Copyright © 2019-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#      http://www.apache.org/licenses/LICENSE-2.0
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License

# This will run coverage analysis using the integration testing.
# The env.sh must point to a valid Isilon deployment

function runTest() {
    rm -f unix_sock
    source ${1}
    go test -v -coverprofile=c.linux.out -timeout 30m -coverpkg=../../service *test.go -args ${2} "${3}"
    wait
}

echo "Quota is enabled"
runTest ./env_Quota_Enabled.sh ./features/main_integration.feature "v1.0"
mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_QuotaEnabled.xml

echo "Quota is not enabled"
runTest ./env_Quota_notEnabled.sh ./features/integration.feature "v1.0"
mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_QuotaNotEnabled.xml

echo "test accessModes with nodeIP1"
runTest ./env_nodeIP1.sh ./features/mock_different_nodeIPs.feature "first_run"
mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_AccessModeIP1.xml

echo "test accessModes with nodeIP2"
runTest ./env_nodeIP2.sh ./features/mock_different_nodeIPs.feature "second_run"
mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_AccessModesIP2.xml

echo "Custom Topology is enabled"
runTest ./env_Custom_Topology_Enabled.sh ./features/integration.feature "v1.0"
mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_CustomTopology.xml

echo "mTLS basic integration tests"
runTest ./env_mtls.sh ./features/mtls_basic.feature "@mtls-basic"
mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_mTLS.xml

# Zone-scoped snapshot integration tests are opt-in and run only when enabled.
zoneScopedEnvScript="${ZONE_SCOPED_ENV_SCRIPT:-./env_nodeIP1.sh}"
if [ -f "${zoneScopedEnvScript}" ]; then
    source "${zoneScopedEnvScript}"
fi

echo "Zone-scoped snapshot integration tests"
if [ "${RUN_ZONE_SCOPED_INTEGRATION}" = "true" ]; then
    runTest "${zoneScopedEnvScript}" ./features/zone_aware_snapshot.feature "@zone-scoped"
    mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_ZoneScoped.xml
else
    echo "Skipping zone-scoped snapshot integration (set RUN_ZONE_SCOPED_INTEGRATION=true to enable)"
fi

# Zone-scoped quota integration tests (ER-K8S-BR71972-001) are opt-in and require
# a real OneFS 9.16 cluster with three access zones and zoneAwareQuota: true in the
# isilon-creds secret. Enable by setting RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true in
# env_Quota_ZoneScoped.sh (or any custom script specified by ZONE_SCOPED_QUOTA_ENV_SCRIPT).
zoneScopedQuotaEnvScript="${ZONE_SCOPED_QUOTA_ENV_SCRIPT:-./env_Quota_ZoneScoped.sh}"
if [ -f "${zoneScopedQuotaEnvScript}" ]; then
    source "${zoneScopedQuotaEnvScript}"
fi

echo "Zone-scoped quota integration tests"
if [ "${RUN_ZONE_SCOPED_QUOTA_INTEGRATION}" = "true" ]; then
    # @manual scenarios (AC-005a/b) and @tenant-required scenarios (AC-004b/AC-006c)
    # are excluded from the default credential-neutral run.
    # because they require a live two-cluster SyncIQ environment (Environment D).
    # AC-004b and AC-006c are run separately with tenant/managed-service credentials.
    # AC-007 is automated through the test config hot-reload path.
    #
    # @admin-required scenarios (AC-006b) are excluded from the default automated run
    # because they require System-zone administrative credentials and a non-zone-aware
    # zone (System) to be accessible from the test endpoint.  They cannot pass when
    # running with tenant-only credentials (tenant-b/QTEST) where all zones are
    # zone-aware.  Set RUN_ZONE_SCOPED_QUOTA_ADMIN=true to run them separately.
    #
    # NOTE: godog v0.16 uses the old Behat tag filter syntax:
    #   &&  = AND     ~tag = NOT tag     ,  = OR
    # Cucumber Tag Expressions keywords (and/not/or) are not supported in this version.
    runTest "${zoneScopedQuotaEnvScript}" ./features/zone_scoped_quota.feature "@zone-scoped-quota&&~@manual&&~@admin-required&&~@tenant-required"
    mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_ZoneScopedQuota.xml
else
    echo "Skipping zone-scoped quota integration (set RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true to enable)"
fi

echo "Zone-scoped quota tenant-credential scenarios (AC-004b/AC-006c)"
if [ "${RUN_ZONE_SCOPED_QUOTA_TENANT}" = "true" ]; then
    # These scenarios exercise tenant/managed-service authorization semantics and
    # must not be run with System/root credentials.
    runTest "${zoneScopedQuotaEnvScript}" ./features/zone_scoped_quota.feature "@zone-scoped-quota&&@tenant-required"
    mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_ZoneScopedQuotaTenant.xml
else
    echo "Skipping zone-scoped quota tenant scenarios (set RUN_ZONE_SCOPED_QUOTA_TENANT=true to enable)"
fi

echo "Zone-scoped quota manual qualification scenarios (AC-005a/b replication)"
if [ "${RUN_ZONE_SCOPED_QUOTA_MANUAL}" = "true" ]; then
    # These scenarios require Environment D: a live two-cluster SyncIQ setup with
    # real CreateRemoteVolume gRPC and SyncIQ policy/privilege configuration.
    runTest "${zoneScopedQuotaEnvScript}" ./features/zone_scoped_quota.feature "@zone-scoped-quota&&@manual"
    mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_ZoneScopedQuotaManual.xml
else
    echo "Skipping zone-scoped quota manual qualification (set RUN_ZONE_SCOPED_QUOTA_MANUAL=true to enable)"
fi

echo "Zone-scoped quota admin-credential scenarios (AC-006b System-zone compat)"
if [ "${RUN_ZONE_SCOPED_QUOTA_ADMIN}" = "true" ]; then
    # AC-006b requires System-zone administrative credentials and a cluster endpoint
    # that serves a non-zone-aware access zone (System).  It cannot pass with
    # tenant-only credentials (tenant-b/QTEST) where all zones are zone-aware.
    # Configure env_Quota_ZoneScoped.sh with admin credentials before enabling.
    runTest "${zoneScopedQuotaEnvScript}" ./features/zone_scoped_quota.feature "@zone-scoped-quota&&@admin-required"
    mv ./Powerscale_integration_test_results.xml Powerscale_integration_test_results_ZoneScopedQuotaAdmin.xml
else
    echo "Skipping zone-scoped quota admin scenarios (set RUN_ZONE_SCOPED_QUOTA_ADMIN=true to enable)"
fi
