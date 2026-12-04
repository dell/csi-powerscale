#!/bin/sh
# Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#      http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License

# Environment setup for zone-scoped quota integration tests run with tenant
# (non-System) customer credentials (ER-K8S-BR71972-001).
#
# Zone A (AZ1): <zone-a-name> on endpoint <zone-a-endpoint> (<zone-a-username>)
# Zone B (AZ2): <zone-b-name>   on endpoint <zone-b-endpoint> (<zone-b-username>)
# System zone (AZS): falls back to AZ1 (<zone-a-name>) since no System access
#
# Usage:
#   1. Copy this file to env_Quota_ZoneScoped_TenantRun.sh (untracked) and replace every <placeholder>.
#   2. Copy config_tenant_run.example to config_tenant_run (untracked) and fill in the credentials.
#   3. Run the credential-neutral scenarios plus the tenant-only scenarios (AC-004b, AC-006c):
#
#   ZONE_SCOPED_QUOTA_ENV_SCRIPT=./env_Quota_ZoneScoped_TenantRun.sh \
#   RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true \
#   RUN_ZONE_SCOPED_QUOTA_TENANT=true \
#   ./run.sh
#
# RUN_ZONE_SCOPED_QUOTA_INTEGRATION alone excludes the @tenant-required scenarios.

# Primary cluster endpoint — <zone-a-name>
export X_CSI_CLUSTER_NAME="cluster1"
export X_CSI_ISI_ENDPOINT="<zone-a-endpoint>"
export X_CSI_ISI_PORT="8080"
export X_CSI_ISI_QUOTA_ENABLED="true"

# Node identity
export X_CSI_NODE_IP=$(hostname -I | head -1 | awk ' { print $1; } ')
NODEFQDN=$(hostname -f)
NODENAME=$(hostname)
SEPARATOR="=#=#="
NODEID=$NODENAME$SEPARATOR$NODEFQDN$SEPARATOR$X_CSI_NODE_IP
export X_CSI_NODE_NAME=$NODEID

# Driver settings
export X_CSI_ISI_SKIP_CERTIFICATE_VALIDATION="true"
export X_CSI_ISI_AUTOPROBE="true"
export X_CSI_ISI_NO_PROBE_ON_START="false"
export X_CSI_MODE=""
export X_CSI_ISI_AUTH_TYPE="0"   # IsiAuthTypeBasic (required for tenant users)

# This direct CSI/gRPC suite has no Kubernetes PV objects.  Prevent an
# inherited kubeconfig from enabling HybridVolumeValidator's PV check, which
# would classify test-created quotas as unmanaged and hide them from metrics.
unset KUBECONFIG

# Config file — contains both cluster1 (<zone-a-name>) and cluster2 (<zone-b-name>).
# Create config_tenant_run from config_tenant_run.example and fill in passwords.
# Unconditionally override any previous config path set by earlier env scripts
# (e.g. env_Quota_Enabled.sh sets X_CSI_ISI_CONFIG_PATH=.../config which must
# not persist into the tenant-credential quota run).
export X_CSI_ISI_CONFIG_PATH=$(pwd)/config_tenant_run

# Primary access zone (AZ1): <zone-a-name>
export X_CSI_ISI_ACCESS_ZONE="<zone-a-name>"
export X_CSI_ISI_AZ_SERVICE_IP="<zone-a-endpoint>"
export X_CSI_ISI_PATH="/ifs/data/tenants/<zone-a-name>/csi"

# Secondary zone (AZ2): <zone-b-name> on its own cluster entry
export X_CSI_QUOTA_ZONE_B="<zone-b-name>"
export X_CSI_QUOTA_ZONE_B_PATH="/ifs/data/<zone-b-base>"
export X_CSI_QUOTA_ZONE_B_AZ_SERVICE_IP="<zone-b-endpoint>"
export X_CSI_QUOTA_ZONE_B_CLUSTER="cluster2"

# System/backward-compat zone (AZS): falls back to AZ1 for tenant-only runs.
# For admin runs where System zone is accessible, override with:
#   export X_CSI_QUOTA_ZONE_SYSTEM=System
#   export X_CSI_QUOTA_ZONE_SYSTEM_PATH=/ifs/data/csi
export X_CSI_QUOTA_ZONE_SYSTEM="${X_CSI_QUOTA_ZONE_SYSTEM:-<zone-a-name>}"
export X_CSI_QUOTA_ZONE_SYSTEM_PATH="${X_CSI_QUOTA_ZONE_SYSTEM_PATH:-/ifs/data/tenants/<zone-a-name>/csi}"

# Opt-in flags
export RUN_ZONE_SCOPED_QUOTA_INTEGRATION="${RUN_ZONE_SCOPED_QUOTA_INTEGRATION:-false}"
export RUN_ZONE_SCOPED_QUOTA_MANUAL="${RUN_ZONE_SCOPED_QUOTA_MANUAL:-false}"

# Prometheus metrics (AC-008)
# Note: AC-008 requires ISI_PRIV_AUTH_ZONES for zone-cache initialization.
# Without it the zone cache fails to initialize and AC-008a/c will fail.
# Grant ISI_PRIV_AUTH_ZONES to the tenant users or disable metrics for a
# quota-lifecycle-only run:
#   export X_CSI_METRICS_ENABLED=false
export X_CSI_METRICS_ENABLED="${X_CSI_METRICS_ENABLED:-true}"
export X_CSI_METRICS_PORT="${X_CSI_METRICS_PORT:-9009}"
export X_CSI_METRICS_COLLECTION_INTERVAL="${X_CSI_METRICS_COLLECTION_INTERVAL:-5s}"

# Variables for using tests
export CSI_ENDPOINT=$(pwd)/unix_sock
