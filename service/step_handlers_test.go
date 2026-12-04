// Copyright © 2019-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dell/csi-powerscale/v2/service/mock/k8s"
	csmlog "github.com/dell/csmlog"

	isiapi "github.com/dell/gopowerscale/api"
	"github.com/gorilla/mux"
	"google.golang.org/grpc/codes"
)

var (
	debug bool

	stepHandlersErrors struct {
		FindVolumeIDError             bool
		GetVolByIDError               bool
		GetStoragePoolsError          bool
		GetStatisticsError            bool
		CreateSnapshotError           bool
		RemoveVolumeError             bool
		InstancesError                bool
		VolInstanceError              bool
		StatsError                    bool
		StartingTokenInvalidError     bool
		GetSnapshotError              bool
		DeleteSnapshotError           bool
		ExportNotFoundError           bool
		VolumeNotExistError           bool
		CreateQuotaError              bool
		UpdateQuotaError              bool
		CreateExportError             bool
		GetExportInternalError        bool
		GetExportByIDNotFoundError    bool
		DirectoryBackedExportMode     bool
		UnexportError                 bool
		DeleteQuotaError              bool
		QuotaNotFoundError            bool
		InvalidQuotaError             bool
		QuotaDifferentSize            bool
		DeleteVolumeError             bool
		GetJobsInternalError          bool
		GetPolicyInternalError        bool
		GetTargetPolicyInternalError  bool
		GetTargetPolicyNotFound       bool
		count                         int
		countMutex                    sync.Mutex
		counter                       int
		counterMutex                  sync.Mutex
		reprotectCount                int
		reprotectTPCount              int
		failoverTPCount               int
		failoverCount                 int
		jobCount                      int
		getPolicyTPCount              int
		getPolicyInternalErrorTPCount int
		getPolicyNotFoundTPCount      int
		getSpgCount                   int
		getSpgTPCount                 int
		getExportCount                int
		ModifyPolicyCount             int
		GetPolicyNotFoundError        bool
		DeletePolicyError             bool
		DeletePolicyInternalError     bool
		DeletePolicyNotAPIError       bool
		CreatePolicyError             bool
		QuotaScanError                bool
		JobReportErrorNotFound        bool
		FailedStatus                  bool
		UnknownStatus                 bool
		UpdatePolicyError             bool
		ModifyPolicyError             bool
		Reprotect                     bool
		ReprotectTP                   bool
		Failover                      bool
		FailoverTP                    bool
		GetPolicyError                bool
		Jobs                          bool
		RunningJob                    bool
		GetSpgErrors                  bool
		GetSpgTPErrors                bool
		GetExportPolicyError          bool
		PodmonControllerProbeError    bool
		PodmonNodeProbeError          bool
		PodmonVolumeError             bool
		PodmonVolumeStatisticsError   bool
		PodmonNoNodeIDError           bool
		PodmonNoVolumeNoNodeIDError   bool
		ModifyLastAttempt             bool
		PodmonInvalidNodeIDError      bool
		PodmonInvalidVolumeIDError    bool
		CreateWritableSnapshotError   bool
		SnapshotDependencyError       bool
		WritableSnapshotExists        bool
		NoReportsFound                bool
		GetReportsByPolicyNameError   bool

		// mTLS-related mock flags (ER-K8S-BR99506-001-powerscale-mtls-nfs-transport)
		TLSCapabilityError          bool
		TLSCapabilityNotSupported   bool
		TLSCapabilitySupported      bool
		NFSTLSSettingsError         bool
		NFSTLSSettingsNotConfigured bool
		NFSTLSSettingsConfigured    bool
		ExportXprtsecError          bool
		ExportXprtsecValue          string
		ClusterNFSTLSSupported      bool
		ClusterOneFSVersion         string
	}
)

// This file contains HTTP handlers for mocking to the Isilon OneFS REST API.
var (
	isilonRouter                  http.Handler
	testControllerHasNoConnection bool
	testNodeHasNoConnection       bool
	once                          sync.Once
)

// getFileHandler returns an http.Handler that
func getHandler() http.Handler {
	handler := http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			csmlog.Infof("handler called: %s %s", r.Method, r.URL)
			if isilonRouter == nil {
				getRouter().ServeHTTP(w, r)
			}
		},
	)

	debug = false

	return handler
}

func getRouter() http.Handler {
	isilonRouter := mux.NewRouter()
	isilonRouter.HandleFunc("/platform/latest/", handleNewAPI)
	isilonRouter.HandleFunc("/platform/1/", handleNewAPI)
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleExportUpdate).Methods("PUT")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/{export_id}", handleModifyExport).Methods("PUT")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/{export_id}", handleUnexportPath).Methods("DELETE").Queries("zone", "System")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/47", handleGetSnapshotExportByID).Methods("GET")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/{id}", handleGetExportByID).Methods("GET")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleCreateExport).Methods("POST")
	// Do NOT change the sequence of the following four lines, the first three are subsets of the fourth
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleGetExportWithPathAndZone).Methods("GET").Queries("path", "/ifs/data/csi-isilon/volume1", "zone", "System")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleGetSharedExportWithPathAndZone).Methods("GET").Queries("path", "/ifs/data/csi-isilon", "zone", "System")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleGetExportsWithLimit).Methods("GET").Queries("limit", "")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleGetExportsWithResume).Methods("GET").Queries("resume", "")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleGetSnapshotExportWithPathAndZone).Methods("GET").Queries("path", "/ifs/.snapshot/existent_snapshot_name/data/yian/nfs_1", "zone", "System")
	isilonRouter.HandleFunc("/platform/1/protocols/nfs/exports/", handleGetExports).Methods("GET")
	isilonRouter.HandleFunc("/platform/2/protocols/nfs/exports/", handleGetExports).Methods("GET")
	isilonRouter.HandleFunc("/platform/3/statistics/current", handleStatistics)
	isilonRouter.HandleFunc("/platform/3/statistics/summary/client", handleIOInProgress).Methods("GET")
	isilonRouter.HandleFunc("/platform/3/cluster/config/", handleGetClusterConfig)
	// Handler for namespace ListVolumes API (used by gopowerscale.Client.ListVolumes)
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/", handleListFilesystems).Methods("GET")
	// Do NOT change the sequence of the following lines, the first is the subset of the second,
	// thus if the sequence is reversed, the query with "metadata" will be wrongly resolved.
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/{volume_id}", handleGetVolumeSize).Methods("GET").Queries("detail", "size", "max-depth", "-1")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/volume1", handleGetExistentVolumeMetadata).Methods("GET").Queries("metadata", "")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/volume2", handleGetExistentVolume).Methods("GET")
	isilonRouter.HandleFunc("/namespace/volume2/test/tmp/datadir", handleGetExistentVolumePath).Methods("GET")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/volume1", handleCopySnapshot).Methods("PUT").
		Headers("X-Isi-Ifs-Copy-Source", "/namespace/ifs/.snapshot/existent_snapshot_name/data/csi-isilon/nfs_1").Queries("merge", "True")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/volume1", handleCopySnapshot).Methods("PUT").
		Headers("X-Isi-Ifs-Copy-Source", "/namespace/ifs/.snapshot/existent_snapshot_name_4/data/csi-isilon/nfs_4").Queries("merge", "True")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/volume1", handleCopyVolume).Methods("PUT").
		Headers("X-Isi-Ifs-Copy-Source", "/namespace/ifs/data/csi-isilon/volume2").Queries("merge", "True")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/volume1", handleVolumeCreation).Methods("PUT")
	isilonRouter.HandleFunc("/platform/5/quota/license/", handleGetQuotaLicense).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/quota/quotas/{quota_id}", handleGetQuotaByID).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/quota/quotas", handleGetQuotaByPath).Methods("GET").Queries("path", "/ifs/data/csi-isilon/volume1/")
	isilonRouter.HandleFunc("/platform/1/quota/quotas/", handleCreateQuota).Methods("POST")
	isilonRouter.HandleFunc("/platform/1/quota/quotas/{quota_id}", handleDeleteQuotaByID).Methods("DELETE")
	isilonRouter.HandleFunc("/platform/1/quota/quotas/{quota_id}", handleUpdateQuotaByID).Methods("PUT")
	isilonRouter.HandleFunc("/namespace/ifs/.csi-k8s-12345678-tracking-dir/snapVol3", handleDeleteVolume).Methods("DELETE").Queries("recursive", "true")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/{volume_id}", handleDeleteVolume).Methods("DELETE").Queries("recursive", "true")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/{id}", handleGetVolume).Methods("GET").Queries("metadata", "")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/{id}", handleGetVolumeWithoutMetadata).Methods("GET")
	isilonRouter.HandleFunc("/namespace/ifs/data/csi-isilon/{id}", handleVolumeCreation).Methods("PUT")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/", handleCreateSnapshot).Methods("POST")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/create_snapshot_name/", handleGetNonexistentSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/1/", handleGetNonexistentSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/existent_snapshot_name/", handleGetExistentSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/existent_snapshot_name_4/", handleGetExistentSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/existent_comp_snapshot_name/", handleGetExistentCompatibleSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/3/", handleGetExistentCompatibleSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/{snapshot_id}/", handleDeleteSnapshot).Methods("DELETE")
	isilonRouter.HandleFunc("/platform/1/snapshot/snapshots/{snapshot_id}/", handleGetSnapshotByID).Methods("GET")
	isilonRouter.HandleFunc("/namespace/ifs/.snapshot/{snapshot_name}/data/csi-isilon/{volume_id}", handleGetSnapshotSize).Methods("GET").Queries("detail", "size", "max-depth", "-1")
	isilonRouter.HandleFunc("/platform/11/sync/policies/", handleCreatePolicy).Methods("POST")
	isilonRouter.HandleFunc("/platform/11/sync/policies/", handleGetPoliciesByName).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/policies/{id}", handleGetPoliciesByName).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/policies/{name}", handleGetPoliciesByName).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/jobs/", handleGetJobs).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/jobs/{id}", handleGetJobs).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/jobs/", handleSyncJob).Methods("POST")
	isilonRouter.HandleFunc("/platform/11/sync/target/policies/", handleGetTargetPoliciesByName).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/target/policies/{id}", handleGetTargetPoliciesByName).Methods("GET")
	isilonRouter.HandleFunc("/platform/11/sync/policies/{id}", handleUpdatePolicy).Methods("PUT")
	isilonRouter.HandleFunc("/platform/11/sync/target/policies/{id}", handleBreakAssociation).Methods("DELETE")
	isilonRouter.HandleFunc("/platform/11/sync/policies/{id}", handleDeletePolicy).Methods("DELETE")
	isilonRouter.HandleFunc("/platform/11/sync/target/policies/{id}", handleAllowWrites).Methods("PUT")
	isilonRouter.HandleFunc("/platform/11/sync/reports/", handleGetReportsByPolicy).Methods("GET").Queries("policy_name", "csi-prov-test-19743d82-192-168-111-25-Five_Minutes", "sort", "end_time", "reports_per_policy", "1")
	isilonRouter.HandleFunc("/namespace/ifs/data/yian/.csi-existent_snapshot_name-tracking-dir/snapVol1", handleGetExistentSnapshotVolume).Methods("GET")
	isilonRouter.HandleFunc("/namespace/ifs/data/yian/.csi-existent_snapshot_name-tracking-dir", handleCreateVolumeFromSnapshot).Methods("PUT")
	isilonRouter.HandleFunc("/namespace/ifs/data/yian/.csi-existent_snapshot_name-tracking-dir/snapVol2", handleCreateVolumeFromSnapshot).Methods("PUT")
	isilonRouter.HandleFunc("/namespace/ifs/.csi-k8s-12345678-tracking-dir", handleGetExistentVolumeFromSnapshotMetadata).Methods("GET").Queries("metadata", "")
	isilonRouter.HandleFunc("/namespace/ifs/.csi-k8s-12345678-tracking-dir", handleGetExistentVolumeFromSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/namespace/ifs/.csi-k8s-12345678-tracking-dir/snapVol3", handleGetExistentVolumeFromSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/zones/System", handleGetZoneByName).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/zones", handleGetZoneList).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/zones/", handleGetZoneList).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/zones/tenant-a", handleGetTenantZone).Methods("GET")
	isilonRouter.HandleFunc("/platform/1/zones/{zone}", handleGetUnknownZone).Methods("GET")
	// ER-K8S-BR20927-001-powerscale-writable-snapshots: Writable snapshot endpoints
	isilonRouter.HandleFunc("/platform/14/snapshot/writable/", handleCreateWritableSnapshot).Methods("POST")
	isilonRouter.HandleFunc("/platform/14/snapshot/writable/{path:.*}", handleGetWritableSnapshot).Methods("GET")
	isilonRouter.HandleFunc("/platform/14/snapshot/writable/{path:.*}", handleDeleteWritableSnapshot).Methods("DELETE")
	return isilonRouter
}

// handleNewApi implements GET /platform/latest
func handleNewAPI(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.Write([]byte("{\"latest\": \"5.1\"}"))
}

func handleGetZoneByName(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/snapshot/get_zone_by_name.txt"))
}

// handleGetZoneList implements GET /platform/1/zones
func handleGetZoneList(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/snapshot/get_zone_list.txt"))
}

// handleGetTenantZone implements GET /platform/1/zones/tenant-a
func handleGetTenantZone(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"zones":[{"id":"tenant-a","name":"tenant-a","path":"/ifs/tenant-a","zone_id":2}]}`))
}

// handleGetUnknownZone implements GET /platform/1/zones/{zone} for a zone that does not exist
func handleGetUnknownZone(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(`{"errors":[{"code":"AEC_NOT_FOUND","message":"Zone not found"}]}`))
}

// handleExports implements GET /platform/2/protocols/nfs/exports
func handleGetExports(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Write(readFromFile("mock/export/get_all_exports_including_volume2.txt"))
}

// handleCreateExport implements POST /platform/2/protocols/nfs/exports
func handleCreateExport(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.CreateExportError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Write(readFromFile("mock/export/create_export_557.txt"))
}

// handleGetClusterConfig implements GET /platform/3/cluster/config/
func handleGetClusterConfig(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection || testNodeHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/cluster/get_cluster_config.txt"))
}

// handleListFilesystems implements GET /namespace/ifs/data/csi-isilon/
// This handler is used by gopowerscale.Client.ListVolumes via ContainerChildrenList.
// It supports pagination with resume tokens and handles the invalid token error case.
func handleListFilesystems(w http.ResponseWriter, r *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	resume := r.URL.Query().Get("resume")
	limit := r.URL.Query().Get("limit")

	// Handle invalid resume token error case
	if stepHandlersErrors.StartingTokenInvalidError && resume != "" {
		w.WriteHeader(http.StatusBadRequest)
		w.Write(readFromFile("mock/export/get_exports_with_invalid_resume.txt"))
		return
	}

	// Success path - return valid ContainerChildList JSON
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	// If resume token is provided and valid (e.g., "1-1-MAAA1"), return second page (empty)
	if resume == "1-1-MAAA1" {
		w.Write(readFromFile("mock/namespace/list_filesystems_page2.txt"))
		return
	}

	// If limit is specified, return response with resume token for pagination
	if limit != "" && limit != "0" {
		w.Write(readFromFile("mock/namespace/list_filesystems_with_resume.txt"))
		return
	}

	// Default: return first page without resume token
	w.Write(readFromFile("mock/namespace/list_filesystems.txt"))
}

// handleExportUpdate implements PUT /platform/2/protocols/nfs/exports
func handleExportUpdate(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("{\"digest\": \"e86d27f991a5597e0b3fbd51269a2636\"}"))
}

func readFromFile(relativeFilePath string) []byte {
	var data []byte
	var err error
	if data, err = os.ReadFile(relativeFilePath); err != nil {
		panic(fmt.Sprintf("failed to read mock file '%s'", relativeFilePath))
	}
	return data
}

// handleGetVolume implements GET /namespace/ifs/data/csi-isilon/volume1
func handleGetVolumeWithoutMetadata(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	if stepHandlersErrors.VolumeNotExistError {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/volume/get_non_existent_volume.txt"))
	}
	w.Write(readFromFile("mock/volume/get_volume2_without_metadata.txt"))
}

// handleGetExportByID implements GET /platform/2/protocols/nfs/exports/{id}
func handleGetExportByID(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.GetExportByIDNotFoundError {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/export/export_not_found_by_id.txt"))
		return
	}
	if stepHandlersErrors.DirectoryBackedExportMode {
		w.Write(readFromFile("mock/export/get_shared_export_557.txt"))
		return
	}
	w.Write(readFromFile("mock/export/get_export_557.txt"))
}

// handleVolumeCreation implements PUT /namespace/volume1
func handleVolumeCreation(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.InstancesError {
		writeError(w, "Error retrieving Volume", http.StatusRequestTimeout, codes.Internal)
		return
	}
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.Write([]byte("{\"digest\": \"e86d27f991a5597e0b3fbd51269a2636\"}"))
}

// handleGetExistentVolumeMetadata implements GET /namespace/ifs/data/csi-isilon/volume1?metadata
func handleGetExistentVolumeMetadata(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.Write([]byte("{\"attrs\": [{}]}"))
}

// handleGetVolume implements GET /namespace/ifs/data/csi-isilon/volume1?metadata
func handleGetVolume(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.VolInstanceError {
		writeError(w, "Error retrieving Volume", http.StatusRequestTimeout, codes.Internal)
		return
	}
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.Write([]byte("{\"attrs\": [{}]}"))
}

// handleGetExistentVolume implements GET /namespace/ifs/data/csi-isilon/volume2?metadata
func handleGetExistentVolume(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/volume/get_volume2_without_metadata.txt"))
}

// handleGetExistentVolume implements GET  /namespace/volume2/test/tmp/datadir
func handleGetExistentVolumePath(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/volume/get_volume2_without_metadata.txt"))
}

// handleGetQuotaLicense implements GET /platform/5/quota/license
func handleGetQuotaLicense(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/quota/get_quota_license.txt"))
}

// handleCreateQuota implements POST /platform/1/quota/quotas
func handleCreateQuota(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.CreateQuotaError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
	w.Write(readFromFile("mock/quota/create_quota.txt"))
}

// handleDeleteQuotaByID implements DELETE /platform/1/quota/quotas/AABpAQEAAAAAAAAAAAAAQA0AAAAAAAAA
func handleDeleteQuotaByID(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.DeleteQuotaError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.QuotaNotFoundError {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write(readFromFile("mock/quota/quota_not_found.txt"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

// handleGetQuota implements GET /platform/1/quota/quotas/WACnAAEAAAAAAAAAAAAAQBUPAAAAAAAA
func handleGetQuotaByID(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.QuotaNotFoundError {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/quota/quota_not_found.txt"))
		return
	}
	mockQuota := "mock/quota/get_quota_by_id_8gb.txt"
	if stepHandlersErrors.QuotaDifferentSize {
		mockQuota = "mock/quota/get_quota_by_id_4gb.txt"
	}
	w.Write(readFromFile(mockQuota))
}

// handleGetQuota implements GET /platform/1/quota/quotas?path=/ifs/data/csi-isilon/volume1/
func handleGetQuotaByPath(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.QuotaNotFoundError {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/quota/quota_not_found.txt"))
		return
	}
	if stepHandlersErrors.InvalidQuotaError {
		w.Write(readFromFile("mock/quota/invalid_quota.txt"))
		return
	}
	w.Write(readFromFile("mock/quota/get_quota_by_id_8gb.txt"))
}

// handleUpdateQuotaByID implements PUT /platform/1/quota/quotas/AABpAQEAAAAAAAAAAAAAQA0AAAAAAAAA
func handleUpdateQuotaByID(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.UpdateQuotaError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

// handleUnexportPath implements DELETE /platform/2/protocols/nfs/exports/43?zone=System
func handleUnexportPath(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.UnexportError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

// handleDeleteVolume implements DELETE /namespace/ifs/data/csi-isilon/volume2?recursive=true
func handleDeleteVolume(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.DeleteVolumeError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

// handleModifyExport implements GET /platform/2/protocols/nfs/exports/{id}
func handleModifyExport(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

func handleIOInProgress(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection || testNodeHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write(readFromFile("mock/statistics/IO_not_inprogress.txt"))
}

// handleStatistics implements GET /platform/3/statistics
func handleStatistics(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.InstancesError {
		writeError(w, "Error retrieving Statistics", http.StatusRequestTimeout, codes.Internal)
		return
	}
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	var str string
	if stepHandlersErrors.StatsError {
		str = "{ \"stats\": [{ \"devid\": 0, \"error\": \"Error\", \"error_code\": 1234,\"key\": \"ifs.bytes.avail\", " +
			"\"time\": 1565035610,\"value\": 81224996814848 }] }"
	} else {
		str = "{ \"stats\": [{ \"devid\": 0, \"error\": null, \"error_code\": null,\"key\": \"ifs.bytes.avail\", " +
			"\"time\": 1565035610,\"value\": 81224996814848 }] }"
	}
	w.Write([]byte(str))
}

// handleGetSharedExportWithPathAndZone GET /platform/2/protocols/nfs/exports?path=/ifs/data/csi-isilon&zone=System
func handleGetSharedExportWithPathAndZone(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.ExportNotFoundError {
		w.Write(readFromFile("mock/export/get_export_not_found.txt"))
		return
	}
	w.Write(readFromFile("mock/export/get_export_557.txt"))
}

// handleGetExportWithPathAndZone GET /platform/2/protocols/nfs/exports?path=/ifs/data/csi-isilon/volume1&zone=System
func handleGetExportWithPathAndZone(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportPolicyError {
		defer func() {
			stepHandlersErrors.getExportCount++
		}()
		switch stepHandlersErrors.getExportCount {
		case 0:
			w.WriteHeader(http.StatusInternalServerError)
			return
			// w.Write(readFromFile("mock/export/get_export_557.txt"))
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
			return

		}
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.ExportNotFoundError {
		w.Write(readFromFile("mock/export/get_export_not_found.txt"))
		return
	}
	w.Write(readFromFile("mock/export/get_export_557.txt"))
}

// handleExportGetId implements GET /platform/2/protocols/nfs/exports?limit=2
func handleGetExportsWithLimit(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Write(readFromFile("mock/export/get_exports_with_limit.txt"))
}

// handleExportGetId implements GET /platform/2/protocols/nfs/exports?resume=1-1-MAAA1
func handleGetExportsWithResume(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.StartingTokenInvalidError {
		w.WriteHeader(http.StatusBadRequest)
		w.Write(readFromFile("mock/export/get_exports_with_invalid_resume.txt"))
		return
	}
	w.Write(readFromFile("mock/export/get_exports_with_resume.txt"))
}

// handleGetSnapshotByID implements GET /platform/1/snapshot/snapshots/{snapshot_id}
// This function regards snapshot id 404 as an unexisted snapshot id
func handleGetSnapshotByID(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	snapID := vars["snapshot_id"]

	fileName := "get_existent_snapshot_2.txt"
	if snapID == "4" {
		fileName = "get_existent_snapshot_4.txt"
	}

	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetSnapshotError == true {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if strings.Contains(r.URL.String(), "/404") {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/snapshot/get_non_existent_snapshot.txt"))
	}
	w.Write(readFromFile(fmt.Sprintf("mock/snapshot/%s", fileName)))
}

// handleDeleteVolume implements DELETE /platform/1/snapshot/snapshots/{snapshot_id}
// This function regards snapshot id 404 as an unexisted snapshot id
func handleDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.DeleteSnapshotError == true {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.SnapshotDependencyError == true {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"errors":[{"code":"AEC_CONFLICT","message":"Snapshot has dependent writable volumes"}]}`))
		return
	}
	if strings.Contains(r.URL.String(), "/404") {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/snapshot/get_non_existent_snapshot.txt"))
	}
	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

// Write an error code to the response writer
func writeError(w http.ResponseWriter, message string, httpStatus int, _ codes.Code) {
	w.WriteHeader(httpStatus)
	resp := isiapi.JSONError{StatusCode: 200, Err: []isiapi.Error{{Code: "", Field: "", Message: ""}}}
	resp.Err[0].Message = message
	resp.StatusCode = httpStatus
	encoder := json.NewEncoder(w)
	err := encoder.Encode(resp)
	if err != nil {
		csmlog.Infof("error encoding json: %s\n", err.Error())
	}
}

// handleCreateSnapshot implements POST /platform/1/snapshot/snapshots/
func handleCreateSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.CreateSnapshotError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Write(readFromFile("mock/snapshot/create_snapshot.txt"))
}

// handleGetNonexistentSnapshot implements GET /platform/1/snapshot/snapshots/create_snapshot_name/
func handleGetNonexistentSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	writeError(w, "Error retrieving Snapshot", http.StatusNotFound, codes.NotFound)
	w.Write(readFromFile("mock/snapshot/get_non_existent_snapshot.txt"))
}

// handleGetExistentSnapshot implements GET /platform/1/snapshot/snapshots/existent_snapshot_name/
func handleGetExistentSnapshot(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	p = strings.TrimSuffix(p, "/")
	snapName := filepath.Base(p)
	fileName := "get_existent_snapshot_2.txt"
	if snapName == "existent_snapshot_name_4" {
		fileName = "get_existent_snapshot_4.txt"
	}

	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.Write(readFromFile(fmt.Sprintf("mock/snapshot/%s", fileName)))
}

// handleGetExistentCompatibleSnapshot implements GET /platform/1/snapshot/snapshots/existent_comp_snapshot_name/
func handleGetExistentCompatibleSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.Write(readFromFile("mock/snapshot/get_existent_compatible_snapshot.txt"))
}

// handleCopySnapshot implements PUT /namespace/ifs/data/csi-isilon/volume1?merge=True
// X-Isi-Ifs-Copy-Source: /namespace/ifs/.snapshot/existent_snapshot_name/data/csi-isilon/nfs_1
func handleCopySnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	// w.Write(readFromFile("mock/create_snapshot.txt"))
}

// handleCopyVolume implements PUT /namespace/ifs/data/csi-isilon/volume1?merge=True
// X-Isi-Ifs-Copy-Source: /namespace/ifs/data/csi-isilon/volume2
func handleCopyVolume(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	// w.Write(readFromFile("mock/create_snapshot.txt"))
}

// handleGetSnapshotSize implements GET /namespace/ifs/.snapshot/{snapshot_name}/data/csi-isilon/{volume_id}?detail=size&max-depth=-1
func handleGetSnapshotSize(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.Write(readFromFile("mock/snapshot/get_snapshot_size.txt"))
}

// handleGetVolumeSize implements GET /namespace/ifs/data/csi-isilon/{volume_id}?detail=size&max-depth=-1
func handleGetVolumeSize(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.Write(readFromFile("mock/volume/get_volume_size.txt"))
}

func handleGetPoliciesByName(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.Reprotect {
		defer func() {
			stepHandlersErrors.reprotectCount++
		}()
		switch stepHandlersErrors.reprotectCount {
		case 1:
			w.Write(readFromFile("mock/policy/get_policies.txt"))
		case 2:
			w.Write(readFromFile("mock/policy/get_policies.txt"))
		case 3:
			w.Write(readFromFile("mock/policy/get_policies.txt"))
		}
	}

	if stepHandlersErrors.GetSpgErrors {
		defer func() {
			stepHandlersErrors.getSpgCount++
		}()
		if stepHandlersErrors.getSpgCount%2 == 0 {
			w.Write(readFromFile("mock/policy/get_policies.txt"))
		} else {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

	}

	if stepHandlersErrors.Failover {
		defer func() {
			stepHandlersErrors.failoverCount++
		}()
		switch stepHandlersErrors.failoverCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_policies.txt"))
		case 1:
			w.Write(readFromFile("mock/policy/get_policies.txt"))
		case 2:
			writeError(w, "", http.StatusNotFound, codes.NotFound)
		}
	}
	if stepHandlersErrors.UpdatePolicyError || stepHandlersErrors.ModifyPolicyError {
		w.Write(readFromFile("mock/policy/get_policies.txt"))
	}

	if stepHandlersErrors.GetPolicyError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.GetPolicyInternalError {
		writeError(w, "", http.StatusInternalServerError, codes.Internal)
		return
	}

	if stepHandlersErrors.GetPolicyNotFoundError {
		writeError(w, "", http.StatusNotFound, codes.NotFound)
	}

	if stepHandlersErrors.InstancesError || stepHandlersErrors.QuotaNotFoundError ||
		stepHandlersErrors.VolumeNotExistError || stepHandlersErrors.CreateExportError ||
		stepHandlersErrors.GetExportPolicyError || !stepHandlersErrors.VolumeNotExistError {
		w.Write(readFromFile("mock/policy/get_policies.txt"))
	}

	defer func() {
		stepHandlersErrors.counterMutex.Lock()
		stepHandlersErrors.counter++
		stepHandlersErrors.counterMutex.Unlock()
	}()

	if stepHandlersErrors.counter%2 == 0 {
		w.Write(readFromFile("mock/policy/get_policies2.txt"))
	} else {
		w.Write(readFromFile("mock/policy/get_policies.txt"))
	}
}

func handleGetJobs(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.GetJobsInternalError {
		writeError(w, "", http.StatusInternalServerError, codes.Internal)
		return
	}
	if stepHandlersErrors.Jobs {
		defer func() {
			stepHandlersErrors.failoverCount++
		}()
		switch stepHandlersErrors.failoverCount {
		case 0:
			w.Write(readFromFile("mock/jobs/empty.json"))
		case 1:
			writeError(w, "", http.StatusInternalServerError, codes.Internal)
		}
	}
	if stepHandlersErrors.RunningJob {
		w.Write(readFromFile("mock/jobs/running.json"))
	}
	w.Write(readFromFile("mock/jobs/empty.json"))
}

func handleSyncJob(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.GetJobsInternalError {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	if stepHandlersErrors.QuotaScanError || stepHandlersErrors.JobReportErrorNotFound ||
		stepHandlersErrors.UpdatePolicyError {
		writeError(w, "is in an error state. Please resolve it and retry", http.StatusNotFound, codes.Internal)
		return
	}

	w.Write(readFromFile("mock/jobs/created.json"))
}

func handleGetTargetPoliciesByName(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.GetTargetPolicyInternalError {
		writeError(w, "", http.StatusInternalServerError, codes.Internal)
		return
	}

	if stepHandlersErrors.ReprotectTP {
		defer func() {
			stepHandlersErrors.reprotectTPCount++
		}()
		switch stepHandlersErrors.reprotectTPCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 1:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 2:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		default:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		}
	}

	if stepHandlersErrors.Reprotect {
		defer func() {
			stepHandlersErrors.reprotectCount++
		}()

		switch stepHandlersErrors.reprotectCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 4:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 5:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		default:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		}
	}

	if stepHandlersErrors.GetPolicyError {
		defer func() {
			stepHandlersErrors.getPolicyTPCount++
		}()
		switch stepHandlersErrors.getPolicyTPCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 1:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 2:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		default:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		}
	}

	if stepHandlersErrors.GetPolicyInternalError {
		defer func() {
			stepHandlersErrors.getPolicyInternalErrorTPCount++
		}()
		switch stepHandlersErrors.getPolicyInternalErrorTPCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 1:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 2:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		default:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		}
	}

	if stepHandlersErrors.GetPolicyNotFoundError {
		defer func() {
			stepHandlersErrors.getPolicyNotFoundTPCount++
		}()
		switch stepHandlersErrors.getPolicyNotFoundTPCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 1:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 2:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		default:
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		}
	}

	if stepHandlersErrors.GetSpgTPErrors {
		defer func() {
			stepHandlersErrors.getSpgTPCount++
		}()
		if stepHandlersErrors.getSpgTPCount%2 == 0 {
			w.Write(readFromFile("mock/policy/get_target_policies.txt"))
		} else {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

	}

	if stepHandlersErrors.FailoverTP {
		defer func() {
			stepHandlersErrors.failoverTPCount++
		}()
		switch stepHandlersErrors.failoverTPCount {
		case 0:
			w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
		case 1:
			writeError(w, "", http.StatusInternalServerError, codes.Internal)
			return
		case 2:
			w.WriteHeader(http.StatusNotFound)
			return
		}
	}
	if stepHandlersErrors.FailedStatus {
		w.Write(readFromFile("mock/policy/tp_failed.txt"))
	}

	if stepHandlersErrors.UnknownStatus {
		w.Write(readFromFile("mock/policy/empty.txt"))
	}

	if stepHandlersErrors.DeletePolicyError {
		w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
	}

	if stepHandlersErrors.CreatePolicyError {
		w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
	}

	defer func() {
		stepHandlersErrors.countMutex.Lock()
		stepHandlersErrors.count++
		stepHandlersErrors.countMutex.Unlock()
	}()
	if stepHandlersErrors.count%2 == 0 {
		w.Write(readFromFile("mock/policy/get_target_policies.txt"))
	} else {
		w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
	}
}

func handleCreatePolicy(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.CreatePolicyError {
		writeError(w, "", http.StatusNotFound, codes.Internal)
		return
	}

	w.Write(readFromFile("mock/policy/get_policies.txt"))
}

func handleUpdatePolicy(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.UpdatePolicyError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.ModifyPolicyError {
		defer func() {
			stepHandlersErrors.ModifyPolicyCount++
		}()
		if stepHandlersErrors.ModifyPolicyCount%2 == 0 {
			w.Write(readFromFile("mock/policy/get_policies2.txt"))
		} else {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}

	w.Write(readFromFile("mock/policy/get_policies2.txt"))
}

func handleBreakAssociation(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.DeletePolicyError {
		writeError(w, "", http.StatusNotFound, codes.Internal)
		// return
	}
	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

func handleAllowWrites(w http.ResponseWriter, _ *http.Request) {
	w.Write(readFromFile("mock/policy/get_target_policies2.txt"))
}

func handleDeletePolicy(w http.ResponseWriter, _ *http.Request) {
	if stepHandlersErrors.DeletePolicyError {
		writeError(w, "", http.StatusNotFound, codes.Internal)
		return
	}

	if stepHandlersErrors.DeletePolicyInternalError {
		writeError(w, "", http.StatusInternalServerError, codes.Internal)
		return
	}
	if stepHandlersErrors.DeletePolicyNotAPIError {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	// response body is empty
	w.Write([]byte(""))
}

// handleGetReportsByPolicy implements GET /platform/11/sync/reports/?policy_name=csi-prov-test-19743d82-192-168-111-25-Five_Minutes&sort=end_time&reports_per_policy=1"
func handleGetReportsByPolicy(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	if stepHandlersErrors.GetReportsByPolicyNameError {
		writeError(w, "", http.StatusInternalServerError, codes.Internal)
		return
	}

	if stepHandlersErrors.NoReportsFound {
		w.Write([]byte(`{"reports": [], "resume": null, "total": 0}`))
		return
	}

	if stepHandlersErrors.QuotaScanError {
		writeError(w, "", http.StatusInternalServerError, codes.Internal)
		return
	}

	if stepHandlersErrors.JobReportErrorNotFound {
		w.Write(readFromFile("mock/report/get_report_no_error.txt"))
		return
	}

	w.Write(readFromFile("mock/report/get_report_by_policy.txt"))
}

// handleGetExistentSnapshotVolume implements GET /namespace/ifs/data/csi-isilon/childZone/.csi-existent_snapshot_name_4-tracking-dir/volume1
func handleGetExistentSnapshotVolume(_ http.ResponseWriter, _ *http.Request) {
	// response body is true
	// w.Write([]byte("true"))
}

// handleCreateVolumeFromSnapshot implements PUT /namespace/ifs/data/csi-isilon/childZone/.csi-existent_snapshot_name_4-tracking-dir
func handleCreateVolumeFromSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
}

// handleGetSnapshotExportWithPathAndZone GET /platform/2/protocols/nfs/exports/?path=/ifs/.snapshot/existent_snapshot_name_4/data/csi-isilon/childZone/nfs_4&zone=System
func handleGetSnapshotExportWithPathAndZone(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Write(readFromFile("mock/export/get_exports_snapVol2.txt"))
}

// handleGetSnapshotExportByID implements GET /platform/2/protocols/nfs/exports/47
func handleGetSnapshotExportByID(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.GetExportInternalError {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stepHandlersErrors.GetExportByIDNotFoundError {
		w.WriteHeader(http.StatusNotFound)
		w.Write(readFromFile("mock/export/export_not_found_by_id.txt"))
		return
	}
	w.Write(readFromFile("mock/export/get_export_snapVol3.txt"))
}

// handleGetExistentVolumeFromSnapshot implements GET namespace/ifs/.csi-k8s-12345678-tracking-dir
func handleGetExistentVolumeFromSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// handleGetExistentVolumeFromSnapshotMetadata implements GET /namespace/ifs/.csi-k8s-12345678-tracking-dir?metadata
func handleGetExistentVolumeFromSnapshotMetadata(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}

	w.Write([]byte("{\"attrs\":[{\"name\":\"att1\",\"value\":\"val1\"},{\"name\":\"att2\",\"value\":\"val2\"}]}"))
}

func MockK8sAPI() {
	fmt.Println("mocking k8s api begun")
	once.Do(func() {
		fmt.Println("create mock server only once")
		http.HandleFunc("/api/v1/nodes/", noderesponse)

		// http://127.0.0.1:36443/array-status/cluster1
		http.HandleFunc("/array-status/cluster1/", apiResponse)

		// NOTE: This previously relied on `time.Sleep(15)` (15 *nanoseconds*,
		// missing a unit multiplier - effectively a no-op) before launching
		// http.ListenAndServe in a goroutine, with no further synchronization.
		// That made the mock K8s API server startup racy: callers could issue
		// requests to 127.0.0.1:36443 before the listener was bound, causing
		// intermittent "connection refused" / "resource not found" failures
		// in scenarios that call NodeGetInfo (discovered while validating
		// ECS01G-1144; unrelated to that defect's fix itself). Binding the
		// listener synchronously here (before this function returns) and only
		// serving it in the background goroutine removes the race
		// deterministically, without depending on sleep timing.
		listener, err := net.Listen("tcp", ":36443") // #nosec G102
		if err != nil {
			fmt.Printf("mock k8s api: failed to bind listener: %v\n", err)
			return
		}
		go func() {
			fmt.Println("started mock server")
			http.Serve(listener, nil) // #nosec G114
		}()
	})
	fmt.Println("mocking k8s api done")
}

func noderesponse(w http.ResponseWriter, req *http.Request) {
	csmlog.Infof("request in noderesponse -> %+v", req)
	param1 := req.URL.Query().Get("nodeId")
	fakeNode := k8s.GetFakeNode()
	fn, err := json.Marshal(fakeNode)
	if err != nil {
		fmt.Printf("Error fake node: %s", err)
	}
	csmlog.Infof("wrote fn for %v", param1)
	csmlog.Infof("labels sent were %+v", fakeNode.GetLabels())
	w.Header().Add("Content-Type", "application/json")
	w.Header().Add("Content-Type", "v=v1")
	w.Write(fn)
}

// handleCreateWritableSnapshot implements POST /platform/14/snapshot/writable
func handleCreateWritableSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.CreateWritableSnapshotError {
		writeError(w, "failed to create writable snapshot", http.StatusInternalServerError, codes.Internal)
		return
	}
	w.WriteHeader(http.StatusCreated)
	resp := `{"id":1001,"dst_path":"/ifs/data/csi/volume1","src_id":555,"src_path":"/ifs/data/csi","src_snap":"3754","created":1719000000,"state":"active","log_size":0,"phys_size":0}`
	_, _ = w.Write([]byte(resp))
}

// handleGetWritableSnapshot implements GET /platform/14/snapshot/writable/{path}
func handleGetWritableSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if stepHandlersErrors.WritableSnapshotExists {
		w.WriteHeader(http.StatusOK)
		resp := `{"writable":[{"id":1001,"dst_path":"/ifs/data/csi/volume1","src_id":555,"src_path":"/ifs/data/csi","src_snap":"3754","created":1719000000,"state":"active","log_size":0,"phys_size":0}]}`
		w.Write([]byte(resp))
		return
	}
	// Default: writable snapshot not found
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(`{"errors":[{"code":"AEC_NOT_FOUND","message":"Writable snapshot not found"}]}`))
}

// handleDeleteWritableSnapshot implements DELETE /platform/14/snapshot/writable/{path}
func handleDeleteWritableSnapshot(w http.ResponseWriter, _ *http.Request) {
	if testControllerHasNoConnection {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	w.Write([]byte(""))
}

func apiResponse(w http.ResponseWriter, _ *http.Request) {
	var statusResponse ArrayConnectivityStatus
	// Validating LastAttempt flag
	if stepHandlersErrors.ModifyLastAttempt {
		currentTime := time.Now()
		currentTime = currentTime.Add(-time.Minute * 5)
		// Reducing LastAttempt time by 5 mins
		statusResponse.LastAttempt = currentTime.Unix()
	} else {
		statusResponse.LastAttempt = time.Now().Unix()
	}
	statusResponse.LastSuccess = time.Now().Unix()
	fn, err := json.Marshal(statusResponse)
	if err != nil {
		fmt.Printf("Error statusResponse: %s", err)
	}
	w.Header().Add("Content-Type", "application/json")
	w.Write(fn)
	w.WriteHeader(http.StatusOK)
}
