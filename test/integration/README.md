# Integration test for CSI PowerScale driver

This test is run on a Kubernetes node, this will make real calls to the
PowerScale.

## Environment Scripts

There are five scripts to set environment variables:

| Script | Purpose |
|--------|---------|
| `env_Quota_Enabled.sh` | Quota-enabled array testing |
| `env_Quota_notEnabled.sh` | Quota-disabled array testing |
| `env_nodeIP1.sh` | Mock different node IPs for NodeStageVolume with different accessModes |
| `env_nodeIP2.sh` | Mock different node IPs for NodeStageVolume with different accessModes |
| `env_Quota_ZoneScoped.sh` | Opt-in zone-scoped quota scenarios (ER-K8S-BR71972-001) requiring a real OneFS 9.16 three-zone cluster |

## Feature Files

| Feature File | Purpose |
|--------------|---------|
| `main_integration.feature` | Most integration scenarios |
| `mock_different_nodeIPs.feature` | Multi-node access mode testing |
| `mtls_basic.feature` | Basic mTLS transport security testing (ER-K8S-BR99506-001-powerscale-mtls-nfs-transport) |
| `zone_aware_snapshot.feature` | Opt-in zone-scoped snapshot scenarios requiring a compatible OneFS/access-zone environment |
| `zone_scoped_quota.feature` | Opt-in zone-scoped quota scenarios (ER-K8S-BR71972-001) covering all eight BR v6 ACs on a real OneFS 9.16 three-zone cluster |

## Configuration

There is a config file to set secrets details, either this file can be updated or the path for the same can be updated in all the environment files, under the variable name 'X_CSI_ISI_CONFIG_PATH'

Zone-scoped snapshot integration uses `env_nodeIP1.sh` by default, where
`RUN_ZONE_SCOPED_INTEGRATION` defaults to `false`. To enable it, configure the
script with the compatible endpoint, access zone, zone-contained path, and
`X_CSI_ISI_CONFIG_PATH`, and set `RUN_ZONE_SCOPED_INTEGRATION="true"`.

## Running Tests

To launch the integration test, just run `make integration-test` from csi-powerscale root directory. Whichever environment script, feature file and tag needed can be specified in this script.

Zone-scoped snapshot integration is skipped by default. Enable it by setting
`RUN_ZONE_SCOPED_INTEGRATION=true` in `env_nodeIP1.sh` (or any custom environment
script specified by `ZONE_SCOPED_ENV_SCRIPT`):

```bash
RUN_ZONE_SCOPED_INTEGRATION=true ./test/integration/run.sh
```

The selected environment script must configure valid PowerScale credentials and
endpoint details, `X_CSI_ISI_CONFIG_PATH`, `X_CSI_ISI_ACCESS_ZONE`, and a
zone-contained `X_CSI_ISI_PATH`. The runner invokes only scenarios tagged
`@zone-scoped`.

## Zone-Scoped Quota Integration Tests (ER-K8S-BR71972-001)

Zone-scoped quota integration tests verify all eight BR-71972 acceptance criteria on a real
OneFS 9.16 cluster configured with three access zones. They are **skipped by default** and
run only when explicitly enabled.

### Prerequisites

| Requirement | Detail |
|-------------|--------|
| OneFS version | 9.16 or later (PAPI v27 required for zone-aware quota endpoints) |
| Access zones | `System` (`/ifs`), `tenant-a` (`/ifs/tenant-a`), `tenant-b` (`/ifs/data/tenants/tenant-b`) |
| Driver config | `zoneAwareQuota: true` in `isilon-creds` secret for the target cluster |
| Quota enabled | `X_CSI_ISI_QUOTA_ENABLED=true` |

### Enabling the Tests

1. Edit `env_Quota_ZoneScoped.sh` and populate the placeholder values (`<onefs-9.16-endpoint>`,
   SmartConnect IPs, etc.) for your environment.
2. Set `RUN_ZONE_SCOPED_QUOTA_INTEGRATION="true"` in the script (or export it before calling
   `run.sh`).

```bash
RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true ./test/integration/run.sh
```

To use a custom env script:

```bash
ZONE_SCOPED_QUOTA_ENV_SCRIPT=./my_env.sh RUN_ZONE_SCOPED_QUOTA_INTEGRATION=true ./test/integration/run.sh
```

The runner invokes only scenarios tagged `@zone-scoped-quota`. Results are saved to
`Powerscale_integration_test_results_ZoneScopedQuota.xml`.
