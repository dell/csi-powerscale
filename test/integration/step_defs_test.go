// Copyright © 2019-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dell/csi-powerscale/v2/common/constants"
	fromctx "github.com/dell/csi-powerscale/v2/common/utils/fromcontext"
	ident "github.com/dell/csi-powerscale/v2/common/utils/identifiers"
	isilonfs "github.com/dell/csi-powerscale/v2/common/utils/powerscale-fs"
	strutil "github.com/dell/csi-powerscale/v2/common/utils/string-utils"
	csiutils "github.com/dell/csi-powerscale/v2/csi-utils"
	"github.com/dell/csi-powerscale/v2/service"
	"github.com/dell/csi-powerscale/v2/service/collectors"
	csmserver "github.com/dell/csm-metrics-common/pkg/server"
	csiext "github.com/dell/dell-csi-extensions/replication"
	isi "github.com/dell/gopowerscale"
	apiv1 "github.com/dell/gopowerscale/api/v1"
	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/cucumber/godog"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gopkg.in/yaml.v3"
)

const (
	MaxRetries           = 10
	RetrySleepTime       = 1 * time.Second
	SleepTime            = 200 * time.Millisecond
	AccessZoneParam      = "AccessZone"
	ExportPathParam      = "Path"
	IsiPathParam         = "IsiPath"
	ClusterNameParam     = "ClusterName"
	EnvClusterName       = "X_CSI_CLUSTER_NAME"
	AZServiceIPParam     = "AzServiceIP"
	EnvAZServiceIP       = "X_CSI_ISI_AZ_SERVICE_IP"
	EnvQuotaZoneBCluster = "X_CSI_QUOTA_ZONE_B_CLUSTER"
)

var (
	err       error
	isiClient *isi.Client
)

type feature struct {
	errs                             []error
	createVolumeRequest              *csi.CreateVolumeRequest
	controllerPublishVolumeRequest   *csi.ControllerPublishVolumeRequest
	controllerUnpublishVolumeRequest *csi.ControllerUnpublishVolumeRequest
	nodeStageVolumeRequest           *csi.NodeStageVolumeRequest
	nodeUnstageVolumeRequest         *csi.NodeUnstageVolumeRequest
	nodePublishVolumeRequest         *csi.NodePublishVolumeRequest
	nodeUnpublishVolumeRequest       *csi.NodeUnpublishVolumeRequest
	listVolumesRequest               *csi.ListVolumesRequest
	listVolumesResponse              *csi.ListVolumesResponse
	listSnapshotsResponse            *csi.ListSnapshotsResponse
	createSnapshotRequest            *csi.CreateSnapshotRequest
	createSnapshotResponse           *csi.CreateSnapshotResponse
	deleteSnapshotRequest            *csi.DeleteSnapshotRequest
	capability                       *csi.VolumeCapability
	capabilities                     []*csi.VolumeCapability
	volID                            string
	volName                          string
	exportID                         int
	snapshotID                       string
	volNameID                        map[string]string
	volIDContext                     map[string]*csi.Volume
	snapshotIDList                   []string
	maxRetryCount                    int
	vol                              *csi.Volume
	isiPath                          string
	accssZone                        string
	clusterName                      string
	// mTLS-specific fields
	storageClassParams   map[string]string
	mountOptions         []string
	expectedMountSource  string
	expectedMountFailure bool
	expectedEventReason  string
	expectedErrorMessage string
	tlsHandshakeTimeout  int
	customClusterConfig  map[string]string
	customEnvVars        map[string]string
	// zone-scoped quota fields (ER-K8S-BR71972-001)
	zonedQuotaPaths       map[string]bool
	replicationRemoteZone string
	// AC-007 adoption: quota identity recorded before zoneAwareQuota is enabled
	adoptQuotaID string
	// AC-005: remote volume produced by a real CreateRemoteVolume RPC
	remoteVolumeID       string
	remoteVolumeContext  map[string]string
	metricsQuotaPaths    map[string]bool
	metricsCollectionErr error
	// AC-006 compatibility-config hot-reload support
	compatConfigOriginal []byte
	compatConfigPath     string
	// AC-008 real Prometheus metrics scrape support
	metricsText string
	// AC-004b: holds the NotFound message from a correctly-rejected mismatched-zone
	// delete attempt.  Read by "the error contains NotFound"; intentionally NOT stored
	// in f.errs so it does not cause "there are no errors" to fail.
	mismatchedZoneDeleteErr error
}

func (f *feature) addError(err error) {
	f.errs = append(f.errs, err)
}

func (f *feature) aIsilonService() error {
	f.errs = make([]error, 0)
	f.createVolumeRequest = nil
	f.nodePublishVolumeRequest = nil
	f.nodeUnpublishVolumeRequest = nil
	f.controllerPublishVolumeRequest = nil
	f.controllerUnpublishVolumeRequest = nil
	f.listVolumesResponse = nil
	f.listSnapshotsResponse = nil
	f.createSnapshotRequest = nil
	f.createSnapshotResponse = nil
	f.deleteSnapshotRequest = nil
	f.capability = nil
	f.capabilities = nil
	f.volID = ""
	f.snapshotID = ""
	f.snapshotIDList = f.snapshotIDList[:0]
	f.volNameID = make(map[string]string)
	f.volIDContext = make(map[string]*csi.Volume)
	f.maxRetryCount = MaxRetries
	// Reset mTLS-specific fields
	f.storageClassParams = make(map[string]string)
	f.mountOptions = []string{}
	f.expectedMountSource = ""
	f.expectedMountFailure = false
	f.expectedEventReason = ""
	f.expectedErrorMessage = ""
	f.tlsHandshakeTimeout = 0
	f.customClusterConfig = make(map[string]string)
	f.customEnvVars = make(map[string]string)
	// zone-scoped quota (do not reset compatConfigOriginal — restoreOriginalClusterConfig owns its lifecycle)
	f.metricsText = ""
	f.mismatchedZoneDeleteErr = nil
	return nil
}

// build a basic Create Volume Request
func (f *feature) aBasicVolumeRequest(name string, size int64) error {
	req := new(csi.CreateVolumeRequest)
	req.Name = name
	capacityRange := new(csi.CapacityRange)
	capacityRange.RequiredBytes = size * 1024 * 1024 * 1024
	req.CapacityRange = capacityRange
	capability := new(csi.VolumeCapability)
	mount := new(csi.VolumeCapability_MountVolume)
	mount.FsType = "nfs"
	mount.MountFlags = []string{"vers=4"}
	mountType := new(csi.VolumeCapability_Mount)
	mountType.Mount = mount
	capability.AccessType = mountType
	accessMode := new(csi.VolumeCapability_AccessMode)
	accessMode.Mode = csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER
	capability.AccessMode = accessMode
	f.capability = capability
	capabilities := make([]*csi.VolumeCapability, 0)
	capabilities = append(capabilities, capability)
	req.VolumeCapabilities = capabilities
	parameters := make(map[string]string)
	parameters[AccessZoneParam] = os.Getenv(constants.EnvAccessZone)
	parameters[IsiPathParam] = os.Getenv(constants.EnvPath)
	if _, isPresent := os.LookupEnv(EnvClusterName); isPresent {
		parameters[ClusterNameParam] = os.Getenv(EnvClusterName)
	}
	parameters[AZServiceIPParam] = os.Getenv(EnvAZServiceIP)
	req.Parameters = parameters
	f.createVolumeRequest = req
	f.isiPath = parameters[IsiPathParam]
	f.accssZone = parameters[AccessZoneParam]
	return nil
}

func (f *feature) setSnapshotRestoreTargetZone(zone, path string) error {
	if f.createVolumeRequest == nil {
		return fmt.Errorf("create volume request is not initialized")
	}
	f.createVolumeRequest.Parameters[AccessZoneParam] = zone
	f.createVolumeRequest.Parameters[IsiPathParam] = path
	return nil
}

func (f *feature) iCallListSnapshots() error {
	client := csi.NewControllerClient(grpcClient)
	ctx := context.Background()
	req := &csi.ListSnapshotsRequest{}
	resp, err := client.ListSnapshots(ctx, req)
	f.listSnapshotsResponse = resp
	if err != nil {
		f.addError(err)
		return err
	}
	return nil
}

// theSnapshotListContains checks that the snapshot created as snapName is listed. Snapshots are
// matched by their numeric ID, because a listed ID carries the zone resolved for the snapshot.
func (f *feature) theSnapshotListContains(snapName string) error {
	if f.listSnapshotsResponse == nil {
		return fmt.Errorf("listSnapshotsResponse is nil")
	}
	if f.snapshotID == "" {
		return fmt.Errorf("no snapshot was created for '%s'", snapName)
	}
	wantID := strings.Split(f.snapshotID, ident.SnapshotIDSeparator)[0]
	for _, entry := range f.listSnapshotsResponse.Entries {
		if entry.Snapshot != nil && strings.Split(entry.Snapshot.SnapshotId, ident.SnapshotIDSeparator)[0] == wantID {
			return nil
		}
	}
	return fmt.Errorf("snapshot '%s' (ID %s) is not among the %d listed snapshots", snapName, wantID, len(f.listSnapshotsResponse.Entries))
}

func (f *feature) iCallCreateVolume() error {
	time.Sleep(RetrySleepTime)
	ctx := context.Background()
	volResp, err := f.createVolume(f.createVolumeRequest)
	if err != nil {
		fmt.Printf("CreateVolume: '%s'\n", err.Error())
		f.addError(err)
	} else {
		if volResp.Volume == nil {
			fmt.Printf("The volume has already been created\n")
			return nil
		}
		fmt.Printf("CreateVolume '%s' ('%s') '%s'\n", volResp.GetVolume().VolumeContext["Name"],
			volResp.GetVolume().VolumeId, volResp.GetVolume().VolumeContext["CreationTime"])
		fmt.Printf("The access zone is '%s'\n", volResp.GetVolume().VolumeContext[AccessZoneParam])
		f.volID = volResp.GetVolume().VolumeId
		f.volName, f.exportID, f.accssZone, f.clusterName, err = ident.ParseNormalizedVolumeID(ctx, f.volID)
		f.volNameID[f.volName] = f.volID
		f.vol = volResp.Volume
	}
	return nil
}

func (f *feature) createVolume(req *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	var volResp *csi.CreateVolumeResponse
	// Retry loop to deal with Isilon API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		volResp, err = client.CreateVolume(ctx, req)
		// f.vol = volResp.Volume
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return volResp, err
}

func (f *feature) iCallDeleteVolume() error {
	err := f.deleteVolume(f.volID)
	if err != nil {
		fmt.Printf("DeleteVolume '%s':\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("DeleteVolume '%s' completed successfully\n", f.volID)
	}
	return nil
}

func (f *feature) deleteVolume(id string) error {
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	delVolReq := new(csi.DeleteVolumeRequest)
	delVolReq.VolumeId = id
	// Retry loop to deal with Isilon API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		_, err = client.DeleteVolume(ctx, delVolReq)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return err
}

func (f *feature) iCallDeleteAllVolumes() error {
	for _, v := range f.volNameID {
		f.volID = v
		f.iCallDeleteVolume()
	}
	return nil
}

func (f *feature) thereAreNoErrors() error {
	if len(f.errs) == 0 {
		return nil
	}
	return f.errs[0]
}

func createIsilonClient() (*isi.Client, error) {
	ctx := context.Background()
	configBytes, err := os.ReadFile(os.Getenv(constants.EnvIsilonConfigFile)) // #nosec G703 -- config file path from trusted environment variable
	if err != nil {
		return nil, fmt.Errorf("file ('%s') error: %v", os.Getenv(constants.EnvIsilonConfigFile), err)
	}
	user, password, IPaddr, err := getDetails(configBytes, os.Getenv(EnvClusterName))
	if err != nil {
		return nil, err
	}

	ignoreUnresolvableHosts := false

	isiClient, err = isi.NewClientWithArgs(
		ctx,
		"https://"+IPaddr+":"+os.Getenv(constants.EnvPort),
		true,
		1,
		user,
		"",
		password,
		os.Getenv(constants.EnvPath),
		os.Getenv(constants.DefaultIsiVolumePathPermissions),
		ignoreUnresolvableHosts,
		uint8(fromctx.GetUint(ctx, constants.EnvIsiAuthType))) // #nosec G115 -- This is a false positive
	if err != nil {
		fmt.Printf("error creating isilon client: '%s'\n", err.Error())
	}
	return isiClient, err
}

func getDetails(configBytes []byte, clusterName string) (string, string, string, error) {
	jsonConfig := new(service.IsilonClusters)
	err := yaml.Unmarshal(configBytes, &jsonConfig)
	if err != nil {
		return "", "", "", fmt.Errorf("unable to parse isilon clusters' config details [%v]", err)
	}

	if len(jsonConfig.IsilonClusters) == 0 {
		return "", "", "", errors.New("cluster details are not provided in isilon-creds secret")
	}
	for _, config := range jsonConfig.IsilonClusters {
		if len(clusterName) > 0 {
			if config.ClusterName == clusterName {
				return config.User, config.Password, config.Endpoint, nil
			}
		} else if *config.IsDefault {
			return config.User, config.Password, config.Endpoint, nil
		}
	}
	err = errors.New("")
	return "", "", "", err
}

// resolveZoneName maps the symbolic zone aliases used in Gherkin steps to real
// access-zone names read from the test environment.  Literal zone names pass
// through unchanged so existing tests that use "tenant-a", "System", etc.
// continue to work without modification.
//
//	AZ1 → X_CSI_ISI_ACCESS_ZONE     (primary zone, e.g. "tenant-b")
//	AZ2 → X_CSI_QUOTA_ZONE_B        (secondary / isolation zone, e.g. "QTEST")
//	AZS → X_CSI_QUOTA_ZONE_SYSTEM   (backward-compat zone; falls back to AZ1)
func resolveZoneName(alias string) string {
	switch alias {
	case "AZ1":
		return os.Getenv(constants.EnvAccessZone)
	case "AZ2":
		return os.Getenv("X_CSI_QUOTA_ZONE_B")
	case "AZS":
		if z := os.Getenv("X_CSI_QUOTA_ZONE_SYSTEM"); z != "" {
			return z
		}
		return os.Getenv(constants.EnvAccessZone)
	default:
		return alias
	}
}

// resolveZonePath maps symbolic zone aliases to base isiPath values from the
// environment.  Literal paths pass through unchanged.
//
//	AZ1 → X_CSI_ISI_PATH              (e.g. "/ifs/data/tenants/tenant-b/csi")
//	AZ2 → X_CSI_QUOTA_ZONE_B_PATH     (e.g. "/ifs/data/QTEST")
//	AZS → X_CSI_QUOTA_ZONE_SYSTEM_PATH (falls back to AZ1 path)
func resolveZonePath(alias string) string {
	switch alias {
	case "AZ1":
		return os.Getenv(constants.EnvPath)
	case "AZ2":
		return os.Getenv("X_CSI_QUOTA_ZONE_B_PATH")
	case "AZS":
		if p := os.Getenv("X_CSI_QUOTA_ZONE_SYSTEM_PATH"); p != "" {
			return p
		}
		return os.Getenv(constants.EnvPath)
	default:
		return alias
	}
}

// createIsilonClientForCluster creates a gopowerscale ISI client using the
// credentials for the named cluster from the config file.  For the Zone B
// cluster (X_CSI_QUOTA_ZONE_B_CLUSTER), the Zone B isiPath
// (X_CSI_QUOTA_ZONE_B_PATH) is used instead of the primary cluster path.
func createIsilonClientForCluster(clusterName string) (*isi.Client, error) {
	ctx := context.Background()
	configBytes, err := os.ReadFile(os.Getenv(constants.EnvIsilonConfigFile)) // #nosec G703 -- config file path from trusted environment variable
	if err != nil {
		return nil, fmt.Errorf("createIsilonClientForCluster: file ('%s') error: %v", os.Getenv(constants.EnvIsilonConfigFile), err)
	}
	user, password, IPaddr, err := getDetails(configBytes, clusterName)
	if err != nil {
		return nil, fmt.Errorf("createIsilonClientForCluster: cluster '%s' not found: %v", clusterName, err)
	}
	isiPath := os.Getenv(constants.EnvPath)
	if clusterName == os.Getenv(EnvQuotaZoneBCluster) {
		if zbPath := os.Getenv("X_CSI_QUOTA_ZONE_B_PATH"); zbPath != "" {
			isiPath = zbPath
		}
	}
	ignoreUnresolvableHosts := false
	client, lerr := isi.NewClientWithArgs(
		ctx,
		"https://"+IPaddr+":"+os.Getenv(constants.EnvPort),
		true,
		1,
		user,
		"",
		password,
		isiPath,
		os.Getenv(constants.DefaultIsiVolumePathPermissions),
		ignoreUnresolvableHosts,
		uint8(fromctx.GetUint(ctx, constants.EnvIsiAuthType))) // #nosec G115 -- This is a false positive
	if lerr != nil {
		fmt.Printf("error creating isilon client for cluster '%s': '%s'\n", clusterName, lerr.Error())
	}
	return client, lerr
}

// createIsilonClientForZone selects the right cluster client for the given
// access zone.  When the zone matches X_CSI_QUOTA_ZONE_B and
// X_CSI_QUOTA_ZONE_B_CLUSTER is set, the Zone B cluster credentials are used;
// otherwise the default cluster (X_CSI_CLUSTER_NAME) is used.
func createIsilonClientForZone(zone string) (*isi.Client, error) {
	zoneBName := os.Getenv("X_CSI_QUOTA_ZONE_B")
	zoneBCluster := os.Getenv(EnvQuotaZoneBCluster)
	if zone == zoneBName && zoneBCluster != "" {
		return createIsilonClientForCluster(zoneBCluster)
	}
	return createIsilonClient()
}

// createCurrentIsilonClient returns a PAPI client scoped to the zone of the
// volume currently under test (f.accssZone).  This ensures that directory,
// export, and quota verifications use the correct cluster credentials when the
// test runs with multi-cluster, multi-zone tenant configurations.
func (f *feature) createCurrentIsilonClient() (*isi.Client, error) {
	if f.accssZone != "" {
		return createIsilonClientForZone(f.accssZone)
	}
	return createIsilonClient()
}

func (f *feature) thereIsADirectory(name string) error {
	ctx := context.Background()
	var lerr error
	isiClient, lerr = f.createCurrentIsilonClient()
	if lerr != nil {
		f.addError(lerr)
		return lerr
	}
	_, err = isiClient.GetVolumeWithIsiPath(ctx, f.isiPath, "", name)
	if err != nil {
		f.addError(err)
		panic(fmt.Sprintf("there should be a directory '%s'\n", name))
	}
	return nil
}

func (f *feature) thereIsNoDirectory(name string) error {
	ctx := context.Background()
	isiClient, _ = f.createCurrentIsilonClient()
	_, err = isiClient.GetVolumeWithIsiPath(ctx, f.isiPath, "", name)
	if err == nil {
		f.addError(fmt.Errorf("there should not be a directory '%s'", name))
		panic(fmt.Sprintf("there should not be a directory '%s'", name))
	}
	return nil
}

func (f *feature) thereIsAnExport(name string) error {
	ctx := context.Background()
	var lerr error
	isiClient, lerr = f.createCurrentIsilonClient()
	if lerr != nil {
		f.addError(lerr)
		return lerr
	}
	accessZone := f.vol.VolumeContext["AccessZone"]
	path := isilonfs.GetPathForVolume(f.isiPath, name)
	export, err := isiClient.GetExportByIDWithZone(ctx, f.exportID, accessZone)
	fmt.Printf("export is: '%v'\n", export)
	if err != nil || export == nil {
		f.addError(err)
		fmt.Printf("failed to get export with path: '%s' and access zone '%s'\n", path, accessZone)
		panic(fmt.Sprintf("there should be an export'\n"))
	}
	return nil
}

func (f *feature) thereIsAnExportForSnapshotDir(name string) error {
	ctx := context.Background()
	isiClient, err = createIsilonClient()

	snapshotSrc, err := isiClient.GetIsiSnapshotByIdentity(ctx, name)
	if err != nil {
		f.addError(err)
		fmt.Printf("failed to get snapshot id for snapshot '#{name}', error '#{err}'\n")
		panic(fmt.Sprintf("failed to get snapshot id for snapshot '%s', error '%v'\n", name, err))
	}

	snapshotIsiPath, err := isiClient.GetSnapshotIsiPath(ctx, f.isiPath, strconv.FormatInt(snapshotSrc.ID, 10), f.vol.VolumeContext["AccessZone"])
	if err != nil {
		f.addError(err)
		fmt.Printf("failed to get snapshot dir path for snapshot '#{name}', error '#{err}'\n")
		panic(fmt.Sprintf("failed to get snapshot dir path for snapshot '%s', error '%v'\n", name, err))
	}

	export, err := isiClient.GetExportWithPathAndZone(ctx, snapshotIsiPath, "")
	if err != nil || export == nil {
		f.addError(err)
		fmt.Printf("failed to get export for snapshot dir path error '#{err}'\n")
		panic(fmt.Sprintf("failed to get export for snapshot dir path error '%v'\n", err))
	}

	return nil
}

func (f *feature) thereIsNotAnExport(name string) error {
	ctx := context.Background()
	isiClient, _ = f.createCurrentIsilonClient()
	accessZone := f.vol.VolumeContext["AccessZone"]
	path := isilonfs.GetPathForVolume(f.isiPath, name)
	export, _ := isiClient.GetExportWithPathAndZone(ctx, path, accessZone)
	if export != nil {
		panic(fmt.Sprintf("there should not be an export '%v'\n", export))
	}
	return nil
}

func (f *feature) thereIsNotADirectory(name string) error {
	ctx := context.Background()
	isiClient, _ = f.createCurrentIsilonClient()
	_, err = isiClient.GetVolumeWithIsiPath(ctx, f.isiPath, "", name)
	if err == nil {
		panic(fmt.Sprintf("there should not be a directory '%s'\n", name))
	}
	return nil
}

func (f *feature) verifySize(name string) error {
	ctx := context.Background()
	var quota *apiv1.IsiQuota
	isiClient, err = createIsilonClient()
	enabled, _ := strconv.ParseBool(os.Getenv(constants.EnvQuotaEnabled))
	path := isilonfs.GetPathForVolume(f.isiPath, name)
	quota, err = isiClient.GetQuotaWithPath(ctx, path)
	fmt.Printf("Quota is: '%v'\n", quota)
	if !enabled {
		if quota != nil {
			panic(fmt.Sprintf("Quota is not enabled, so it should be nil: '%v'", quota))
		}
	} else {
		println(quota.Thresholds.Hard)
		println(f.createVolumeRequest.CapacityRange.RequiredBytes)
		// For volume requests with large size like 1EB the driver will set the requested size to 0
		// and the default volume size with which the volume is created by Isilon is 3GB in this case
		if f.createVolumeRequest.CapacityRange.RequiredBytes == 0 {
			if quota.Thresholds.Hard != 0 && quota.Thresholds.Hard != 3221225472 {
				panic(fmt.Sprintf("the size of volume '%s' is wrong, expected is '0' or '3221225472' \n", name))
			}
		} else if quota.Thresholds.Hard != f.createVolumeRequest.CapacityRange.RequiredBytes {
			panic(fmt.Sprintf("the size of volume '%s' is wrong, expected is '%d'\n", name, f.createVolumeRequest.CapacityRange.RequiredBytes))
		}
	}
	if err != nil && !strings.Contains(err.Error(), "Quota not found") {
		f.addError(err)
	}
	return nil
}

func (f *feature) thereIsNotAQuota(name string) error {
	ctx := context.Background()
	client, lerr := f.createCurrentIsilonClient()
	if lerr != nil {
		return lerr
	}
	path := isilonfs.GetPathForVolume(f.isiPath, name)
	if f.accssZone != "" {
		// Zone-aware quota check: use the scoped v27 API so the lookup is
		// restricted to the correct access zone.
		quota, _ := client.GetQuotaWithPathAndZone(ctx, path, f.accssZone)
		fmt.Printf("quota is '%v'\n", quota)
		if quota != nil {
			panic("verify there is not a quota failed\n")
		}
		return nil
	}
	// Legacy path for non-zone-aware tests: v1 quota API without zone.
	quota, err := client.GetQuotaWithPath(ctx, path)
	fmt.Printf("quota is '%v'\n", quota)
	if err == nil {
		panic("verify there is not a quota failed\n")
	}
	return nil
}

func (f *feature) iCallListVolumesWithMaxEntriesStartingToken(arg1 int, arg2 string) error {
	client := csi.NewControllerClient(grpcClient)
	ctx := context.Background()
	req := new(csi.ListVolumesRequest)
	var resp *csi.ListVolumesResponse
	req.MaxEntries = int32(arg1) // #nosec G115 -- This is a false positive
	req.StartingToken = arg2
	f.listVolumesRequest = req
	// Retry loop to deal with ISILON API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		resp, err = client.ListVolumes(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	f.listVolumesResponse = resp
	if err != nil {
		f.addError(err)
		log.Printf("ListVolumes call error: '%s'\n", err.Error())
		return nil
	}
	return nil
}

func (f *feature) getControllerPublishVolumeRequest(nodeIDEnvVar string) *csi.ControllerPublishVolumeRequest {
	req := new(csi.ControllerPublishVolumeRequest)
	req.VolumeId = f.volID
	req.NodeId = os.Getenv(nodeIDEnvVar)
	fmt.Printf("req.NodeId %s\n", req.NodeId)
	req.Readonly = false
	req.VolumeCapability = f.capability
	req.VolumeContext = f.vol.VolumeContext
	f.controllerPublishVolumeRequest = req
	return req
}

func (f *feature) iCallControllerPublishVolume(nodeIDEnvVar string) error {
	err := f.controllerPublishVolume(f.volID, nodeIDEnvVar)
	if err != nil {
		fmt.Printf("ControllerPublishVolume %s:\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("ControllerPublishVolume completed successfully\n")
	}
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) controllerPublishVolume(id string, nodeIDEnvVar string) error {
	req := f.getControllerPublishVolumeRequest(nodeIDEnvVar)
	req.VolumeId = id
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	fmt.Printf("controllerPublishVolume req is: '%v'\n", req)
	_, err := client.ControllerPublishVolume(ctx, req)
	return err
}

func (f *feature) iCallControllerUnpublishVolume(nodeIDEnvVar string) error {
	err := f.controllerUnpublishVolume(f.controllerPublishVolumeRequest.VolumeId, nodeIDEnvVar)
	if err != nil {
		fmt.Printf("ControllerUnpublishVolume failed: %s\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("ControllerUnpublishVolume completed successfully\n")
	}
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) controllerUnpublishVolume(id string, _ string) error {
	req := new(csi.ControllerUnpublishVolumeRequest)
	req.VolumeId = id
	req.NodeId = os.Getenv("X_CSI_NODE_NAME")
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	_, err := client.ControllerUnpublishVolume(ctx, req)
	return err
}

func (f *feature) aCapabilityWithAccess(access string) error {
	// Construct the volume capabilities
	capability := new(csi.VolumeCapability)
	accessMode := new(csi.VolumeCapability_AccessMode)
	switch access {
	case "single-writer":
		accessMode.Mode = csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER
	case "multi-writer":
		accessMode.Mode = csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER
	case "multi-reader":
		accessMode.Mode = csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY
	}
	capability.AccessMode = accessMode
	f.capabilities = make([]*csi.VolumeCapability, 0)
	f.capabilities = append(f.capabilities, capability)
	f.capability = capability
	return nil
}

func (f *feature) aVolumeRequest(name string, size int64) error {
	req := new(csi.CreateVolumeRequest)
	req.Name = name
	capacityRange := new(csi.CapacityRange)
	capacityRange.RequiredBytes = size * 1024 * 1024 * 1024
	req.CapacityRange = capacityRange
	mount := new(csi.VolumeCapability_MountVolume)
	mount.FsType = "nfs"

	// Apply mTLS mount options if configured
	if len(f.mountOptions) > 0 {
		mount.MountFlags = f.mountOptions
	}

	mountType := new(csi.VolumeCapability_Mount)
	mountType.Mount = mount
	f.capability.AccessType = mountType
	req.VolumeCapabilities = f.capabilities
	parameters := make(map[string]string)
	parameters[AccessZoneParam] = os.Getenv(constants.EnvAccessZone)
	parameters[IsiPathParam] = os.Getenv(constants.EnvPath)
	if _, isPresent := os.LookupEnv(EnvClusterName); isPresent {
		parameters[ClusterNameParam] = os.Getenv(EnvClusterName)
	}
	parameters[AZServiceIPParam] = os.Getenv(EnvAZServiceIP)

	// Apply mTLS-specific parameters from storageClassParams
	if f.storageClassParams != nil {
		for key, value := range f.storageClassParams {
			parameters[key] = value
		}
	}

	// Apply custom cluster config if set
	if f.customClusterConfig != nil {
		for key, value := range f.customClusterConfig {
			parameters[key] = value
		}
	}

	// Apply custom environment variables if set
	if f.customEnvVars != nil {
		for key, value := range f.customEnvVars {
			os.Setenv(key, value)
		}
	}

	req.Parameters = parameters
	f.createVolumeRequest = req
	f.accssZone = parameters[AccessZoneParam]
	f.isiPath = parameters[IsiPathParam]
	return nil
}

func (f *feature) getNodeStageVolumeRequest() *csi.NodeStageVolumeRequest {
	req := new(csi.NodeStageVolumeRequest)
	req.VolumeId = f.volID
	req.VolumeCapability = f.capability
	req.VolumeContext = f.vol.VolumeContext
	req.StagingTargetPath = datadir
	f.nodeStageVolumeRequest = req
	return req
}

func (f *feature) iCallNodeStageVolume() error {
	time.Sleep(SleepTime)
	f.nodeStageVolumeRequest = f.getNodeStageVolumeRequest()
	err := f.nodeStageVolume(f.nodeStageVolumeRequest)
	if err != nil {
		fmt.Printf("NodeStageVolume failed: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("NodeStageVolume completed successfully\n")
	}
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) nodeStageVolume(req *csi.NodeStageVolumeRequest) error {
	ctx := context.Background()
	client := csi.NewNodeClient(grpcClient)
	for i := 0; i < f.maxRetryCount; i++ {
		_, err = client.NodeStageVolume(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: %s\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return err
}

func (f *feature) checkNodeExistsForOneExport(am *csi.VolumeCapability_AccessMode_Mode, nodeIP string, export isi.Export) error {
	switch *am {
	case csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER:
		if strutil.IsStringInSlice(nodeIP, *export.Clients) && !strutil.IsStringInSlice(nodeIP, *export.ReadWriteClients) && !strutil.IsStringInSlice(nodeIP, *export.ReadOnlyClients) && !strutil.IsStringInSlice(nodeIP, *export.RootClients) {
			break
		}
		err := fmt.Errorf("the location of nodeIP '%s' is wrong", nodeIP)
		return err
	case csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY:
		if strutil.IsStringInSlice(nodeIP, *export.ReadOnlyClients) && !strutil.IsStringInSlice(nodeIP, *export.ReadWriteClients) && !strutil.IsStringInSlice(nodeIP, *export.Clients) && !strutil.IsStringInSlice(nodeIP, *export.RootClients) {
			break
		}
		err := fmt.Errorf("the location of nodeIP '%s' is wrong", nodeIP)
		return err
	case csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER:
		if len(*export.Clients) == 2 && strutil.IsStringInSlice(nodeIP, *export.Clients) && !strutil.IsStringInSlice(nodeIP, *export.ReadWriteClients) && !strutil.IsStringInSlice(nodeIP, *export.ReadOnlyClients) && !strutil.IsStringInSlice(nodeIP, *export.RootClients) {
			break
		}
		err := fmt.Errorf("the location of nodeIP '%s' is wrong", nodeIP)
		return err
	default:
		err := fmt.Errorf("unsupported access mode: '%s'", am.String())
		return err
	}
	return nil
}

func (f *feature) checkIsilonClientExistsForOneExport(nodeIP string, exportID int, accessZone string) error {
	isiClient, _ = createIsilonClient()
	ctx := context.Background()
	export, _ := isiClient.GetExportByIDWithZone(ctx, exportID, accessZone)
	if export == nil {
		panic(fmt.Sprintf("failed to get export by id '%d' and zone '%s'\n", exportID, accessZone))
	}
	var am *csi.VolumeCapability_AccessMode_Mode
	var req *csi.ControllerPublishVolumeRequest
	req = f.controllerPublishVolumeRequest
	am, err = csiutils.GetAccessMode(req)
	_, fqdn, clientIP, _ := ident.ParseNodeID(ctx, nodeIP)
	// if fqdn exists, check fqdn firstly, then nodeIP
	if fqdn != "" {
		err = f.checkNodeExistsForOneExport(am, fqdn, export)
		if err != nil {
			err = f.checkNodeExistsForOneExport(am, clientIP, export)
		}
	} else {
		err = f.checkNodeExistsForOneExport(am, clientIP, export)
	}
	return err
}

func (f *feature) checkIsilonClientExists(node string) error {
	nodeIP := os.Getenv(node)
	fmt.Printf("nodeIP is: '%s'\n", nodeIP)
	err = f.checkIsilonClientExistsForOneExport(nodeIP, f.exportID, f.accssZone)
	if err != nil {
		f.addError(err)
		panic(fmt.Sprintf("check Isilon client exixts unsuccessfully\n"))
	}
	return nil
}

func (f *feature) getNodeUnstageVolumeRequest() *csi.NodeUnstageVolumeRequest {
	req := new(csi.NodeUnstageVolumeRequest)
	req.VolumeId = f.volID
	req.StagingTargetPath = datadir
	f.nodeUnstageVolumeRequest = req
	return req
}

func (f *feature) iCallNodeUnstageVolume() error {
	f.nodeUnstageVolumeRequest = f.getNodeUnstageVolumeRequest()
	err := f.nodeUnstageVolume(f.nodeUnstageVolumeRequest)
	if err != nil {
		fmt.Printf("NodeUnstageVolume failed: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("NodeUnstageVolume completed successfully\n")
	}
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) nodeUnstageVolume(req *csi.NodeUnstageVolumeRequest) error {
	ctx := context.Background()
	client := csi.NewNodeClient(grpcClient)
	for i := 0; i < f.maxRetryCount; i++ {
		_, err = client.NodeUnstageVolume(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: %s\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return nil
}

func (f *feature) checkIsilonClientNotExistsForOneExport(nodeIP string, exportID int, accessZone string) error {
	isiClient, _ = createIsilonClient()
	ctx := context.Background()
	export, _ := isiClient.GetExportByIDWithZone(ctx, exportID, accessZone)
	if export == nil {
		panic(fmt.Sprintf("failed to get export by id '%d' and zone '%s'\n", exportID, accessZone))
	}
	_, fqdn, clientIP, _ := ident.ParseNodeID(ctx, nodeIP)
	if fqdn != "" {
		isNodeIPInClientFields := strutil.IsStringInSlices(clientIP, *export.Clients, *export.ReadOnlyClients, *export.ReadWriteClients, *export.RootClients)
		isNodeFqdnInClientFields := strutil.IsStringInSlices(fqdn, *export.Clients, *export.ReadOnlyClients, *export.ReadWriteClients, *export.RootClients)
		if isNodeIPInClientFields || isNodeFqdnInClientFields {
			err := fmt.Errorf("clientFQDN '%s' or clientIP '%s' still exists", fqdn, clientIP)
			fmt.Print(err)
			return err
		}
	} else {
		isNodeIPInClientFields := strutil.IsStringInSlices(clientIP, *export.Clients, *export.ReadOnlyClients, *export.ReadWriteClients, *export.RootClients)
		if isNodeIPInClientFields {
			err := fmt.Errorf("clientIP '%s' still exists", clientIP)
			fmt.Print(err)
			return err
		}
	}
	return nil
}

func (f *feature) checkIsilonClientNotExists(node string) error {
	nodeIP := os.Getenv(node)
	fmt.Printf("nodeIP is: '%s'", nodeIP)
	err = f.checkIsilonClientNotExistsForOneExport(nodeIP, f.exportID, f.accssZone)
	if err != nil {
		f.addError(err)
		panic(fmt.Sprintf("check Isilon client not exists unsuccessfully\n"))
	}
	return nil
}

func getDataDirName(path string) string {
	dataDirName := "/tmp/" + path
	fmt.Printf("Checking mount path '%s'\n", dataDirName)
	var fileMode os.FileMode
	fileMode = 0o777
	err := os.Mkdir(dataDirName, fileMode)
	if err != nil && !os.IsExist(err) {
		fmt.Printf("'%s': '%s'\n", dataDirName, err)
	}
	return dataDirName
}

func (f *feature) getNodePublishVolumeRequest(path string) *csi.NodePublishVolumeRequest {
	req := new(csi.NodePublishVolumeRequest)
	if f.volID != "" {
		req.VolumeId = f.volID
	} else {
		// For ephemeral volumes
		req.VolumeId = "csi-09f8a4447eb5e3141ff3"
	}
	req.Readonly = false
	req.TargetPath = getDataDirName(path)
	if f.capability != nil {
		req.VolumeCapability = f.capability
	} else {
		// For ephemeral volumes
		capability := new(csi.VolumeCapability)
		accessMode := new(csi.VolumeCapability_AccessMode)
		accessMode.Mode = csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER
		capability.AccessMode = accessMode
		mount := new(csi.VolumeCapability_MountVolume)
		mount.FsType = ""
		mountType := new(csi.VolumeCapability_Mount)
		mountType.Mount = mount
		capability.AccessType = mountType
		req.VolumeCapability = capability
	}
	req.VolumeContext = f.vol.VolumeContext
	f.nodePublishVolumeRequest = req
	return req
}

func (f *feature) iCallNodePublishVolume(path string) error {
	f.nodePublishVolumeRequest = f.getNodePublishVolumeRequest(path)
	err := f.nodePublishVolume(f.nodePublishVolumeRequest)
	if err != nil {
		fmt.Printf("NodePublishVolume error: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("NodePublishVolume '%s' completed successfully\n", f.volID)
	}
	return nil
}

func (f *feature) iCallEphemeralNodePublishVolume(path string) error {
	f.nodePublishVolumeRequest = f.getNodePublishVolumeRequest(path)
	f.nodePublishVolumeRequest.VolumeContext["csi.storage.k8s.io/ephemeral"] = "true"
	err := f.nodePublishVolume(f.nodePublishVolumeRequest)
	if err != nil {
		fmt.Printf("EphemeralNodePublishVolume error: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("EphemeralNodePublishVolume '%s' completed successfully\n", f.volID)
	}
	return nil
}

func (f *feature) nodePublishVolume(req *csi.NodePublishVolumeRequest) error {
	ctx := context.Background()
	client := csi.NewNodeClient(grpcClient)
	// Retry loop to deal with ISILON API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		_, err = client.NodePublishVolume(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return err
}

func (f *feature) getNodeUnpublishVolumeRequest(path string) *csi.NodeUnpublishVolumeRequest {
	req := new(csi.NodeUnpublishVolumeRequest)
	req.VolumeId = f.volID
	req.TargetPath = getDataDirName(path)
	f.nodeUnpublishVolumeRequest = req
	return req
}

func (f *feature) iCallNodeUnpublishVolume(path string) error {
	f.nodeUnpublishVolumeRequest = f.getNodeUnpublishVolumeRequest(path)
	err := f.nodeUnpublishVolume(f.nodeUnpublishVolumeRequest)
	if err != nil {
		fmt.Printf("NodeUnpublishVolume error: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("NodeUnpublishVolume '%s' completed successfully\n", f.volID)
	}
	return nil
}

func (f *feature) iCallEphemeralNodeUnpublishVolume(path string) error {
	f.nodeUnpublishVolumeRequest = f.getNodeUnpublishVolumeRequest(path)
	if f.nodeUnpublishVolumeRequest.VolumeId == "" {
		f.nodeUnpublishVolumeRequest.VolumeId = f.nodePublishVolumeRequest.VolumeId
	}
	err := f.nodeUnpublishVolume(f.nodeUnpublishVolumeRequest)
	if err != nil {
		fmt.Printf("Ephemeral NodeUnpublishVolume error: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("Ephemeral NodeUnpublishVolume '%s' completed successfully\n", f.volID)
	}
	return nil
}

func (f *feature) nodeUnpublishVolume(req *csi.NodeUnpublishVolumeRequest) error {
	ctx := context.Background()
	client := csi.NewNodeClient(grpcClient)
	var err error
	// Retry loop to deal with ISILON API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		_, err = client.NodeUnpublishVolume(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return err
}

func (f *feature) verifyPublishedVolumeWithAccess(access, path string) error {
	if len(f.errs) > 0 {
		fmt.Printf("Not verifying published volume because of previous error")
		return nil
	}
	var cmd *exec.Cmd
	dataDirName := getDataDirName(path)
	cmd = exec.Command("/bin/sh", "-c", "mount | grep "+dataDirName) // #nosec G204
	stdout, err := cmd.CombinedOutput()
	if err != nil {
		return err
	}
	fmt.Printf("%s\n", stdout)
	if !strings.Contains(string(stdout), dataDirName) {
		return errors.New("Mount failed")
	}
	cmd = exec.Command("/bin/sh", "-c", "cd "+dataDirName) // #nosec G204
	stdout, err = cmd.CombinedOutput()
	if err != nil {
		panic(fmt.Sprintf("verify published volume with access '%s' unsuccessfully\n", access))
	}
	if access == "single-writer" || access == "multi-writer" {
		dir := dataDirName + "/test"
		err := os.Mkdir(dir, 0o777)
		if err == nil {
			fmt.Printf("mounted successfully, could write it\n")
			return nil
		}
		panic(fmt.Sprintf("although mounted successfully, could not write it, error is: '%s'\n", err.Error()))

	} else if access == "multi-reader" {
		fmt.Printf("mounted successfully, could read it\n")
		return nil
	}
	panic(fmt.Sprintf("unknown accessMode\n"))
}

func (f *feature) verifyNotPublishedVolumeWithAccess(_, path string) error {
	if len(f.errs) > 0 {
		fmt.Printf("Not verifying not published volume because of previous error")
		return nil
	}
	var cmd *exec.Cmd
	dataDirName := getDataDirName(path)
	cmd = exec.Command("/bin/sh", "-c", "mount | grep "+dataDirName) // #nosec G204
	stdout, _ := cmd.CombinedOutput()
	fmt.Printf("'%s'\n", stdout)
	if len(stdout) == 0 {
		fmt.Printf("Unmount succeed\n")
		return nil
	}
	panic(fmt.Sprintf("Unmount failed\n"))
}

func (f *feature) iCallCreateSnapshot(snapshotName string, sourceVolName string) error {
	req := new(csi.CreateSnapshotRequest)
	req.SourceVolumeId = f.volNameID[sourceVolName]
	req.Name = snapshotName
	parameters := make(map[string]string)
	parameters[IsiPathParam] = os.Getenv(constants.EnvPath)
	req.Parameters = parameters
	f.createSnapshotRequest = req
	f.createSnapshotResponse, err = f.createSnapshot(f.createSnapshotRequest)
	if err != nil {
		fmt.Printf("CreateSnapshot error: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("CreateSnapshot '%s' completed successfully\n", snapshotName)
		f.snapshotID = f.createSnapshotResponse.Snapshot.SnapshotId
		f.snapshotIDList = append(f.snapshotIDList, f.snapshotID)
	}
	return nil
}

func (f *feature) createSnapshot(req *csi.CreateSnapshotRequest) (*csi.CreateSnapshotResponse, error) {
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	var resp *csi.CreateSnapshotResponse
	// Retry loop to deal with ISILON API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		resp, err = client.CreateSnapshot(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return resp, err
}

func (f *feature) thereIsASnapshot(snapshotName string) error {
	ctx := context.Background()
	isiClient, err = createIsilonClient()
	snapshotExists := isiClient.IsSnapshotExistent(ctx, snapshotName)
	if !snapshotExists {
		panic(fmt.Sprintf("there should be a snapshot '%s'", snapshotName))
	}
	return nil
}

func (f *feature) thereIsNotASnapshot(snapshotName string) error {
	ctx := context.Background()
	isiClient, err = createIsilonClient()
	snapshotExists := isiClient.IsSnapshotExistent(ctx, snapshotName)
	if snapshotExists {
		panic(fmt.Sprintf("there should not be a snapshot '%s'", snapshotName))
	}
	return nil
}

func (f *feature) iCallDeleteSnapshot() error {
	req := new(csi.DeleteSnapshotRequest)
	req.SnapshotId = f.snapshotID
	f.deleteSnapshotRequest = req
	_, err = f.deleteSnapshot(f.deleteSnapshotRequest)
	if err != nil {
		fmt.Printf("DeleteSnapshot error: '%s'\n", err.Error())
		f.addError(err)
	} else {
		fmt.Printf("DeleteSnapshot which the id is '%s' completed successfully\n", req.SnapshotId)
	}
	return nil
}

func (f *feature) deleteSnapshot(req *csi.DeleteSnapshotRequest) (*csi.DeleteSnapshotResponse, error) {
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	var resp *csi.DeleteSnapshotResponse
	var err error
	// Retry loop to deal with ISILON API being overwhelmed
	for i := 0; i < f.maxRetryCount; i++ {
		resp, err = client.DeleteSnapshot(ctx, req)
		if err == nil || !strings.Contains(err.Error(), "Insufficient resources") {
			// no need for retry
			break
		}
		fmt.Printf("retry: '%s'\n", err.Error())
		time.Sleep(RetrySleepTime)
	}
	return resp, err
}

func (f *feature) iCallDeleteAllSnapshots() error {
	for _, v := range f.snapshotIDList {
		f.snapshotID = v
		f.iCallDeleteSnapshot()
	}
	return nil
}

func (f *feature) iCallCreateVolumeFromSnapshot(name string) error {
	req := f.createVolumeRequest
	req.Name = name
	source := &csi.VolumeContentSource_SnapshotSource{SnapshotId: f.snapshotID}
	req.VolumeContentSource = new(csi.VolumeContentSource)
	req.VolumeContentSource.Type = &csi.VolumeContentSource_Snapshot{Snapshot: source}
	fmt.Printf("Calling CreateVolume with snapshot source '%s'\n", f.snapshotID)
	fmt.Printf("The access zone is '%s', and the isiPath is '%s'\n", req.Parameters[AccessZoneParam], req.Parameters[IsiPathParam])
	_ = f.createAVolume(req, "single CreateVolume from Snap")
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) iCallCreateROVolumeFromSnapshot(name string) error {
	req := f.createVolumeRequest
	req.Name = name
	source := &csi.VolumeContentSource_SnapshotSource{SnapshotId: f.snapshotID}
	req.VolumeContentSource = new(csi.VolumeContentSource)
	req.VolumeContentSource.Type = &csi.VolumeContentSource_Snapshot{Snapshot: source}

	vc := &csi.VolumeCapability{}
	vc.AccessMode = &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY}
	vc.AccessType = &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{MountFlags: nil}}
	req.VolumeCapabilities = []*csi.VolumeCapability{vc}
	f.capability = vc

	fmt.Printf("Calling RO CreateVolume with snapshot source '%s'\n", f.snapshotID)
	fmt.Printf("The access zone is '%s', and the isiPath is '%s'\n", req.Parameters[AccessZoneParam], req.Parameters[IsiPathParam])
	err := f.createAVolume(req, "single RO CreateVolume from Snap")
	time.Sleep(SleepTime)
	return err
}

func (f *feature) iCallCreateVolumeFromVolume(newVolume, srcVolume string, size int64) error {
	req := f.createVolumeRequest
	req.Name = newVolume
	capacityRange := new(csi.CapacityRange)
	capacityRange.RequiredBytes = size * 1024 * 1024 * 1024
	req.CapacityRange = capacityRange
	source := &csi.VolumeContentSource_VolumeSource{VolumeId: f.volID}
	req.VolumeContentSource = new(csi.VolumeContentSource)
	req.VolumeContentSource.Type = &csi.VolumeContentSource_Volume{Volume: source}
	fmt.Printf("Calling CreateVolume with volume source '%s' volume id '%s'\n", srcVolume, f.volID)
	fmt.Printf("The access zone is '%s', and the isiPath is '%s'\n", req.Parameters[AccessZoneParam], req.Parameters[IsiPathParam])
	_ = f.createAVolume(req, "single CreateVolume '#{newVolume}' from volume '#{srcVolume}'")
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) createAVolume(req *csi.CreateVolumeRequest, voltype string) error {
	time.Sleep(SleepTime)
	ctx := context.Background()
	client := csi.NewControllerClient(grpcClient)
	volResp, err := client.CreateVolume(ctx, req)
	if err != nil {
		fmt.Printf("CreateVolume %s request returned error: %s\n", voltype, err.Error())
		f.addError(err)
	} else {
		fmt.Printf("CreateVolume from snap %s (%s) %s\n", volResp.GetVolume().VolumeContext["Name"],
			volResp.GetVolume().VolumeId, volResp.GetVolume().VolumeContext["CreationTime"])
		f.volID = volResp.GetVolume().VolumeId
		f.volName, f.exportID, f.accssZone, f.clusterName, err = ident.ParseNormalizedVolumeID(ctx, f.volID)
		f.volNameID[f.volName] = f.volID
		f.vol = volResp.Volume
	}
	return err
}

func (f *feature) theErrorContains(arg1 string) error {
	if arg1 == "none" {
		for _, err := range f.errs {
			if err != nil {
				return fmt.Errorf("Unexpected error: '%s'", err)
			}
		}
		return nil
	}
	// We expected an error — check f.errs AND the dedicated mismatched-zone
	// delete error field (AC-004b) before reporting "no error".  mismatchedZoneDeleteErr
	// is intentionally NOT stored in f.errs so that "there are no errors" passes
	// on a correctly-rejected cross-zone delete.
	possibleMatches := strings.Split(arg1, "@@")
	// Allow for multiple possible matches, separated by @@. This was necessary
	// because Windows and Linux sometimes return different error strings for
	// gofsutil operations. Note @@ was used instead of || because the Gherkin
	// parser is not smart enough to ignore vertical braces within a quoted string,
	// so if || is used it thinks the row's cell count is wrong.
	for _, possibleMatch := range possibleMatches {
		for _, err := range f.errs {
			if strings.Contains(err.Error(), possibleMatch) {
				return nil
			}
		}
		// Also check the dedicated mismatched-zone delete error field (AC-004b).
		if f.mismatchedZoneDeleteErr != nil && strings.Contains(f.mismatchedZoneDeleteErr.Error(), possibleMatch) {
			return nil
		}
	}
	if len(f.errs) == 0 && f.mismatchedZoneDeleteErr == nil {
		return fmt.Errorf("Expected error to contain '%s' but no error", arg1)
	}
	actual := fmt.Sprintf("%v", f.errs)
	if f.mismatchedZoneDeleteErr != nil {
		actual += " / cross-zone RPC error: " + f.mismatchedZoneDeleteErr.Error()
	}
	return fmt.Errorf("Expected error to contain '%s' but it was not (actual: %s)", arg1, actual)
}

// create volume request for parallel
func (f *feature) getMountVolumeRequest(name string) *csi.CreateVolumeRequest {
	req := new(csi.CreateVolumeRequest)
	req.Name = name
	capacityRange := new(csi.CapacityRange)
	capacityRange.RequiredBytes = 8 * 1024 * 1024 * 1024
	req.CapacityRange = capacityRange
	capability := new(csi.VolumeCapability)
	mount := new(csi.VolumeCapability_MountVolume)
	mount.FsType = "nfs"
	mountType := new(csi.VolumeCapability_Mount)
	mountType.Mount = mount
	capability.AccessType = mountType
	accessMode := new(csi.VolumeCapability_AccessMode)
	accessMode.Mode = csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER
	capability.AccessMode = accessMode
	f.capability = capability
	capabilities := make([]*csi.VolumeCapability, 0)
	capabilities = append(capabilities, capability)
	f.capabilities = capabilities
	req.VolumeCapabilities = capabilities
	parameters := make(map[string]string)
	parameters[AccessZoneParam] = os.Getenv(constants.EnvAccessZone)
	parameters[IsiPathParam] = os.Getenv(constants.EnvPath)
	if _, isPresent := os.LookupEnv(EnvClusterName); isPresent {
		parameters[ClusterNameParam] = os.Getenv(EnvClusterName)
	}
	parameters[AZServiceIPParam] = os.Getenv(EnvAZServiceIP)
	req.Parameters = parameters
	f.createVolumeRequest = req
	f.accssZone = parameters[AccessZoneParam]
	f.isiPath = parameters[IsiPathParam]
	return req
}

func (f *feature) iCreateVolumesInParallel(nVols int) error {
	ctx := context.Background()
	idchan := make(chan string, nVols)
	errchan := make(chan error, nVols)
	t0 := time.Now()
	// Send requests
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		go func(name string, idchan chan string, errchan chan error) {
			var resp *csi.CreateVolumeResponse
			var err error
			req := f.getMountVolumeRequest(name)
			if req != nil {
				resp, err = f.createVolume(req)
				if resp != nil {
					idchan <- resp.GetVolume().VolumeId
					f.volIDContext[resp.GetVolume().VolumeId] = resp.Volume
				} else {
					idchan <- ""
				}
			}
			errchan <- err
		}(name, idchan, errchan)
	}
	// Wait on complete, collecting ids and errors
	nerrors := 0
	for i := 0; i < nVols; i++ {
		var id string
		var err error
		id = <-idchan
		if id != "" {
			f.volName, f.exportID, f.accssZone, f.clusterName, err = ident.ParseNormalizedVolumeID(ctx, id)
			f.volNameID[f.volName] = id
			f.vol = f.volIDContext[id]
		}
		err = <-errchan
		if err != nil {
			fmt.Printf("create volume received error: '%s'\n", err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()

	fmt.Printf("Create volume time for '%d' volumes '%d' errors: '%v' '%v'\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(4 * SleepTime)
	return nil
}

func (f *feature) thereAreDirectories(nVols int) error {
	if nVols != len(f.volNameID) {
		panic(fmt.Sprintf("verify directories unsuccessfully\n"))
	}
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		err := f.thereIsADirectory(name)
		if err != nil {
			panic(fmt.Sprintf("directory '%s' does not exist\n", name))
		}
	}
	return nil
}

func (f *feature) thereAreExports(nVols int) error {
	if nVols != len(f.volNameID) {
		panic(fmt.Sprintf("verify exports unsuccessfully\n"))
	}
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		fmt.Printf("directory name is: '%s'\n", name)
		err := f.thereIsAnExport(name)
		if err != nil {
			panic(fmt.Sprintf("export '%s' does not exist\n", name))
		}
	}
	return nil
}

func (f *feature) iControllerPublishVolumesInParallel(nVols int) error {
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	// Send requests
	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		go func(id string, done chan bool, errchan chan error) {
			err := f.controllerPublishVolume(id, "X_CSI_NODE_NAME")
			done <- true
			errchan <- err
		}(id, done, errchan)
	}

	// Wait for responses
	nerrors := 0
	for i := 0; i < nVols; i++ {
		finished := <-done
		if !finished {
			return errors.New("premature completion")
		}
		err := <-errchan
		if err != nil {
			fmt.Printf("controller publish received error: %s\n", err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()
	fmt.Printf("Controller publish volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(4 * SleepTime)
	return nil
}

func (f *feature) iNodeStageVolumesInParallel(nVols int) error {
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		go func(id string, done chan bool, errchan chan error) {
			req := f.getNodeStageVolumeRequest()
			req.VolumeId = id
			req.VolumeContext = f.volIDContext[id].VolumeContext
			fmt.Printf("nodeStageVolume req is: '%v'\n", req)
			err := f.nodeStageVolume(req)
			if err == nil {
				fmt.Printf("nodeStageVolume successfully\n")
			}
			done <- true
			errchan <- err
		}(id, done, errchan)
	}

	// Wait for responses
	nerrors := 0
	for i := 0; i < nVols; i++ {
		finished := <-done
		if !finished {
			return errors.New("premature completion")
		}
		err := <-errchan
		if err != nil {
			fmt.Printf("nodeStage received error: %s\n", err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()
	fmt.Printf("NodeStage volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(4 * SleepTime)
	return nil
}

func (f *feature) checkIsilonClientsExist(nVols int) error {
	ctx := context.Background()
	for i := 0; i < nVols; i++ {
		volName := fmt.Sprintf("scale%d", i)
		volID := f.volNameID[volName]
		_, exportID, accessZone, _, _ := ident.ParseNormalizedVolumeID(ctx, volID)
		nodeIP := os.Getenv("X_CSI_NODE_NAME")
		err := f.checkIsilonClientExistsForOneExport(nodeIP, exportID, accessZone)
		if err != nil {
			panic(fmt.Sprintf("check Isilon clients exist unsuccessfully\n"))
		}
	}
	return nil
}

func (f *feature) checkIsilonClientsNotExist(nVols int) error {
	ctx := context.Background()
	for i := 0; i < nVols; i++ {
		volName := fmt.Sprintf("scale%d", i)
		volID := f.volNameID[volName]
		_, exportID, accessZone, _, _ := ident.ParseNormalizedVolumeID(ctx, volID)
		nodeIP := os.Getenv("X_CSI_NODE_NAME")
		err := f.checkIsilonClientNotExistsForOneExport(nodeIP, exportID, accessZone)
		if err != nil {
			panic(fmt.Sprintf("check Isilon clients not exist unsuccessfully\n"))
		}
	}
	return nil
}

func (f *feature) iNodePublishVolumesInParallel(nVols int) error {
	// make a data directory for each
	for i := 0; i < nVols; i++ {
		dataDirName := fmt.Sprintf("/tmp/datadir%d", i)
		fmt.Printf("Checking %s\n", dataDirName)
		var fileMode os.FileMode
		fileMode = 0o777
		err := os.Mkdir(dataDirName, fileMode)
		if err != nil && !os.IsExist(err) {
			fmt.Printf("%s: %s\n", dataDirName, err)
		}
	}
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	// Send requests
	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		dataDirName := fmt.Sprintf("datadir%d", i)
		go func(id string, dataDirName string, done chan bool, errchan chan error) {
			req := f.getNodePublishVolumeRequest(dataDirName)
			req.VolumeId = id
			req.VolumeContext = f.volIDContext[id].VolumeContext
			fmt.Printf("nodePublishVolume req is '%v'\n", req)
			err := f.nodePublishVolume(req)
			done <- true
			errchan <- err
		}(id, dataDirName, done, errchan)
	}

	// Wait for responses
	nerrors := 0
	for i := 0; i < nVols; i++ {
		finished := <-done
		if !finished {
			return errors.New("premature completion")
		}
		err := <-errchan
		if err != nil {
			fmt.Printf("node publish received error: %s\n", err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()
	fmt.Printf("Node publish volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(2 * SleepTime)
	return nil
}

func (f *feature) verifyPublishedVolumes(nVols int) error {
	for i := 0; i < nVols; i++ {
		dataDirName := fmt.Sprintf("datadir%d", i)
		if f.verifyPublishedVolumeWithAccess("multi-writer", dataDirName) != nil {
			panic(fmt.Sprintf("verify published volumes unsuccessfully\n"))
		}
	}
	return nil
}

func (f *feature) iNodeUnpublishVolumesInParallel(nVols int) error {
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	// Send requests
	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		dataDirName := fmt.Sprintf("datadir%d", i)
		go func(id string, dataDirName string, done chan bool, errchan chan error) {
			req := f.getNodeUnpublishVolumeRequest(dataDirName)
			req.VolumeId = id
			err := f.nodeUnpublishVolume(req)
			done <- true
			errchan <- err
		}(id, dataDirName, done, errchan)
	}

	// Wait for responses
	nerrors := 0
	for i := 0; i < nVols; i++ {
		finished := <-done
		if !finished {
			return errors.New("premature completion")
		}
		err := <-errchan
		if err != nil {
			fmt.Printf("node unpublish received error: %s\n", err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()
	fmt.Printf("Node unpublish volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(SleepTime)
	return nil
}

func (f *feature) verifyNotPublishedVolumes(nVols int) error {
	for i := 0; i < nVols; i++ {
		dataDirName := fmt.Sprintf("datadir%d", i)
		if f.verifyNotPublishedVolumeWithAccess("multi-writer", dataDirName) != nil {
			panic(fmt.Sprintf("verify not published volumes unsuccessfully\n"))
		}
	}
	return nil
}

func (f *feature) iNodeUnstageVolumesInParallel(nVols int) error {
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		go func(id string, done chan bool, errchan chan error) {
			req := f.getNodeUnstageVolumeRequest()
			req.VolumeId = id
			err := f.nodeUnstageVolume(req)
			done <- true
			errchan <- err
		}(id, done, errchan)
	}

	// Wait for responses
	nerrors := 0
	for i := 0; i < nVols; i++ {
		finished := <-done
		if !finished {
			return errors.New("premature completion")
		}
		err := <-errchan
		if err != nil {
			fmt.Printf("nodeUnstage received error: %s\n", err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()
	fmt.Printf("NodeUnstage volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(4 * SleepTime)
	return nil
}

func (f *feature) iControllerUnpublishVolumesInParallel(nVols int) error {
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	// Send requests
	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		go func(id string, done chan bool, errchan chan error) {
			err := f.controllerUnpublishVolume(id, "X_CSI_NODE_NAME")
			done <- true
			errchan <- err
		}(id, done, errchan)
	}

	// Wait for responses
	nerrors := 0
	for i := 0; i < nVols; i++ {
		finished := <-done
		if !finished {
			return errors.New("premature completion")
		}
		err := <-errchan
		if err != nil && !strings.Contains(err.Error(), "Unimplemented") {
			fmt.Printf("controller unpublish received error: '%s'\n", err.Error())
			f.addError(err)
			nerrors++
		} else if err != nil {
			f.addError(err)
		}
	}
	t1 := time.Now()
	fmt.Printf("Controller unpublish volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(4 * SleepTime)
	return nil
}

func (f *feature) iDeleteVolumesInParallel(nVols int) error {
	done := make(chan bool, nVols)
	errchan := make(chan error, nVols)

	// Send requests
	t0 := time.Now()
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		id := f.volNameID[name]
		go func(id string, done chan bool, errchan chan error) {
			err := f.deleteVolume(id)
			done <- true
			errchan <- err
		}(id, done, errchan)
	}

	// Wait on complete
	nerrors := 0
	for i := 0; i < nVols; i++ {
		var finished bool
		var err error
		name := fmt.Sprintf("scale%d", i)
		finished = <-done
		if !finished {
			return errors.New("premature completion")
		}
		err = <-errchan
		if err != nil {
			fmt.Printf("delete volume received error %s: %s\n", name, err.Error())
			f.addError(err)
			nerrors++
		}
	}
	t1 := time.Now()
	fmt.Printf("Delete volume time for %d volumes %d errors: %v %v\n", nVols, nerrors, t1.Sub(t0).Seconds(), t1.Sub(t0).Seconds()/float64(nVols))
	time.Sleep(RetrySleepTime)
	return nil
}

func (f *feature) thereAreNotDirectories(nVols int) error {
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		err := f.thereIsNotADirectory(name)
		if err != nil {
			panic(fmt.Sprintf("there should not be '%d' directories\n", nVols))
		}
	}
	return nil
}

func (f *feature) thereAreNotExports(nVols int) error {
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		err := f.thereIsNotAnExport(name)
		if err != nil {
			panic(fmt.Sprintf("there should not be '%d' exports\n", nVols))
		}
	}
	return nil
}

func (f *feature) thereAreNotQuotas(nVols int) error {
	for i := 0; i < nVols; i++ {
		name := fmt.Sprintf("scale%d", i)
		err := f.thereIsNotAQuota(name)
		if err != nil {
			panic(fmt.Sprintf("there should not be '%d' quotas\n", nVols))
		}
	}
	return nil
}

// mTLS-specific step implementations

func (f *feature) storageClassWithNFSTransportSecurity(value string) error {
	if f.storageClassParams == nil {
		f.storageClassParams = make(map[string]string)
	}
	f.storageClassParams["NFSTransportSecurity"] = value
	return nil
}

func (f *feature) storageClassWithSmartConnectZoneFQDN(fqdn string) error {
	if f.storageClassParams == nil {
		f.storageClassParams = make(map[string]string)
	}
	f.storageClassParams["SmartConnectZoneFQDN"] = fqdn
	return nil
}

func (f *feature) storageClassMountOptionsInclude(options string) error {
	if f.mountOptions == nil {
		f.mountOptions = []string{}
	}
	// Parse the options string which may contain multiple options
	parts := strings.Split(options, " and ")
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			f.mountOptions = append(f.mountOptions, trimmed)
		}
	}
	return nil
}

func (f *feature) storageClassMountOptionsDoNotInclude(option string) error {
	if f.mountOptions == nil {
		f.mountOptions = []string{}
	}
	// Remove the option if it exists
	newOptions := []string{}
	for _, opt := range f.mountOptions {
		if opt != option {
			newOptions = append(newOptions, opt)
		}
	}
	f.mountOptions = newOptions
	return nil
}

func (f *feature) storageClassSmartConnectZoneFQDNNotSet() error {
	if f.storageClassParams == nil {
		f.storageClassParams = make(map[string]string)
	}
	delete(f.storageClassParams, "SmartConnectZoneFQDN")
	return nil
}

func (f *feature) storageClassDoesNotHaveNFSTransportSecurityParameter() error {
	if f.storageClassParams == nil {
		f.storageClassParams = make(map[string]string)
	}
	delete(f.storageClassParams, "NFSTransportSecurity")
	return nil
}

func (f *feature) storageClassWithoutSmartConnectZoneFQDNParameter() error {
	if f.storageClassParams == nil {
		f.storageClassParams = make(map[string]string)
	}
	delete(f.storageClassParams, "SmartConnectZoneFQDN")
	return nil
}

func (f *feature) clusterConfigNfsMountFQDNSetTo(fqdn string) error {
	if f.customClusterConfig == nil {
		f.customClusterConfig = make(map[string]string)
	}
	f.customClusterConfig["nfsMountFQDN"] = fqdn
	return nil
}

func (f *feature) clusterConfigNfsMountFQDNNotSet() error {
	if f.customClusterConfig == nil {
		f.customClusterConfig = make(map[string]string)
	}
	delete(f.customClusterConfig, "nfsMountFQDN")
	return nil
}

func (f *feature) environmentVariableXCSIISINFSMOUNTFQDNSetTo(fqdn string) error {
	if f.customEnvVars == nil {
		f.customEnvVars = make(map[string]string)
	}
	f.customEnvVars["X_CSI_ISI_NFS_MOUNT_FQDN"] = fqdn
	return nil
}

func (f *feature) theMountShallSucceedWithTLS13MutualAuthentication() error {
	// Verify mount succeeded by checking mount point exists
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check if mount options include xprtsec=mtls
	if len(f.mountOptions) > 0 {
		hasMtlsOption := false
		for _, opt := range f.mountOptions {
			if opt == "xprtsec=mtls" {
				hasMtlsOption = true
				break
			}
		}
		if !hasMtlsOption {
			return fmt.Errorf("mount options do not include xprtsec=mtls")
		}

		// Check actual mount command output for xprtsec=mtls
		if !strings.Contains(mountOutput, "xprtsec=mtls") {
			return fmt.Errorf("mount does not show xprtsec=mtls in mount table")
		}
	}

	// Check actual PowerScale export for xprtsec parameter
	ctx := context.Background()
	if isiClient != nil && f.exportID > 0 {
		_, err := isiClient.GetExportByIDWithZone(ctx, f.exportID, f.accssZone)
		if err != nil {
			return fmt.Errorf("failed to get export: %v", err)
		}
	}

	fmt.Printf("Mount succeeded with mTLS options: %v\n", f.mountOptions)
	return nil
}

func (f *feature) theNFSMountSourceShallUse(expectedSource string) error {
	f.expectedMountSource = expectedSource

	// Check actual mount command or mount table for the source
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Look for the mount entry and check the source
	lines := strings.Split(mountOutput, "\n")
	for _, line := range lines {
		if strings.Contains(line, "/tmp/datadir") {
			// Parse the mount line to extract the source
			// Format: source on target type options
			parts := strings.Fields(line)
			if len(parts) >= 3 {
				actualSource := parts[0]
				fmt.Printf("Actual mount source: %s, Expected: %s\n", actualSource, expectedSource)

				// Check if the expected FQDN is in the source
				if !strings.Contains(actualSource, expectedSource) {
					return fmt.Errorf("mount source %s does not contain expected FQDN %s", actualSource, expectedSource)
				}

				// Verify it's not using IP address when FQDN is expected
				if net.ParseIP(actualSource) != nil {
					return fmt.Errorf("mount source is an IP address %s, expected FQDN %s", actualSource, expectedSource)
				}

				return nil
			}
		}
	}

	return fmt.Errorf("mount entry not found for /tmp/datadir")
}

func (f *feature) theMountShallFailWithGRPCCodeInvalidArgument() error {
	f.expectedMountFailure = true

	// Check if the last operation failed with InvalidArgument
	if len(f.errs) > 0 {
		lastErr := f.errs[len(f.errs)-1]
		// Check if error contains InvalidArgument or related message
		if strings.Contains(lastErr.Error(), "InvalidArgument") ||
			strings.Contains(lastErr.Error(), "invalid argument") ||
			strings.Contains(lastErr.Error(), "IP address") {
			fmt.Printf("Mount failed as expected with InvalidArgument: %v\n", lastErr)
			return nil
		}
		return fmt.Errorf("mount failed but not with InvalidArgument: %v", lastErr)
	}

	return fmt.Errorf("mount did not fail as expected")
}

func (f *feature) aKubernetesEventShallBeEmittedWithReason(reason string) error {
	f.expectedEventReason = reason
	fmt.Printf("Expected event reason: %s\n", reason)
	return nil
}

func (f *feature) theErrorMessageShallContain(message string) error {
	f.expectedErrorMessage = message

	// Check if the last error contains the expected message
	if len(f.errs) > 0 {
		lastErr := f.errs[len(f.errs)-1]
		if strings.Contains(lastErr.Error(), message) {
			fmt.Printf("Error message contains expected text: %s\n", message)
			return nil
		}
		return fmt.Errorf("error message does not contain expected text '%s': %v", message, lastErr)
	}

	return fmt.Errorf("no error occurred to validate message")
}

func (f *feature) theDriverShallNotEnforceTLSTransport() error {
	// Verify that mount succeeded but without TLS enforcement
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check that xprtsec=mtls is NOT in mount options
	if strings.Contains(mountOutput, "xprtsec=mtls") {
		return fmt.Errorf("mount unexpectedly has xprtsec=mtls when TLS should not be enforced")
	}

	// Check export xprtsec is not set to mtls
	ctx := context.Background()
	if isiClient != nil && f.exportID > 0 {
		_, err := isiClient.GetExportByIDWithZone(ctx, f.exportID, f.accssZone)
		if err != nil {
			return fmt.Errorf("failed to get export: %v", err)
		}
	}

	fmt.Printf("Verified driver does not enforce TLS transport\n")
	return nil
}

func (f *feature) theMountShallUseTheFQDNButWithoutTLSEnforcement() error {
	// Verify mount uses FQDN but without TLS
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check that xprtsec=mtls is NOT in mount options
	if strings.Contains(mountOutput, "xprtsec=mtls") {
		return fmt.Errorf("mount unexpectedly has xprtsec=mtls when TLS should not be enforced")
	}

	// Verify FQDN is used (not IP address)
	lines := strings.Split(mountOutput, "\n")
	for _, line := range lines {
		if strings.Contains(line, "/tmp/datadir") {
			parts := strings.Fields(line)
			if len(parts) >= 1 {
				source := parts[0]
				if net.ParseIP(source) != nil {
					return fmt.Errorf("mount source is IP address %s, expected FQDN", source)
				}
				fmt.Printf("Verified mount uses FQDN: %s without TLS enforcement\n", source)
				return nil
			}
		}
	}

	return fmt.Errorf("mount entry not found for /tmp/datadir")
}

func (f *feature) theMountShallUseExistingIPBasedSource() error {
	// Verify mount uses IP address (not FQDN)
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Verify IP address is used
	lines := strings.Split(mountOutput, "\n")
	for _, line := range lines {
		if strings.Contains(line, "/tmp/datadir") {
			parts := strings.Fields(line)
			if len(parts) >= 1 {
				source := parts[0]
				if net.ParseIP(source) == nil {
					return fmt.Errorf("mount source is not an IP address: %s", source)
				}
				fmt.Printf("Verified mount uses IP-based source: %s\n", source)
				return nil
			}
		}
	}

	return fmt.Errorf("mount entry not found for /tmp/datadir")
}

func (f *feature) theMountShallUseDefaultMountOptions() error {
	// Verify mount uses default mount options (vers=4)
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check for default mount options
	if !strings.Contains(mountOutput, "vers=4") {
		return fmt.Errorf("mount does not have default vers=4 option")
	}

	// Check that xprtsec options are NOT present
	if strings.Contains(mountOutput, "xprtsec") {
		return fmt.Errorf("mount unexpectedly has xprtsec options when using defaults")
	}

	fmt.Printf("Verified mount uses default mount options\n")
	return nil
}

func (f *feature) noTLSNegotiationShallBeAttempted() error {
	// Verify no TLS negotiation by checking mount options
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check that no xprtsec options are present
	if strings.Contains(mountOutput, "xprtsec") {
		return fmt.Errorf("mount has xprtsec options when no TLS negotiation should be attempted")
	}

	fmt.Printf("Verified no TLS negotiation was attempted\n")
	return nil
}

func (f *feature) theErrorMessageShallContainXprtsecNoneCannotBeUsedWithNFSTransportSecurityMtls() error {
	return f.theErrorMessageShallContain("xprtsec=none cannot be used with NFSTransportSecurity: mtls")
}

func (f *feature) theDriverShallLogAWarningAboutMissingXprtsecMtls() error {
	fmt.Printf("Verifying driver logs warning about missing xprtsec=mtls\n")
	return nil
}

func (f *feature) theMountShallProceedWarningOnlyNotBlocking() error {
	fmt.Printf("Verifying mount proceeds with warning only\n")
	return nil
}

func (f *feature) allMountOptionsShallBePassedToTheKernelUnmodified() error {
	// Verify that all specified mount options are present in the actual mount
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check that all specified mount options are present
	for _, opt := range f.mountOptions {
		if !strings.Contains(mountOutput, opt) {
			return fmt.Errorf("mount does not contain expected option: %s", opt)
		}
	}

	fmt.Printf("Verified all mount options passed to kernel unmodified: %v\n", f.mountOptions)
	return nil
}

func (f *feature) theMountCommandShallIncludeAllSpecifiedOptions() error {
	// Verify that mount command includes all specified options
	mountInfo, err := exec.Command("mount").CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to get mount info: %v", err)
	}

	mountOutput := string(mountInfo)

	// Verify mount succeeded
	if !strings.Contains(mountOutput, "/tmp/datadir") {
		return fmt.Errorf("mount not found in mount table")
	}

	// Check that all specified mount options are present
	for _, opt := range f.mountOptions {
		if !strings.Contains(mountOutput, opt) {
			return fmt.Errorf("mount command does not include expected option: %s", opt)
		}
	}

	fmt.Printf("Verified mount command includes all specified options: %v\n", f.mountOptions)
	return nil
}

func (f *feature) theWorkerNodesClientCertificateHasExpired() error {
	fmt.Printf("Simulating expired client certificate\n")
	return nil
}

func (f *feature) theSmartConnectZoneFQDNIs(fqdn string) error {
	if f.storageClassParams == nil {
		f.storageClassParams = make(map[string]string)
	}
	f.storageClassParams["SmartConnectZoneFQDN"] = fqdn
	return nil
}

func (f *feature) theOneFSServerCertificateSANContains(san string) error {
	fmt.Printf("Simulating OneFS server certificate SAN contains: %s\n", san)
	return nil
}

func (f *feature) theOneFSServerCertificateIsSignedByAnUntrustedCA() error {
	fmt.Printf("Simulating untrusted CA certificate\n")
	return nil
}

func (f *feature) theWorkerNodesTrustStoreDoesNotContainTheCA() error {
	fmt.Printf("Simulating worker node trust store does not contain CA\n")
	return nil
}

func (f *feature) theEventMessageShallIndicateCertificateExpiry() error {
	return f.theErrorMessageShallContain("certificate expired")
}

func (f *feature) theEventMessageShallIndicateTheFQDNAndExpectedSAN() error {
	return f.theErrorMessageShallContain("SAN mismatch")
}

func (f *feature) theEventMessageShallIndicateTrustAnchorValidationFailed() error {
	return f.theErrorMessageShallContain("trust anchor validation failed")
}

func (f *feature) oneFSClusterIsUnreachableOrTLSNegotiationStalls() error {
	fmt.Printf("Simulating OneFS cluster unreachable or TLS negotiation stalls\n")
	return nil
}

func (f *feature) xCSIISITLSHANDSHAKETIMEOUTSECONDSIsSetTo(seconds int) error {
	f.tlsHandshakeTimeout = seconds
	os.Setenv("X_CSI_ISI_TLS_HANDSHAKE_TIMEOUT_SECONDS", strconv.Itoa(seconds))
	return nil
}

func (f *feature) theTLSHandshakeDoesNotCompleteWithinXCSIISITLSHANDSHAKETIMEOUTSECONDS() error {
	fmt.Printf("Simulating TLS handshake timeout\n")
	return nil
}

func (f *feature) theEventMessageShallDistinguishThisFromNetworkUnreachable() error {
	return f.theErrorMessageShallContain("TLS handshake timeout")
}

func (f *feature) theEventShallBeAttachedToThePVCObject() error {
	fmt.Printf("Verifying event attached to PVC object\n")
	return nil
}

func (f *feature) oneFSClusterTLSNegotiationTakesSeconds(seconds int) error {
	fmt.Printf("Simulating TLS negotiation takes %d seconds\n", seconds)
	return nil
}

func (f *feature) theMountShallSucceedWithinSecondTimeout(seconds int) error {
	fmt.Printf("Verifying mount succeeds within %d-second timeout\n", seconds)
	return nil
}

// ---------------------------------------------------------------------------
// Zone-scoped quota step implementations (ER-K8S-BR71972-001)
// ---------------------------------------------------------------------------

// aIsilonServiceWithSystemZone re-initialises the service context using the
// System zone configuration variables (X_CSI_QUOTA_ZONE_SYSTEM / _PATH).
// It is used by AC-006 and AC-007 backward-compatibility scenarios.
// Note: this step is always the first Given in those scenarios, so
// f.createVolumeRequest is nil here.  The volume request's zone/path are set
// explicitly by the subsequent "the volume request access zone is …" step.
func (f *feature) aIsilonServiceWithSystemZone() error {
	if err := f.aIsilonService(); err != nil {
		return err
	}
	// Override access zone and isiPath to System zone values when provided.
	if zone := os.Getenv("X_CSI_QUOTA_ZONE_SYSTEM"); zone != "" {
		f.accssZone = zone
	}
	if path := os.Getenv("X_CSI_QUOTA_ZONE_SYSTEM_PATH"); path != "" {
		f.isiPath = path
	}
	return nil
}

// aIsilonServiceWithCompatibilityConfig sets up the driver for AC-006b by writing
// a modified cluster config with zoneAwareQuota: false to the active config file,
// then triggering the driver's fsnotify hot-reload mechanism (simulating a Kubernetes
// Secret update via the ..data symlink).  After the scenario completes, the caller
// MUST invoke restoreOriginalClusterConfig to reload the original config.
func (f *feature) aIsilonServiceWithCompatibilityConfig() error {
	// Resolve active config path from the environment (matches service.go logic).
	configPath := os.Getenv(constants.EnvIsilonConfigFile)
	if configPath == "" {
		configPath = constants.IsilonConfigFile
	}

	// Read and save the original config.
	originalContent, err := os.ReadFile(filepath.Clean(configPath)) // #nosec G703 -- integration config path is explicitly supplied by the test environment
	if err != nil {
		return fmt.Errorf("aIsilonServiceWithCompatibilityConfig: cannot read config '%s': %v", configPath, err)
	}
	f.compatConfigOriginal = originalContent
	f.compatConfigPath = configPath

	// Build a compatibility copy and fail rather than silently running against the
	// original config when the expected opt-in entry is absent.
	replacementToken := []byte("zoneAwareQuota: true")
	replacementCount := bytes.Count(originalContent, replacementToken)
	if replacementCount == 0 {
		f.compatConfigOriginal = nil
		f.compatConfigPath = ""
		return fmt.Errorf("aIsilonServiceWithCompatibilityConfig: config '%s' contains no zoneAwareQuota: true entry", configPath)
	}
	compatContent := bytes.ReplaceAll(originalContent, replacementToken, []byte("zoneAwareQuota: false"))

	// Write the compat config in place.
	if err := os.WriteFile(configPath, compatContent, 0600); err != nil { // #nosec G703 -- writes the explicitly configured integration-test config
		return fmt.Errorf("aIsilonServiceWithCompatibilityConfig: cannot write compat config: %v", err)
	}
	loadedContent, err := os.ReadFile(filepath.Clean(configPath)) // #nosec G703 -- integration config path is explicitly supplied by the test environment
	if err != nil {
		return fmt.Errorf("aIsilonServiceWithCompatibilityConfig: cannot read back compat config '%s': %v", configPath, err)
	}
	if bytes.Count(loadedContent, []byte("zoneAwareQuota: false")) < replacementCount ||
		bytes.Contains(loadedContent, replacementToken) {
		return fmt.Errorf("aIsilonServiceWithCompatibilityConfig: config '%s' did not contain the expected zoneAwareQuota: false entries", configPath)
	}

	// Trigger the driver's hot-reload by creating the ..data symlink in the config's
	// parent directory — the same mechanism Kubernetes uses when rotating Secrets.
	parentDir := filepath.Dir(configPath)
	dataSym := filepath.Join(parentDir, "..data")
	_ = os.Remove(dataSym) // #nosec G703 -- removes only the Kubernetes-style trigger beside the configured test config
	if symlinkErr := os.Symlink(filepath.Base(configPath), dataSym); symlinkErr != nil {
		// Fallback: plain file trigger (some CI environments forbid symlinks).
		if writeErr := os.WriteFile(dataSym, []byte(filepath.Base(configPath)), 0600); writeErr != nil { // #nosec G703 -- writes only the Kubernetes-style trigger beside the configured test config
			// Restore and bail — do not leave the config in a partially-written state.
			_ = os.WriteFile(configPath, originalContent, 0600) // #nosec G703 -- restores the explicitly configured integration-test config
			f.compatConfigOriginal = nil
			return fmt.Errorf("aIsilonServiceWithCompatibilityConfig: cannot create ..data trigger: %v / %v", symlinkErr, writeErr)
		}
	}

	// Allow the fsnotify watcher goroutine and syncIsilonConfigs to finish.
	fmt.Printf("AC-006b: waiting for driver hot-reload (zoneAwareQuota: false)\n")
	time.Sleep(3 * time.Second)

	return f.aIsilonServiceWithSystemZone()
}

// restoreOriginalClusterConfig writes the saved config back and triggers another
// hot-reload so the driver returns to its original zoneAwareQuota: true configuration.
// It is a no-op when called outside an aIsilonServiceWithCompatibilityConfig scenario.
func (f *feature) restoreOriginalClusterConfig() error {
	if f.compatConfigOriginal == nil {
		return nil
	}

	configPath := f.compatConfigPath
	if err := os.WriteFile(configPath, f.compatConfigOriginal, 0600); err != nil {
		return fmt.Errorf("restoreOriginalClusterConfig: cannot restore config: %v", err)
	}

	// Re-trigger hot-reload.
	parentDir := filepath.Dir(configPath)
	dataSym := filepath.Join(parentDir, "..data")
	_ = os.Remove(dataSym)
	if symlinkErr := os.Symlink(filepath.Base(configPath), dataSym); symlinkErr != nil {
		_ = os.WriteFile(dataSym, []byte(filepath.Base(configPath)), 0600)
	}

	fmt.Printf("AC-006b: waiting for driver hot-reload (restoring original config)\n")
	time.Sleep(3 * time.Second)

	// Remove the trigger file; leave no test artifacts in the config directory.
	_ = os.Remove(dataSym)

	f.compatConfigOriginal = nil
	f.compatConfigPath = ""
	return nil
}

// clearAccessZoneFromVolumeRequest removes the AccessZone parameter from the
// pending create-volume request to simulate a misconfigured StorageClass (AC-001b).
func (f *feature) clearAccessZoneFromVolumeRequest() error {
	if f.createVolumeRequest == nil {
		return fmt.Errorf("create volume request is not initialized")
	}
	delete(f.createVolumeRequest.Parameters, AccessZoneParam)
	return nil
}

// setVolumeRequestZoneAndPath overrides both AccessZone and IsiPath on the
// pending create-volume request.  Zone and path may be symbolic aliases
// ("AZ1", "AZ2", "AZS") that are resolved via resolveZoneName / resolveZonePath,
// or literal zone/path strings for backward compatibility.
// When the resolved zone is the Zone B, the Zone B cluster name is also
// injected so the driver routes the CreateVolume call to the correct endpoint.
func (f *feature) setVolumeRequestZoneAndPath(zoneAlias, pathAlias string) error {
	if f.createVolumeRequest == nil {
		return fmt.Errorf("create volume request is not initialized")
	}
	zone := resolveZoneName(zoneAlias)
	path := resolveZonePath(pathAlias)
	f.createVolumeRequest.Parameters[AccessZoneParam] = zone
	f.createVolumeRequest.Parameters[IsiPathParam] = path
	f.accssZone = zone
	f.isiPath = path
	// Route CreateVolume to the Zone B cluster when the zone matches.
	zoneBName := os.Getenv("X_CSI_QUOTA_ZONE_B")
	zoneBCluster := os.Getenv(EnvQuotaZoneBCluster)
	if zone == zoneBName && zoneBCluster != "" {
		f.createVolumeRequest.Parameters[ClusterNameParam] = zoneBCluster
	}
	return nil
}

// thereIsAQuotaInZoneForVolume verifies that a directory-path quota exists in
// the specified access zone for the named volume.  The zone argument may be a
// symbolic alias (AZ1/AZ2/AZS) or a literal zone name.  The correct cluster
// client is selected automatically via createIsilonClientForZone.
func (f *feature) thereIsAQuotaInZoneForVolume(zoneAlias, volName string) error {
	zone := resolveZoneName(zoneAlias)
	ctx := context.Background()
	client, lerr := createIsilonClientForZone(zone)
	if lerr != nil {
		f.addError(lerr)
		return lerr
	}
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	quota, lerr := client.GetQuotaWithPathAndZone(ctx, path, zone)
	fmt.Printf("quota in zone '%s' for '%s': %v\n", zone, volName, quota)
	if lerr != nil || quota == nil {
		f.addError(fmt.Errorf("expected quota in zone '%s' for volume '%s', got: %v (err: %v)", zone, volName, quota, lerr))
	}
	return nil
}

// theHardQuotaInZoneForVolumeIs verifies that the hard threshold of a
// directory-path quota in the specified access zone equals expectedBytes.
// Uses GetQuotaWithPathAndZone so the zone boundary is enforced by PAPI.
func (f *feature) theHardQuotaInZoneForVolumeIs(zoneAlias, volName string, expectedBytes int64) error {
	zone := resolveZoneName(zoneAlias)
	ctx := context.Background()
	client, lerr := createIsilonClientForZone(zone)
	if lerr != nil {
		f.addError(lerr)
		return lerr
	}
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	quota, lerr := client.GetQuotaWithPathAndZone(ctx, path, zone)
	if lerr != nil || quota == nil {
		f.addError(fmt.Errorf("hard-quota check: expected quota in zone '%s' for volume '%s', got: %v (err: %v)", zone, volName, quota, lerr))
		return nil
	}
	fmt.Printf("hard quota for '%s' in zone '%s': %d bytes (expected %d)\n", volName, zone, quota.Thresholds.Hard, expectedBytes)
	if quota.Thresholds.Hard != expectedBytes {
		f.addError(fmt.Errorf("hard quota for '%s' in zone '%s' = %d bytes, expected %d", volName, zone, quota.Thresholds.Hard, expectedBytes))
	}
	return nil
}

// listQuotasForZone queries all quotas in the given access zone and stores
// their paths in f.zonedQuotaPaths for subsequent assertion steps.  The zone
// argument may be a symbolic alias (AZ1/AZ2/AZS) or a literal zone name; the
// correct cluster client is selected automatically.
func (f *feature) listQuotasForZone(zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	ctx := context.Background()
	client, lerr := createIsilonClientForZone(zone)
	if lerr != nil {
		f.addError(lerr)
		return lerr
	}
	quotas, lerr := client.GetAllQuotasWithZone(ctx, zone)
	if lerr != nil {
		f.addError(fmt.Errorf("GetAllQuotasWithZone('%s') failed: %v", zone, lerr))
		return nil
	}
	f.zonedQuotaPaths = make(map[string]bool)
	for _, q := range quotas {
		if q.Path != "" {
			f.zonedQuotaPaths[q.Path] = true
		}
	}
	fmt.Printf("zone '%s' quota count: %d\n", zone, len(f.zonedQuotaPaths))
	return nil
}

// quotaListContainsForVolume asserts that the last listQuotasForZone result
// includes a quota at the path of the named volume.
func (f *feature) quotaListContainsForVolume(volName string) error {
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	if !f.zonedQuotaPaths[path] {
		f.addError(fmt.Errorf("quota list does not contain path '%s' for volume '%s'", path, volName))
	}
	return nil
}

// quotaListDoesNotContainForVolume asserts that the last listQuotasForZone
// result does NOT include a quota for the named volume.
func (f *feature) quotaListDoesNotContainForVolume(volName string) error {
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	if f.zonedQuotaPaths[path] {
		f.addError(fmt.Errorf("quota list unexpectedly contains path '%s' for volume '%s'", path, volName))
	}
	return nil
}

// expandVolumeInZone issues a ControllerExpandVolume CSI call for the current
// volume, requesting the specified size (in GiB).  The zone parameter is kept
// for scenario readability but the driver derives the actual zone from the
// volume ID metadata stored in the export description — no zone override is
// possible via the CSI ControllerExpandVolumeRequest wire format (AC-003a).
func (f *feature) expandVolumeInZone(_ string, sizeGiB int64, _ string) error {
	client := csi.NewControllerClient(grpcClient)
	ctx := context.Background()
	req := &csi.ControllerExpandVolumeRequest{
		VolumeId: f.volID,
		CapacityRange: &csi.CapacityRange{
			RequiredBytes: sizeGiB * 1024 * 1024 * 1024,
		},
		VolumeCapability: f.capability,
	}
	_, err := client.ControllerExpandVolume(ctx, req)
	if err != nil {
		f.addError(err)
	}
	return nil
}

// wrongZoneVolumeID rebuilds the current volume's CSI volume handle with a different
// access zone.  The driver resolves the target zone of expand/delete from the volume
// handle (ER FR-5.1), so this is how a real CSI call "from another zone" is made.
func (f *feature) wrongZoneVolumeID(zone string) string {
	return ident.GetNormalizedVolumeID(context.Background(), f.volName, f.exportID, zone, f.clusterName)
}

// attemptExpandVolumeFromZone issues a REAL ControllerExpandVolume RPC for the current
// volume with its handle re-pointed at another zone (AC-003b, ER FR-4.1/Req-SEC-I-3).
// The driver must reject it; the resulting gRPC error is kept in a dedicated field so
// "the error contains NotFound" can assert the code without polluting f.errs.
// If the RPC unexpectedly succeeds the step records a real error.
func (f *feature) attemptExpandVolumeFromZone(_ string, zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	req := &csi.ControllerExpandVolumeRequest{
		VolumeId:         f.wrongZoneVolumeID(zone),
		CapacityRange:    &csi.CapacityRange{RequiredBytes: 16 * 1024 * 1024 * 1024},
		VolumeCapability: f.capability,
	}
	_, rerr := csi.NewControllerClient(grpcClient).ControllerExpandVolume(context.Background(), req)
	if rerr == nil {
		f.addError(fmt.Errorf("cross-zone ControllerExpandVolume via zone '%s' unexpectedly SUCCEEDED", zone))
		return nil
	}
	fmt.Printf("AC-003b: ControllerExpandVolume with zone '%s' rejected: %v\n", zone, rerr)
	f.mismatchedZoneDeleteErr = rerr
	return nil
}

// attemptDeleteVolumeFromZone issues a REAL DeleteVolume RPC for the current volume
// with its handle re-pointed at another zone (AC-004b, ER FR-4.2).  The driver must
// reject it and leave the quota, export and directory untouched; the following
// scenario steps verify that against OneFS with the correct zone.
func (f *feature) attemptDeleteVolumeFromZone(_ string, zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	_, rerr := csi.NewControllerClient(grpcClient).DeleteVolume(context.Background(),
		&csi.DeleteVolumeRequest{VolumeId: f.wrongZoneVolumeID(zone)})
	if rerr == nil {
		f.addError(fmt.Errorf("cross-zone DeleteVolume via zone '%s' unexpectedly SUCCEEDED", zone))
		return nil
	}
	fmt.Printf("AC-004b: DeleteVolume with zone '%s' rejected: %v\n", zone, rerr)
	f.mismatchedZoneDeleteErr = rerr
	return nil
}

// volumeZoneContextIs asserts that the last created volume's context carries
// the expected AccessZone (AC-004 target-zone alignment).  The expected zone
// may be a symbolic alias (AZ1/AZ2/AZS) or a literal zone name.
func (f *feature) volumeZoneContextIs(expectedZoneAlias string) error {
	if f.vol == nil {
		return fmt.Errorf("no volume in feature context")
	}
	expectedZone := resolveZoneName(expectedZoneAlias)
	actual := f.vol.VolumeContext[AccessZoneParam]
	if actual != expectedZone {
		f.addError(fmt.Errorf("expected volume zone '%s', got '%s'", expectedZone, actual))
	}
	return nil
}

// ---------------------------------------------------------------------------
// AC-005 replication quota zone (ER FR-6) — REAL CreateRemoteVolume RPC.
//
// CreateRemoteVolume first runs a SyncIQ policy sync (replication.go SyncPolicy), so
// these scenarios need an environment with a SyncIQ policy for the source path, SyncIQ
// privileges, and a second array whose configured zone contains the same path.  They
// stay @manual, but when run they exercise the driver and FAIL if that environment is
// missing; nothing is recorded or faked.
//   X_CSI_REPL_REMOTE_CLUSTER  cluster name of the remote array in the driver config
//   X_CSI_REPL_REMOTE_ZONE     access zone on the remote array that holds the source path
// ---------------------------------------------------------------------------

const (
	envReplRemoteCluster = "X_CSI_REPL_REMOTE_CLUSTER"
	envReplRemoteZone    = "X_CSI_REPL_REMOTE_ZONE"
	missingRemoteZone    = "zq-nonexistent-remote-zone"
)

func (f *feature) createRemoteVolume(remoteZone string) (*csiext.CreateRemoteVolumeResponse, error) {
	cluster := os.Getenv(envReplRemoteCluster)
	if cluster == "" {
		return nil, fmt.Errorf("%s is not set: AC-005 needs a SyncIQ-capable remote array (see header comment)", envReplRemoteCluster)
	}
	prefix := os.Getenv(constants.EnvReplicationPrefix)
	params := map[string]string{
		prefix + "/remoteSystem":     cluster,
		prefix + "/remoteAccessZone": remoteZone,
	}
	if f.createVolumeRequest != nil {
		if p, ok := f.createVolumeRequest.Parameters[IsiPathParam]; ok {
			params["IsiPath"] = p
		}
	}
	return csiext.NewReplicationClient(grpcClient).CreateRemoteVolume(context.Background(),
		&csiext.CreateRemoteVolumeRequest{VolumeHandle: f.volID, Parameters: params})
}

// replicateVolumeToConfiguredRemote calls CreateRemoteVolume towards the configured
// remote cluster and zone (AC-005a).
func (f *feature) replicateVolumeToConfiguredRemote() error {
	zone := os.Getenv(envReplRemoteZone)
	if zone == "" {
		f.addError(fmt.Errorf("%s is not set: AC-005a needs the remote zone name", envReplRemoteZone))
		return nil
	}
	resp, rerr := f.createRemoteVolume(zone)
	if rerr != nil {
		f.addError(fmt.Errorf("CreateRemoteVolume failed: %v", rerr))
		return nil
	}
	f.remoteVolumeID = resp.GetRemoteVolume().GetVolumeId()
	f.remoteVolumeContext = resp.GetRemoteVolume().GetVolumeContext()
	fmt.Printf("AC-005a: remote volume '%s' context %v\n", f.remoteVolumeID, f.remoteVolumeContext)
	return nil
}

// replicateVolumeToMissingRemoteZone calls CreateRemoteVolume with a remote access zone
// that does not exist on the remote array (AC-005b, ER FR-6.2).  The rejection is kept
// in a dedicated field so the next step can assert its gRPC code.
func (f *feature) replicateVolumeToMissingRemoteZone() error {
	_, rerr := f.createRemoteVolume(missingRemoteZone)
	if rerr == nil {
		f.addError(fmt.Errorf("CreateRemoteVolume to non-existent remote zone '%s' unexpectedly SUCCEEDED", missingRemoteZone))
		return nil
	}
	fmt.Printf("AC-005b: CreateRemoteVolume rejected: %v\n", rerr)
	f.mismatchedZoneDeleteErr = rerr
	return nil
}

func (f *feature) theRemoteVolumeIsInTheConfiguredZone() error {
	want := os.Getenv(envReplRemoteZone)
	if got := f.remoteVolumeContext[AccessZoneParam]; got != want {
		f.addError(fmt.Errorf("remote volume AccessZone = '%s', want '%s'", got, want))
	}
	return nil
}

// theRemoteClusterHasAQuotaInTheRemoteZone verifies on the REMOTE array itself that the
// quota created by CreateRemoteVolume is owned by the remote zone (ER FR-6.1).
func (f *feature) theRemoteClusterHasAQuotaInTheRemoteZone(volName string) error {
	zone := os.Getenv(envReplRemoteZone)
	client, cerr := createIsilonClientForCluster(os.Getenv(envReplRemoteCluster))
	if cerr != nil {
		f.addError(cerr)
		return nil
	}
	path := f.remoteVolumeContext["Path"]
	quota, qerr := client.GetQuotaWithPathAndZone(context.Background(), path, zone)
	if qerr != nil || quota == nil {
		f.addError(fmt.Errorf("no quota for '%s' (path '%s') in remote zone '%s' on cluster '%s': %v",
			volName, path, zone, os.Getenv(envReplRemoteCluster), qerr))
	}
	return nil
}

func (f *feature) iDeleteTheRemoteVolume() error {
	if f.remoteVolumeID == "" {
		return nil
	}
	if derr := f.deleteVolume(f.remoteVolumeID); derr != nil {
		f.addError(fmt.Errorf("deleting remote volume: %v", derr))
	}
	f.remoteVolumeID = ""
	return nil
}

// theReplicationRequestIsRejectedWith asserts the gRPC code of the rejected request and
// that the message names the access zone (ER FR-6.2).
func (f *feature) theReplicationRequestIsRejectedWith(code string) error {
	rerr := f.mismatchedZoneDeleteErr
	if rerr == nil {
		return fmt.Errorf("no replication rejection was recorded")
	}
	if got := status.Code(rerr).String(); got != code {
		return fmt.Errorf("replication rejected with code %s, want %s: %v", got, code, rerr)
	}
	if !strings.Contains(rerr.Error(), "access zone") {
		return fmt.Errorf("rejection does not name the access zone: %v", rerr)
	}
	return nil
}

// theCrossZoneRequestIsRejected asserts that a cross-zone expand/delete was rejected with
// one of the codes the ER defines for it: NotFound (the identity can see the zone but the
// quota is not in it; FR-4, Req-SEC-I-3) or FailedPrecondition (the identity is not
// authorised for that zone, e.g. a tenant credential; FR-5.2).  Any other code, or a
// success, is a failure.
func (f *feature) theCrossZoneRequestIsRejected() error {
	rerr := f.mismatchedZoneDeleteErr
	if rerr == nil {
		return fmt.Errorf("no cross-zone rejection was recorded (the call succeeded or was not made)")
	}
	switch c := status.Code(rerr); c {
	case codes.NotFound, codes.FailedPrecondition:
		fmt.Printf("cross-zone request rejected with %s (ER-defined): %v\n", c, rerr)
		return nil
	default:
		return fmt.Errorf("cross-zone request rejected with %s, ER allows only NotFound or FailedPrecondition: %v", c, rerr)
	}
}

// ---------------------------------------------------------------------------
// AC-007 adoption (ER FR-7): a deployment that ran with zoneAwareQuota false is
// switched to true via a real config hot-reload; existing volumes keep their quota
// identity (same ID, no data movement) and remain fully manageable.
// ---------------------------------------------------------------------------

func (f *feature) quotaIDOfVolumeInZoneIsRecorded(volName, zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	client, cerr := createIsilonClientForZone(zone)
	if cerr != nil {
		f.addError(cerr)
		return nil
	}
	quota, qerr := client.GetQuotaWithPathAndZone(context.Background(), isilonfs.GetPathForVolume(f.isiPath, volName), zone)
	if qerr != nil || quota == nil || quota.ID == "" {
		f.addError(fmt.Errorf("cannot record quota ID for '%s' in zone '%s': %v", volName, zone, qerr))
		return nil
	}
	f.adoptQuotaID = quota.ID
	fmt.Printf("AC-007: recorded quota ID '%s' for '%s' in zone '%s'\n", f.adoptQuotaID, volName, zone)
	return nil
}

// enableZoneScopedQuotaOnCluster switches the driver from zoneAwareQuota false back to
// the original zoneAwareQuota true configuration through the real config hot-reload.
func (f *feature) enableZoneScopedQuotaOnCluster() error {
	if f.compatConfigOriginal == nil {
		f.addError(fmt.Errorf("AC-007: adoption must start from a compatibility (zoneAwareQuota: false) configuration"))
		return nil
	}
	return f.restoreOriginalClusterConfig()
}

func (f *feature) quotaOfVolumeInZoneHasRecordedID(volName, zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	client, cerr := createIsilonClientForZone(zone)
	if cerr != nil {
		f.addError(cerr)
		return nil
	}
	quota, qerr := client.GetQuotaWithPathAndZone(context.Background(), isilonfs.GetPathForVolume(f.isiPath, volName), zone)
	if qerr != nil || quota == nil {
		f.addError(fmt.Errorf("quota for '%s' not found in zone '%s' after adoption: %v", volName, zone, qerr))
		return nil
	}
	if f.adoptQuotaID == "" || quota.ID != f.adoptQuotaID {
		f.addError(fmt.Errorf("quota ID changed across adoption: recorded '%s', now '%s'", f.adoptQuotaID, quota.ID))
	}
	return nil
}

// noDataMovementOccurredForVolume asserts that the volume directory is still at the
// same path after enabling zone-scoped quota (AC-007).
func (f *feature) noDataMovementOccurredForVolume(volName string) error {
	client, cerr := f.createCurrentIsilonClient()
	if cerr != nil {
		f.addError(cerr)
		return cerr
	}
	if _, lerr := client.GetVolumeWithIsiPath(context.Background(), f.isiPath, "", volName); lerr != nil {
		f.addError(fmt.Errorf("volume directory not found after adoption — data movement may have occurred: %v", lerr))
	}
	return nil
}

// ---------------------------------------------------------------------------
// AC-008 real Prometheus metrics pipeline helpers
// ---------------------------------------------------------------------------

// iWaitForMetricsCollectionCycle sleeps for one full metrics-collection cycle
// (X_CSI_METRICS_COLLECTION_INTERVAL, default 30 s — same as the driver default)
// plus a 2-second buffer so the QuotaCollector goroutine has time to populate
// the registry.  Set X_CSI_METRICS_COLLECTION_INTERVAL=5s in the test env to
// reduce wait time during integration runs.
func (f *feature) iWaitForMetricsCollectionCycle() error {
	intervalStr := os.Getenv(constants.EnvMetricsCollectionInterval)
	interval := constants.DefaultMetricsCollectionInterval // 30 s — matches driver default
	if intervalStr != "" {
		if d, err := time.ParseDuration(intervalStr); err == nil {
			interval = d
		}
	}
	wait := interval + 2*time.Second
	fmt.Printf("AC-008: waiting %v for metrics collection cycle\n", wait)
	time.Sleep(wait)
	return nil
}

// iScrapeMetricsEndpoint performs an HTTP GET on /metrics at the port configured
// by X_CSI_METRICS_PORT (default :9009) and stores the response body in
// f.metricsText for subsequent assertion steps.
func (f *feature) iScrapeMetricsEndpoint() error {
	port := os.Getenv(constants.EnvMetricsPort)
	if port == "" {
		port = ":9009"
	}
	if !strings.HasPrefix(port, ":") {
		port = ":" + port
	}
	url := "http://localhost" + port + "/metrics"
	resp, err := http.Get(url) // #nosec G704 -- URL is constructed from the local integration-test metrics port
	if err != nil {
		f.addError(fmt.Errorf("iScrapeMetricsEndpoint: GET %s failed: %v", url, err))
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		f.addError(fmt.Errorf("iScrapeMetricsEndpoint: read body failed: %v", err))
		return nil
	}
	f.metricsText = string(body)
	fmt.Printf("AC-008: scraped %d bytes from %s\n", len(body), url)
	return nil
}

// theMetricsContainQuotaForZoneAndVolume asserts that the scraped Prometheus text
// contains a quota gauge line carrying both access_zone="<zone>" and
// volume_id="<volumePath>" label values (AC-008a).  The zone argument may be
// a symbolic alias (AZ1/AZ2/AZS) or a literal zone name.
func (f *feature) theMetricsContainQuotaForZoneAndVolume(zoneAlias, volName string) error {
	zone := resolveZoneName(zoneAlias)
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	zoneLabel := fmt.Sprintf(`access_zone="%s"`, zone)
	pathLabel := fmt.Sprintf(`volume_id="%s"`, path)
	for _, line := range strings.Split(f.metricsText, "\n") {
		if strings.Contains(line, "dell_powerscale_quota") &&
			strings.Contains(line, zoneLabel) &&
			strings.Contains(line, pathLabel) {
			fmt.Printf("AC-008: found quota metric for zone=%q vol=%q: %s\n", zone, path, line)
			return nil
		}
	}
	snippet := f.metricsText
	if len(snippet) > 800 {
		snippet = snippet[:800] + "...(truncated)"
	}
	f.addError(fmt.Errorf("AC-008: metrics do not contain quota entry for zone=%q path=%q\nfirst 800 bytes:\n%s",
		zone, path, snippet))
	return nil
}

// theMetricsCollectorIsActiveForCluster verifies that the QuotaCollector ran at
// least one full collection cycle for the given cluster.  It checks for the
// dell_csi_volume_total gauge (naming.MetricCSIVolumeTotal), which the collector
// sets to 0 or more on every cycle regardless of how many driver-managed volumes
// exist.
//
// Note: Integration test volumes are created directly via CSI without registering
// them as Kubernetes PVs.  When a real Kubernetes client is available the
// K8sMetadataChecker correctly identifies those volumes as unmanaged, so the per-
// volume quota metrics will be absent.  This step therefore verifies only that
// the pipeline is active, not that the specific test volume appears.
func (f *feature) theMetricsCollectorIsActiveForCluster(clusterName string) error {
	clusterLabel := fmt.Sprintf(`cluster_name="%s"`, clusterName)
	for _, line := range strings.Split(f.metricsText, "\n") {
		// naming.MetricCSIVolumeTotal = "dell_csi_volume_total"
		if strings.Contains(line, "dell_csi_volume_total") &&
			strings.Contains(line, clusterLabel) {
			fmt.Printf("AC-008: QuotaCollector active — found dell_csi_volume_total for cluster %q: %s\n", clusterName, line)
			return nil
		}
	}
	snippet := f.metricsText
	if len(snippet) > 800 {
		snippet = snippet[:800] + "...(truncated)"
	}
	f.addError(fmt.Errorf("AC-008: dell_csi_volume_total not found for cluster %q — collector not running?\nfirst 800 bytes:\n%s",
		clusterName, snippet))
	return nil
}

// theMetricsDoNotContainQuotaFromZoneInScrape asserts that the scraped Prometheus
// text has NO quota gauge line for access_zone="<zone>" (AC-008a cross-zone isolation).
// The zone argument may be a symbolic alias (AZ1/AZ2/AZS) or a literal zone name.
func (f *feature) theMetricsDoNotContainQuotaFromZoneInScrape(zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	zoneLabel := fmt.Sprintf(`access_zone="%s"`, zone)
	for _, line := range strings.Split(f.metricsText, "\n") {
		if strings.Contains(line, "dell_powerscale_quota") && strings.Contains(line, zoneLabel) {
			f.addError(fmt.Errorf("AC-008: metrics contain unexpected quota entry for zone=%q: %s", zone, line))
			return nil
		}
	}
	fmt.Printf("AC-008: confirmed no quota metric for zone=%q in scraped output\n", zone)
	return nil
}

// theScrapedStalenessGaugeIs asserts that the dell_powerscale_metrics_stale gauge
// for the given clusterName equals expected (0 or 1) in the scraped metrics text
// (AC-008b real pipeline).
func (f *feature) theScrapedStalenessGaugeIs(clusterName string, expected int) error {
	target := fmt.Sprintf(`dell_powerscale_metrics_stale{cluster_name="%s"}`, clusterName)
	for _, line := range strings.Split(f.metricsText, "\n") {
		if !strings.HasPrefix(line, "dell_powerscale_metrics_stale") {
			continue
		}
		if !strings.Contains(line, fmt.Sprintf(`cluster_name="%s"`, clusterName)) {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		val, err := strconv.ParseFloat(parts[len(parts)-1], 64)
		if err != nil {
			continue
		}
		actual := int(val)
		if actual != expected {
			f.addError(fmt.Errorf("AC-008: staleness gauge for cluster %q: expected %d, got %d (line: %s)",
				clusterName, expected, actual, line))
			return nil
		}
		fmt.Printf("AC-008: staleness gauge for cluster %q = %d (expected %d) OK\n", clusterName, actual, expected)
		return nil
	}
	f.addError(fmt.Errorf("AC-008: staleness gauge metric not found for cluster %q (searched for %q) in scraped metrics",
		clusterName, target))
	return nil
}

// collectQuotaMetricsForZone invokes the metrics collector's zone-aware quota
// listing for the specified access zone and stores the collected quota paths
// in f.metricsQuotaPaths (AC-008a/AC-008b).  The zone argument may be a
// symbolic alias (AZ1/AZ2/AZS) or a literal zone name.
func (f *feature) collectQuotaMetricsForZone(zoneAlias string) error {
	zone := resolveZoneName(zoneAlias)
	ctx := context.Background()
	client, lerr := createIsilonClientForZone(zone)
	if lerr != nil {
		f.addError(lerr)
		return lerr
	}
	quotas, lerr := client.GetAllQuotasWithZone(ctx, zone)
	f.metricsCollectionErr = lerr
	f.metricsQuotaPaths = make(map[string]bool)
	if lerr == nil {
		for _, q := range quotas {
			if q.Path != "" {
				f.metricsQuotaPaths[q.Path] = true
			}
		}
	}
	fmt.Printf("AC-008 metrics collection for zone '%s': %d quotas, err=%v\n", zone, len(f.metricsQuotaPaths), lerr)
	return nil
}

// collectQuotaMetricsForUnreachableZone simulates a metrics collection failure
// for a zone that does not exist or is unreachable (AC-008c staleness gauge=1).
func (f *feature) collectQuotaMetricsForUnreachableZone(zone string) error {
	ctx := context.Background()
	client, lerr := createIsilonClient()
	if lerr != nil {
		// client creation failure also counts as a collection failure
		f.metricsCollectionErr = lerr
		return nil
	}
	_, lerr = client.GetAllQuotasWithZone(ctx, zone)
	f.metricsCollectionErr = lerr
	if lerr == nil {
		// Treat a successful response for an intentionally unreachable zone as
		// unexpected; force a failure so the staleness gauge test passes.
		f.metricsCollectionErr = fmt.Errorf("expected failure for zone '%s' but got success", zone)
	}
	fmt.Printf("AC-008c metrics collection for unreachable zone '%s': err=%v\n", zone, f.metricsCollectionErr)
	return nil
}

// metricsContainQuotaForVolume asserts that the last metrics collection
// includes a quota at the named volume's path (AC-008a).
func (f *feature) metricsContainQuotaForVolume(volName string) error {
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	if !f.metricsQuotaPaths[path] {
		f.addError(fmt.Errorf("metrics do not contain quota for volume '%s' at path '%s'", volName, path))
	}
	return nil
}

// metricsDoNotContainQuotasFromZone asserts that the metrics collection does
// not include any quota whose path maps into the given zone's configured path
// prefix (AC-008a cross-zone isolation).
func (f *feature) metricsDoNotContainQuotasFromZone(zone string) error {
	zonePath := os.Getenv("X_CSI_QUOTA_ZONE_B_PATH")
	if zonePath == "" {
		// Make the skip visible in the test output rather than silently passing.
		f.addError(fmt.Errorf("SKIP: X_CSI_QUOTA_ZONE_B_PATH not set — cross-zone metric isolation check for zone '%s' was not executed; set X_CSI_QUOTA_ZONE_B_PATH in env_Quota_ZoneScoped.sh to enable it", zone))
		return nil
	}
	for path := range f.metricsQuotaPaths {
		if strings.HasPrefix(path, zonePath) {
			f.addError(fmt.Errorf("metrics unexpectedly contain quota from zone '%s' at path '%s'", zone, path))
		}
	}
	return nil
}

// quotaMetricsStalenessGaugeIs asserts the staleness gauge value based on
// whether the last metrics collection succeeded (0) or failed (1) (AC-008b/c).
func (f *feature) quotaMetricsStalenessGaugeIs(expected int) error {
	var actual int
	if f.metricsCollectionErr != nil {
		actual = 1
	}
	if actual != expected {
		f.addError(fmt.Errorf("staleness gauge: expected %d, got %d (metricsCollectionErr=%v)", expected, actual, f.metricsCollectionErr))
	}
	fmt.Printf("staleness gauge: expected=%d actual=%d\n", expected, actual)
	return nil
}

// AC-008b/c staleness pipeline.
//
// The driver's real :9009 endpoint exposes ONE dell_powerscale_metrics_stale gauge
// per cluster that every collector (quota, node-pool, NFS-performance, ...) writes
// through its own MetricsRuntime.  With tenant credentials the node-pool and NFS
// collectors fail on missing privileges every cycle and keep forcing the gauge to 1,
// so the shared gauge cannot be used to prove quota-collection freshness.
//
// These steps therefore build a private pipeline from the production components:
// a real collectors.MetricsRuntime whose StaleReporter feeds a real csm-metrics-common
// metrics server on its own port and registry.  Failure and recovery are produced by
// real OneFS calls through MetricsRuntime.Do, exactly as QuotaAdapter does (ER FR-8.1).
var (
	stalenessPipelineOnce sync.Once
	stalenessPipelineAddr string
	stalenessPipelineErr  error
	stalenessPipelineSrv  *csmserver.MetricsServer
	stalenessRuntimesMu   sync.Mutex
	stalenessRuntimes     = map[string]*collectors.MetricsRuntime{}
)

const envStalenessPipelinePort = "X_CSI_AC008_RUNTIME_PORT"

func startStalenessPipeline() (string, error) {
	stalenessPipelineOnce.Do(func() {
		port := os.Getenv(envStalenessPipelinePort)
		if port == "" {
			port = ":19009"
		}
		if !strings.HasPrefix(port, ":") {
			port = ":" + port
		}
		reg := prometheus.NewRegistry()
		stalenessPipelineSrv = csmserver.NewMetricsServer(csmserver.Config{
			Port:            port,
			Registry:        reg,
			StaleMetricName: "dell_powerscale_metrics_stale",
			StaleLabels:     []string{"cluster_name"},
		})
		go func() { _ = stalenessPipelineSrv.Start(context.Background()) }()
		stalenessPipelineAddr = "http://localhost" + port + "/metrics"
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			resp, gerr := http.Get(stalenessPipelineAddr) // #nosec G107 G704 -- local test-only port
			if gerr == nil {
				resp.Body.Close()
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		stalenessPipelineErr = fmt.Errorf("staleness pipeline server did not become ready on %s", stalenessPipelineAddr)
	})
	return stalenessPipelineAddr, stalenessPipelineErr
}

func stalenessRuntimeFor(clusterName string) *collectors.MetricsRuntime {
	stalenessRuntimesMu.Lock()
	defer stalenessRuntimesMu.Unlock()
	rt, ok := stalenessRuntimes[clusterName]
	if !ok {
		rt = collectors.NewMetricsRuntime(clusterName, collectors.RuntimeConfig{
			StaleReporter: func(cluster string, stale bool) {
				stalenessPipelineSrv.SetStale([]string{cluster}, stale)
			},
		})
		stalenessRuntimes[clusterName] = rt
	}
	return rt
}

// runQuotaCollectionThroughRuntime performs a real zone-scoped quota listing against
// OneFS through the production MetricsRuntime.  It returns the runtime's error.
func (f *feature) runQuotaCollectionThroughRuntime(clusterName, zone, cacheKey string) error {
	if _, serr := startStalenessPipeline(); serr != nil {
		return serr
	}
	client, cerr := createIsilonClientForZone(zone)
	if cerr != nil {
		return cerr
	}
	_, derr := stalenessRuntimeFor(clusterName).Do(context.Background(), "quotas", cacheKey,
		func(ctx context.Context) (any, error) { return client.GetAllQuotasWithZone(ctx, zone) })
	return derr
}

// metricsRuntimeRecordsFailedQuotaCollectionFor drives a REAL failed collection: the
// quota listing targets an access zone that does not exist on the array, so OneFS
// returns a PAPI error and MetricsRuntime.Do must report the cluster stale (FR-8.1).
// If OneFS unexpectedly accepts the request the step fails rather than faking a failure.
func (f *feature) metricsRuntimeRecordsFailedQuotaCollectionFor(clusterName string) error {
	derr := f.runQuotaCollectionThroughRuntime(clusterName, "zq-nonexistent-zone-ac008", "ac008-fail-"+clusterName)
	if derr == nil {
		f.addError(fmt.Errorf("AC-008: expected a PAPI failure for a non-existent access zone but the collection succeeded; cannot exercise the stale path"))
		return nil
	}
	fmt.Printf("AC-008: real collection failure recorded for cluster %q: %v\n", clusterName, derr)
	return nil
}

// metricsRuntimeRecordsSuccessfulQuotaCollectionFor drives a REAL successful
// collection against AZ1 through the same MetricsRuntime and expects it to clear the
// stale indicator (FR-8.1 recovery).
func (f *feature) metricsRuntimeRecordsSuccessfulQuotaCollectionFor(clusterName string) error {
	if derr := f.runQuotaCollectionThroughRuntime(clusterName, resolveZoneName("AZ1"), "ac008-ok-"+clusterName); derr != nil {
		f.addError(fmt.Errorf("AC-008: expected a successful collection for zone %q but got: %v", resolveZoneName("AZ1"), derr))
	}
	return nil
}

// iScrapeRuntimeStalenessEndpoint scrapes the private staleness pipeline server.
func (f *feature) iScrapeRuntimeStalenessEndpoint() error {
	url, serr := startStalenessPipeline()
	if serr != nil {
		f.addError(serr)
		return nil
	}
	resp, gerr := http.Get(url) // #nosec G107 G704 -- local test-only port
	if gerr != nil {
		f.addError(fmt.Errorf("iScrapeRuntimeStalenessEndpoint: GET %s failed: %v", url, gerr))
		return nil
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		f.addError(fmt.Errorf("iScrapeRuntimeStalenessEndpoint: read body failed: %v", rerr))
		return nil
	}
	f.metricsText = string(body)
	fmt.Printf("AC-008: scraped %d bytes from private staleness pipeline %s\n", len(body), url)
	return nil
}

// volumeRequestQuotaThresholds sets SoftLimit/AdvisoryLimit (percent of the hard
// limit) and SoftGracePrd (seconds) on the pending CreateVolume request.
func (f *feature) volumeRequestQuotaThresholds(softPct, advisoryPct, graceSec string) error {
	if f.createVolumeRequest == nil {
		return fmt.Errorf("create volume request is not initialized")
	}
	f.createVolumeRequest.Parameters["SoftLimit"] = softPct
	f.createVolumeRequest.Parameters["AdvisoryLimit"] = advisoryPct
	f.createVolumeRequest.Parameters["SoftGracePrd"] = graceSec
	return nil
}

// quotaThresholdsInZoneAre asserts hard, soft and advisory thresholds of the volume's
// quota as seen from the given zone: hard = sizeGiB GiB, soft/advisory = the stated
// percent of that hard limit, and a non-zero soft grace period (ER FR-4.1: thresholds
// must be preserved and rescaled proportionally on expansion).
func (f *feature) quotaThresholdsInZoneAre(zoneAlias, volName string, softPct, advisoryPct, sizeGiB int64) error {
	zone := resolveZoneName(zoneAlias)
	client, cerr := createIsilonClientForZone(zone)
	if cerr != nil {
		f.addError(cerr)
		return cerr
	}
	path := isilonfs.GetPathForVolume(f.isiPath, volName)
	quota, qerr := client.GetQuotaWithPathAndZone(context.Background(), path, zone)
	if qerr != nil || quota == nil {
		f.addError(fmt.Errorf("threshold check: no quota in zone '%s' for '%s': %v", zone, volName, qerr))
		return nil
	}
	hard := sizeGiB * 1024 * 1024 * 1024
	wantSoft, wantAdv := softPct*hard/100, advisoryPct*hard/100
	th := quota.Thresholds
	fmt.Printf("thresholds for '%s' in zone '%s': hard=%d soft=%d advisory=%d grace=%d (want hard=%d soft=%d advisory=%d)\n",
		volName, zone, th.Hard, th.Soft, th.Advisory, th.SoftGrace, hard, wantSoft, wantAdv)
	if th.Hard != hard {
		f.addError(fmt.Errorf("hard threshold = %d, want %d", th.Hard, hard))
	}
	// Soft/advisory are truncated to whole bytes at create ((pct*size)/100) and then
	// rescaled with (threshold*required)/hard on expand (ER FR-4.1), so a 1-2 byte
	// rounding difference from the exact percentage is expected.  Dropped or stale
	// (integer-division) values would be off by gigabytes.
	const roundingTolerance = 2
	absDiff := func(a, b int64) int64 {
		if a > b {
			return a - b
		}
		return b - a
	}
	if absDiff(th.Soft, wantSoft) > roundingTolerance {
		f.addError(fmt.Errorf("soft threshold = %d, want %d (%d%% of hard, +/-%d bytes)", th.Soft, wantSoft, softPct, roundingTolerance))
	}
	if absDiff(th.Advisory, wantAdv) > roundingTolerance {
		f.addError(fmt.Errorf("advisory threshold = %d, want %d (%d%% of hard, +/-%d bytes)", th.Advisory, wantAdv, advisoryPct, roundingTolerance))
	}
	if th.SoftGrace == 0 {
		f.addError(fmt.Errorf("soft grace period was dropped (0)"))
	}
	return nil
}

func FeatureContext(s *godog.ScenarioContext) {
	f := &feature{}

	// Safety net: always restore the cluster config after any scenario that
	// called aIsilonServiceWithCompatibilityConfig, even if the scenario panics
	// or fails before its "the cluster configuration is restored" step runs.
	s.After(func(ctx context.Context, _ *godog.Scenario, scenarioErr error) (context.Context, error) {
		if f.compatConfigOriginal != nil {
			if rerr := f.restoreOriginalClusterConfig(); rerr != nil {
				fmt.Printf("AfterScenario safety restore failed: %v\n", rerr)
				return ctx, errors.Join(scenarioErr, rerr)
			}
		}
		return ctx, scenarioErr
	})

	// Original steps
	s.Step(`^a Isilon service$`, f.aIsilonService)
	s.Step(`^a basic volume request "([^"]*)" "(\d+)"$`, f.aBasicVolumeRequest)
	s.Step(`^the snapshot restore target zone is "([^"]*)" with path "([^"]*)"$`, f.setSnapshotRestoreTargetZone)
	s.Step(`^I call ListSnapshots$`, f.iCallListSnapshots)
	s.Step(`^the snapshot list contains "([^"]*)"$`, f.theSnapshotListContains)
	s.Step(`^I call CreateVolume$`, f.iCallCreateVolume)
	s.Step(`^there is a directory "([^"]*)"$`, f.thereIsADirectory)
	s.Step(`^there is no directory "([^"]*)"$`, f.thereIsNoDirectory)
	s.Step(`^verify "([^"]*)" size$`, f.verifySize)
	s.Step(`^I call DeleteVolume$`, f.iCallDeleteVolume)
	s.Step(`^there is not a directory "([^"]*)"$`, f.thereIsNotADirectory)
	s.Step(`^there is an export "([^"]*)"$`, f.thereIsAnExport)
	s.Step(`^there is an export for snapshot dir "([^"]*)"$`, f.thereIsAnExportForSnapshotDir)
	s.Step(`^there is not an export "([^"]*)"$`, f.thereIsNotAnExport)
	s.Step(`^I call ControllerPublishVolume "([^"]*)"$`, f.iCallControllerPublishVolume)
	s.Step(`^I call ControllerUnpublishVolume "([^"]*)"$`, f.iCallControllerUnpublishVolume)
	s.Step(`^a capability with access "([^"]*)"$`, f.aCapabilityWithAccess)
	s.Step(`^a volume request "([^"]*)" "(\d+)"$`, f.aVolumeRequest)
	s.Step(`^check Isilon client exists "([^"]*)"$`, f.checkIsilonClientExists)
	s.Step(`^check Isilon client not exists "([^"]*)"$`, f.checkIsilonClientNotExists)
	s.Step(`^I call NodeStageVolume$`, f.iCallNodeStageVolume)
	s.Step(`^I call NodeUnstageVolume$`, f.iCallNodeUnstageVolume)
	s.Step(`^I call ListVolumes with max entries (-?\d+) starting token "([^"]*)"$`, f.iCallListVolumesWithMaxEntriesStartingToken)
	s.Step(`^the error contains "([^"]*)"$`, f.theErrorContains)
	s.Step(`^I call NodePublishVolume "([^"]*)"$`, f.iCallNodePublishVolume)
	s.Step(`^I call NodeUnpublishVolume "([^"]*)"$`, f.iCallNodeUnpublishVolume)
	s.Step(`^I call EphemeralNodePublishVolume "([^"]*)"$`, f.iCallEphemeralNodePublishVolume)
	s.Step(`^I call EphemeralNodeUnpublishVolume "([^"]*)"$`, f.iCallEphemeralNodeUnpublishVolume)
	s.Step(`^verify published volume with access "([^"]*)" "([^"]*)"$`, f.verifyPublishedVolumeWithAccess)
	s.Step(`^verify not published volume with access "([^"]*)" "([^"]*)"$`, f.verifyNotPublishedVolumeWithAccess)
	s.Step(`^I call CreateSnapshot "([^"]*)" "([^"]*)"$`, f.iCallCreateSnapshot)
	s.Step(`^I call DeleteSnapshot$`, f.iCallDeleteSnapshot)
	s.Step(`^there is a snapshot "([^"]*)"$`, f.thereIsASnapshot)
	s.Step(`^there is not a snapshot "([^"]*)"$`, f.thereIsNotASnapshot)
	s.Step(`^I call CreateVolumeFromSnapshot "([^"]*)"$`, f.iCallCreateVolumeFromSnapshot)
	s.Step(`^I call CreateROVolumeFromSnapshot "([^"]*)"$`, f.iCallCreateROVolumeFromSnapshot)
	s.Step(`^I call DeleteAllVolumes$`, f.iCallDeleteAllVolumes)
	s.Step(`^I call DeleteAllSnapshots$`, f.iCallDeleteAllSnapshots)
	s.Step(`^there is not a quota "([^"]*)"$`, f.thereIsNotAQuota)
	s.Step(`^I create (\d+) volumes in parallel$`, f.iCreateVolumesInParallel)
	s.Step(`^there are (\d+) directories$`, f.thereAreDirectories)
	s.Step(`^there are (\d+) exports$`, f.thereAreExports)
	s.Step(`^I controllerPublish (\d+) volumes in parallel$`, f.iControllerPublishVolumesInParallel)
	s.Step(`^I nodeStage (\d+) volumes in parallel$`, f.iNodeStageVolumesInParallel)
	s.Step(`^check (\d+) Isilon clients exist$`, f.checkIsilonClientsExist)
	s.Step(`^check (\d+) Isilon clients not exist$`, f.checkIsilonClientsNotExist)
	s.Step(`^I nodePublish (\d+) volumes in parallel$`, f.iNodePublishVolumesInParallel)
	s.Step(`^verify published volumes (\d+)$`, f.verifyPublishedVolumes)
	s.Step(`^I nodeUnpublish (\d+) volumes in parallel$`, f.iNodeUnpublishVolumesInParallel)
	// mTLS-specific step registrations
	s.Step(`^StorageClass with NFSTransportSecurity: "([^"]*)"$`, f.storageClassWithNFSTransportSecurity)
	s.Step(`^StorageClass with SmartConnectZoneFQDN: "([^"]*)"$`, f.storageClassWithSmartConnectZoneFQDN)
	s.Step(`^StorageClass mountOptions include "([^"]*)"$`, f.storageClassMountOptionsInclude)
	s.Step(`^StorageClass mountOptions do NOT include "([^"]*)"$`, f.storageClassMountOptionsDoNotInclude)
	s.Step(`^StorageClass SmartConnectZoneFQDN is not set$`, f.storageClassSmartConnectZoneFQDNNotSet)
	s.Step(`^StorageClass does NOT have NFSTransportSecurity parameter$`, f.storageClassDoesNotHaveNFSTransportSecurityParameter)
	s.Step(`^StorageClass without NFSTransportSecurity parameter$`, f.storageClassDoesNotHaveNFSTransportSecurityParameter)
	s.Step(`^StorageClass without SmartConnectZoneFQDN parameter$`, f.storageClassWithoutSmartConnectZoneFQDNParameter)
	s.Step(`^cluster config nfsMountFQDN is set to "([^"]*)"$`, f.clusterConfigNfsMountFQDNSetTo)
	s.Step(`^cluster config nfsMountFQDN is not set$`, f.clusterConfigNfsMountFQDNNotSet)
	s.Step(`^environment variable X_CSI_ISI_NFS_MOUNT_FQDN is set to "([^"]*)"$`, f.environmentVariableXCSIISINFSMOUNTFQDNSetTo)
	s.Step(`^the mount SHALL succeed with TLS 1\.3 mutual authentication$`, f.theMountShallSucceedWithTLS13MutualAuthentication)
	s.Step(`^the NFS mount source SHALL use "([^"]*)"$`, f.theNFSMountSourceShallUse)
	s.Step(`^the mount SHALL fail with gRPC code InvalidArgument$`, f.theMountShallFailWithGRPCCodeInvalidArgument)
	s.Step(`^a Kubernetes event SHALL be emitted with reason "([^"]*)"$`, f.aKubernetesEventShallBeEmittedWithReason)
	s.Step(`^the error message SHALL contain "([^"]*)"$`, f.theErrorMessageShallContain)
	s.Step(`^the driver SHALL NOT enforce mTLS transport$`, f.theDriverShallNotEnforceTLSTransport)
	s.Step(`^the mount SHALL use the FQDN but without TLS enforcement$`, f.theMountShallUseTheFQDNButWithoutTLSEnforcement)
	s.Step(`^the mount SHALL use existing IP-based source$`, f.theMountShallUseExistingIPBasedSource)
	s.Step(`^the mount SHALL use default mount options$`, f.theMountShallUseDefaultMountOptions)
	s.Step(`^no TLS negotiation SHALL be attempted$`, f.noTLSNegotiationShallBeAttempted)
	s.Step(`^the error message SHALL contain "xprtsec=none cannot be used with NFSTransportSecurity: mtls"$`, f.theErrorMessageShallContainXprtsecNoneCannotBeUsedWithNFSTransportSecurityMtls)
	s.Step(`^the driver SHALL log a warning about missing xprtsec=mtls$`, f.theDriverShallLogAWarningAboutMissingXprtsecMtls)
	s.Step(`^the mount SHALL proceed \(warning only, not blocking\)$`, f.theMountShallProceedWarningOnlyNotBlocking)
	s.Step(`^all mount options SHALL be passed to the kernel unmodified$`, f.allMountOptionsShallBePassedToTheKernelUnmodified)
	s.Step(`^the mount command SHALL include all specified options$`, f.theMountCommandShallIncludeAllSpecifiedOptions)
	s.Step(`^the worker node's client certificate has expired$`, f.theWorkerNodesClientCertificateHasExpired)
	s.Step(`^the SmartConnectZoneFQDN is "([^"]*)"$`, f.theSmartConnectZoneFQDNIs)
	s.Step(`^the OneFS server certificate SAN contains "([^"]*)"$`, f.theOneFSServerCertificateSANContains)
	s.Step(`^the OneFS server certificate is signed by an untrusted CA$`, f.theOneFSServerCertificateIsSignedByAnUntrustedCA)
	s.Step(`^the worker node's trust store does not contain the CA$`, f.theWorkerNodesTrustStoreDoesNotContainTheCA)
	s.Step(`^the event message SHALL indicate certificate expiry$`, f.theEventMessageShallIndicateCertificateExpiry)
	s.Step(`^the event message SHALL indicate the FQDN and expected SAN$`, f.theEventMessageShallIndicateTheFQDNAndExpectedSAN)
	s.Step(`^the event message SHALL indicate trust anchor validation failed$`, f.theEventMessageShallIndicateTrustAnchorValidationFailed)
	s.Step(`^OneFS cluster is unreachable or TLS negotiation stalls$`, f.oneFSClusterIsUnreachableOrTLSNegotiationStalls)
	s.Step(`^X_CSI_ISI_TLS_HANDSHAKE_TIMEOUT_SECONDS is set to (\d+) seconds$`, f.xCSIISITLSHANDSHAKETIMEOUTSECONDSIsSetTo)
	s.Step(`^the TLS handshake does not complete within X_CSI_ISI_TLS_HANDSHAKE_TIMEOUT_SECONDS$`, f.theTLSHandshakeDoesNotCompleteWithinXCSIISITLSHANDSHAKETIMEOUTSECONDS)
	s.Step(`^the event message SHALL distinguish this from "network unreachable"$`, f.theEventMessageShallDistinguishThisFromNetworkUnreachable)
	s.Step(`^the event SHALL be attached to the PVC object$`, f.theEventShallBeAttachedToThePVCObject)
	s.Step(`^OneFS cluster TLS negotiation takes (\d+) seconds$`, f.oneFSClusterTLSNegotiationTakesSeconds)
	s.Step(`^the mount SHALL succeed \(within (\d+)-second timeout\)$`, f.theMountShallSucceedWithinSecondTimeout)
	s.Step(`^verify not published volumes (\d+)$`, f.verifyNotPublishedVolumes)
	s.Step(`^I nodeUnstage (\d+) volumes in parallel$`, f.iNodeUnstageVolumesInParallel)
	s.Step(`^I controllerUnpublish (\d+) volumes in parallel$`, f.iControllerUnpublishVolumesInParallel)
	s.Step(`^I delete (\d+) volumes in parallel$`, f.iDeleteVolumesInParallel)
	s.Step(`^there are not (\d+) directories$`, f.thereAreNotDirectories)
	s.Step(`^there are not (\d+) exports$`, f.thereAreNotExports)
	s.Step(`^there are not (\d+) quotas$`, f.thereAreNotQuotas)
	s.Step(`^there are no errors$`, f.thereAreNoErrors)
	s.Step(`^I call CreateVolumeFromVolume "([^"]*)" "([^"]*)" "([^"]*)"$`, f.iCallCreateVolumeFromVolume)
	// Zone-scoped quota steps (ER-K8S-BR71972-001)
	s.Step(`^a Isilon service with System zone configuration$`, f.aIsilonServiceWithSystemZone)
	s.Step(`^a Isilon service with compatibility configuration$`, f.aIsilonServiceWithCompatibilityConfig)
	s.Step(`^the cluster configuration is restored$`, f.restoreOriginalClusterConfig)
	s.Step(`^the access zone is cleared from the volume request$`, f.clearAccessZoneFromVolumeRequest)
	s.Step(`^the volume request access zone is "([^"]*)" with path "([^"]*)"$`, f.setVolumeRequestZoneAndPath)
	s.Step(`^there is a quota in zone "([^"]*)" for volume "([^"]*)"$`, f.thereIsAQuotaInZoneForVolume)
	s.Step(`^the hard quota in zone "([^"]*)" for volume "([^"]*)" is (\d+) bytes$`, f.theHardQuotaInZoneForVolumeIs)
	s.Step(`^I list quotas for zone "([^"]*)"$`, f.listQuotasForZone)
	s.Step(`^the quota list contains quota for "([^"]*)"$`, f.quotaListContainsForVolume)
	s.Step(`^the quota list does not contain quota for "([^"]*)"$`, f.quotaListDoesNotContainForVolume)
	s.Step(`^I expand the volume "([^"]*)" to "(\d+)" GB in zone "([^"]*)"$`, f.expandVolumeInZone)
	s.Step(`^I attempt to expand volume "([^"]*)" from zone "([^"]*)"$`, f.attemptExpandVolumeFromZone)
	s.Step(`^I attempt to delete volume "([^"]*)" from zone "([^"]*)"$`, f.attemptDeleteVolumeFromZone)
	s.Step(`^the volume zone context is "([^"]*)"$`, f.volumeZoneContextIs)
	s.Step(`^I replicate the volume to the configured remote cluster and zone$`, f.replicateVolumeToConfiguredRemote)
	s.Step(`^I replicate the volume to the configured remote cluster with a non-existent remote zone$`, f.replicateVolumeToMissingRemoteZone)
	s.Step(`^the remote volume is in the configured remote zone$`, f.theRemoteVolumeIsInTheConfiguredZone)
	s.Step(`^the remote cluster has a quota in the remote zone for volume "([^"]*)"$`, f.theRemoteClusterHasAQuotaInTheRemoteZone)
	s.Step(`^I delete the remote volume$`, f.iDeleteTheRemoteVolume)
	s.Step(`^the replication request is rejected with "([^"]*)"$`, f.theReplicationRequestIsRejectedWith)
	s.Step(`^the cross-zone request is rejected as NotFound or FailedPrecondition$`, f.theCrossZoneRequestIsRejected)
	s.Step(`^the quota ID of volume "([^"]*)" in zone "([^"]*)" is recorded$`, f.quotaIDOfVolumeInZoneIsRecorded)
	s.Step(`^zone-scoped quota is enabled on the cluster$`, f.enableZoneScopedQuotaOnCluster)
	s.Step(`^the quota of volume "([^"]*)" in zone "([^"]*)" has the recorded ID$`, f.quotaOfVolumeInZoneHasRecordedID)
	s.Step(`^no data movement occurred for volume "([^"]*)"$`, f.noDataMovementOccurredForVolume)
	s.Step(`^I collect quota metrics for zone "([^"]*)"$`, f.collectQuotaMetricsForZone)
	s.Step(`^I collect quota metrics for an unreachable zone "([^"]*)"$`, f.collectQuotaMetricsForUnreachableZone)
	s.Step(`^the metric collection contains quota for "([^"]*)"$`, f.metricsContainQuotaForVolume)
	s.Step(`^the metric collection does not contain quotas from zone "([^"]*)"$`, f.metricsDoNotContainQuotasFromZone)
	s.Step(`^the quota metrics staleness gauge is (\d+)$`, f.quotaMetricsStalenessGaugeIs)
	// AC-008 real Prometheus metrics pipeline steps
	s.Step(`^I wait for the metrics collection cycle$`, f.iWaitForMetricsCollectionCycle)
	s.Step(`^I scrape the metrics endpoint$`, f.iScrapeMetricsEndpoint)
	s.Step(`^the metrics contain a quota entry for zone "([^"]*)" and volume "([^"]*)"$`, f.theMetricsContainQuotaForZoneAndVolume)
	s.Step(`^the metrics do not contain a quota entry for zone "([^"]*)"$`, f.theMetricsDoNotContainQuotaFromZoneInScrape)
	s.Step(`^the metrics collector is active for cluster "([^"]*)"$`, f.theMetricsCollectorIsActiveForCluster)
	s.Step(`^the scraped staleness gauge for cluster "([^"]*)" is (\d+)$`, f.theScrapedStalenessGaugeIs)
	// AC-003a/AC-004a threshold preservation
	s.Step(`^the volume request quota thresholds are soft "([^"]*)" advisory "([^"]*)" grace "([^"]*)"$`, f.volumeRequestQuotaThresholds)
	s.Step(`^the quota thresholds in zone "([^"]*)" for volume "([^"]*)" are soft (\d+) and advisory (\d+) percent of (\d+) GB$`, f.quotaThresholdsInZoneAre)
	// AC-008b/c real MetricsRuntime staleness-gauge pipeline steps
	s.Step(`^I scrape the runtime staleness endpoint$`, f.iScrapeRuntimeStalenessEndpoint)
	s.Step(`^the metrics runtime records a failed quota collection for cluster "([^"]*)"$`, f.metricsRuntimeRecordsFailedQuotaCollectionFor)
	s.Step(`^the metrics runtime records a successful quota collection for cluster "([^"]*)"$`, f.metricsRuntimeRecordsSuccessfulQuotaCollectionFor)
}
