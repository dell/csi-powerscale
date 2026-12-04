/*
Copyright (c) 2019-2026 Dell Inc. or its subsidiaries. All Rights Reserved.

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
package identifiers

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/dell/csmlog"
)

// VolumeIDSeparator is the separator that separates volume name and export ID (two components that a normalized volume ID is comprised of)
const VolumeIDSeparator = "=_=_="

// ProvisioningModeDirectory is the provisioning mode token appended to directory-backed volume IDs
const ProvisioningModeDirectory = "directory"

// GetNormalizedVolumeID combines volume name (i.e. the directory name), export ID, access zone and clusterName to form the normalized volume ID
// e.g. k8s-e89c9d089e + 19 + csi0zone + cluster1 => k8s-e89c9d089e=_=_=19=_=_=csi0zone=_=_=cluster1
func GetNormalizedVolumeID(ctx context.Context, volName string, exportID int, accessZone, clusterName string) string {
	volID := fmt.Sprintf("%s%s%s%s%s%s%s", volName, VolumeIDSeparator, strconv.Itoa(exportID), VolumeIDSeparator, accessZone, VolumeIDSeparator, clusterName)

	csmlog.WithContext(ctx).Debugf("combined volume name '%s' with export ID '%d', access zone '%s' and cluster name '%s' to form volume ID '%s'",
		volName, exportID, accessZone, clusterName, volID)

	return volID
}

// Reasons reported by InvalidVolumeIDError.
const (
	// InvalidVolumeIDReasonTokenCount: the handle has fewer than the 3 mandatory tokens.
	InvalidVolumeIDReasonTokenCount = "malformed_token_count"
	// InvalidVolumeIDReasonEmptyExportID: the export ID token is empty.
	InvalidVolumeIDReasonEmptyExportID = "empty_export_id"
	// InvalidVolumeIDReasonNonNumericExportID: the export ID token is not an integer.
	InvalidVolumeIDReasonNonNumericExportID = "non_numeric_export_id"
	// InvalidVolumeIDReasonNegativeExportID: the export ID token is a negative integer.
	InvalidVolumeIDReasonNegativeExportID = "negative_export_id"
)

// InvalidVolumeIDError is returned by ParseNormalizedVolumeID when a volume handle is
// malformed. It names the offending handle field and a stable machine-readable reason so
// callers can return codes.InvalidArgument and emit a structured warning without
// exposing anything beyond the handle the caller itself supplied.
type InvalidVolumeIDError struct {
	// VolumeID is the handle as supplied by the caller.
	VolumeID string
	// Field is the handle field that is invalid ("volume_id" or "export_id").
	Field string
	// Reason is one of the InvalidVolumeIDReason* constants.
	Reason string
	// Value is the offending token when the failure is token-specific.
	Value string
}

// Error implements error. The token-count message is unchanged from earlier releases.
func (e *InvalidVolumeIDError) Error() string {
	if e.Reason == InvalidVolumeIDReasonTokenCount {
		return fmt.Sprintf("volume ID '%s' cannot be split into tokens", e.VolumeID)
	}
	return fmt.Sprintf("volume ID '%s' has an invalid %s '%s': %s", e.VolumeID, e.Field, e.Value, e.Reason)
}

// ParseNormalizedVolumeID parses the volume ID(using VolumeIDSeparator) to extract the volume name, export ID, access zone and cluster name(optional) that make up the volume ID
// e.g. k8s-e89c9d089e=_=_=19=_=_=csi0zone => k8s-e89c9d089e, 19, csi0zone, ""
// e.g. k8s-e89c9d089e=_=_=19=_=_=csi0zone=_=_=cluster1 => k8s-e89c9d089e, 19, csi0zone, cluster1
// A malformed handle yields an *InvalidVolumeIDError.
func ParseNormalizedVolumeID(ctx context.Context, volID string) (string, int, string, string, error) {
	tokens := strings.Split(volID, VolumeIDSeparator)
	if len(tokens) < 3 {
		return "", 0, "", "", &InvalidVolumeIDError{VolumeID: volID, Field: "volume_id", Reason: InvalidVolumeIDReasonTokenCount}
	}

	volumeName := tokens[0]

	if strings.TrimSpace(tokens[1]) == "" {
		return "", 0, "", "", &InvalidVolumeIDError{VolumeID: volID, Field: "export_id", Reason: InvalidVolumeIDReasonEmptyExportID, Value: tokens[1]}
	}
	exportID, err := strconv.Atoi(tokens[1])
	if err != nil {
		return "", 0, "", "", &InvalidVolumeIDError{VolumeID: volID, Field: "export_id", Reason: InvalidVolumeIDReasonNonNumericExportID, Value: tokens[1]}
	}
	if exportID < 0 {
		return "", 0, "", "", &InvalidVolumeIDError{VolumeID: volID, Field: "export_id", Reason: InvalidVolumeIDReasonNegativeExportID, Value: tokens[1]}
	}

	accessZone := tokens[2]

	var clusterName string
	if len(tokens) > 3 {
		clusterName = tokens[3]
	}

	csmlog.WithContext(ctx).Debugf("volume ID '%s' parsed into volume name '%s', export ID '%d', access zone '%s' and cluster name '%s'",
		volID, volumeName, exportID, accessZone, clusterName)

	return volumeName, exportID, accessZone, clusterName, nil
}

// GetDirectoryBackedVolumeID builds a volume ID with a 5th token indicating directory-backed provisioning mode
// e.g. vol1 + 100 + System + cluster1 => vol1=_=_=100=_=_=System=_=_=cluster1=_=_=directory
func GetDirectoryBackedVolumeID(ctx context.Context, volName string, exportID int, accessZone, clusterName string) string {
	volID := fmt.Sprintf("%s%s%s%s%s%s%s%s%s", volName, VolumeIDSeparator, strconv.Itoa(exportID), VolumeIDSeparator, accessZone, VolumeIDSeparator, clusterName, VolumeIDSeparator, ProvisioningModeDirectory)

	csmlog.WithContext(ctx).Debugf("built directory-backed volume ID '%s' from volume name '%s', export ID '%d', access zone '%s', cluster name '%s'",
		volID, volName, exportID, accessZone, clusterName)

	return volID
}

// ParseVolumeIDWithMode extends ParseNormalizedVolumeID by also returning the provisioning mode (5th token).
// An empty provisioningMode means export-backed (the default).
func ParseVolumeIDWithMode(ctx context.Context, volID string) (volName string, exportID int, accessZone, clusterName, provisioningMode string, err error) {
	volName, exportID, accessZone, clusterName, err = ParseNormalizedVolumeID(ctx, volID)
	if err != nil {
		return
	}

	tokens := strings.Split(volID, VolumeIDSeparator)
	if len(tokens) > 4 {
		provisioningMode = tokens[4]
	}

	csmlog.WithContext(ctx).Debugf("volume ID '%s' parsed with provisioning mode '%s'",
		volID, provisioningMode)

	return
}
