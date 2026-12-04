#!/bin/sh
# Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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

# Environment setup for zone-scoped quota integration tests (ER-K8S-BR71972-001).
#
# Requires a real OneFS 9.16 cluster configured with three access zones:
#   - System zone:    root path /ifs
#   - Tenant-a zone:  root path /ifs/tenant-a          (single-level non-System)
#   - Tenant-b zone:  root path /ifs/data/tenants/tenant-b  (multi-level non-System)
#
# The CSI PowerScale driver must be deployed with zoneAwareQuota: true for the
# target cluster entry in the isilon-creds secret.
#
# Set RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true to enable execution of these tests in run.sh.

# Primary cluster endpoint (replace with your OneFS 9.16 endpoint)
export X_CSI_CLUSTER_NAME="cluster1"
export X_CSI_ISI_ENDPOINT="${X_CSI_ISI_ENDPOINT:-<onefs-9.16-endpoint>}"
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

# Config file path — the isilon-creds config must have zoneAwareQuota: true for cluster1
export X_CSI_ISI_CONFIG_PATH="${X_CSI_ISI_CONFIG_PATH:-$(pwd)/config}"

# Primary access zone for zone-scoped quota tests (Tenant-a: single-level non-System)
export X_CSI_ISI_ACCESS_ZONE="${X_CSI_ISI_ACCESS_ZONE:-tenant-a}"
export X_CSI_ISI_AZ_SERVICE_IP="${X_CSI_ISI_AZ_SERVICE_IP:-<tenant-a-smartconnect-ip>}"
export X_CSI_ISI_PATH="${X_CSI_ISI_PATH:-/ifs/tenant-a/csi}"

# Secondary zone for cross-zone isolation assertions (Tenant-b: multi-level non-System)
export X_CSI_QUOTA_ZONE_B="${X_CSI_QUOTA_ZONE_B:-tenant-b}"
export X_CSI_QUOTA_ZONE_B_PATH="${X_CSI_QUOTA_ZONE_B_PATH:-/ifs/data/tenants/tenant-b/csi}"
export X_CSI_QUOTA_ZONE_B_AZ_SERVICE_IP="${X_CSI_QUOTA_ZONE_B_AZ_SERVICE_IP:-<tenant-b-smartconnect-ip>}"
# Optional: name of the cluster2 entry in isilon-creds for the Zone B endpoint.
# When set, Zone B PAPI verification steps (thereIsAQuotaInZoneForVolume, etc.)
# authenticate as the Zone B cluster rather than the default cluster.
export X_CSI_QUOTA_ZONE_B_CLUSTER="${X_CSI_QUOTA_ZONE_B_CLUSTER:-}"

# System zone (backward-compatibility and upgrade scenarios)
export X_CSI_QUOTA_ZONE_SYSTEM="${X_CSI_QUOTA_ZONE_SYSTEM:-System}"
export X_CSI_QUOTA_ZONE_SYSTEM_PATH="${X_CSI_QUOTA_ZONE_SYSTEM_PATH:-/ifs/data/csi}"

# Opt-in flag: set to "true" to execute zone-scoped quota scenarios in run.sh.
# A caller-supplied value is preserved; the default is "false".
export RUN_ZONE_SCOPED_QUOTA_INTEGRATION="${RUN_ZONE_SCOPED_QUOTA_INTEGRATION:-false}"

# Opt-in flag: set to "true" to execute @manual qualification scenarios (AC-005a/b, AC-007).
# These require a live two-cluster SyncIQ environment (Environment D) and must be gated
# separately from the automated suite.  Default is "false".
export RUN_ZONE_SCOPED_QUOTA_MANUAL="${RUN_ZONE_SCOPED_QUOTA_MANUAL:-false}"

# ---------------------------------------------------------------------------
# Prometheus metrics server — required for AC-008 real-pipeline scenarios.
#
# X_CSI_METRICS_ENABLED  — set to "true" to start the Prometheus HTTP server
#                           when the driver launches inside the test process.
# X_CSI_METRICS_PORT     — port for the metrics HTTP listener (no TLS in
#                           integration tests).  Use a free port; :9009 is the
#                           default chosen here to avoid conflicts with the CSI
#                           gRPC socket.
# X_CSI_METRICS_COLLECTION_INTERVAL — collection cadence passed to the
#                           CollectorManager.  Set short (5s) for integration
#                           tests so AC-008 scenarios do not need a 30-second
#                           wait.  Caller-supplied values are preserved.
# ---------------------------------------------------------------------------
export X_CSI_METRICS_ENABLED="${X_CSI_METRICS_ENABLED:-true}"
export X_CSI_METRICS_PORT="${X_CSI_METRICS_PORT:-9009}"
export X_CSI_METRICS_COLLECTION_INTERVAL="${X_CSI_METRICS_COLLECTION_INTERVAL:-5s}"

# Variables for using tests
export CSI_ENDPOINT=$(pwd)/unix_sock
