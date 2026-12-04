// Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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
	"context"
	"errors"
	"net/http"
	"strings"

	id "github.com/dell/csi-powerscale/v2/common/utils/identifiers"
	"github.com/dell/csmlog"
	isiApi "github.com/dell/gopowerscale/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// logInvalidVolumeHandle emits the structured warn-level diagnostic for a volume
// handle that failed to parse, so an operator can find a bad static PV without
// reconstructing the failure from debug logs. It reports the operation, the invalid
// handle field, a stable machine-readable reason, the zone token when one is present
// and the outcome. Only values taken from the caller-supplied handle are logged; no
// array, credential or quota data is included.
func logInvalidVolumeHandle(ctx context.Context, operation, volumeID string, err error) {
	fields := csmlog.Fields{
		"event":     "invalid_volume_handle",
		"operation": operation,
		"outcome":   "rejected",
		"volumeID":  volumeID,
	}
	var invalid *id.InvalidVolumeIDError
	if errors.As(err, &invalid) {
		fields["field"] = invalid.Field
		fields["reason"] = invalid.Reason
	} else {
		fields["reason"] = "unparseable"
	}
	if tokens := strings.Split(volumeID, id.VolumeIDSeparator); len(tokens) >= 3 {
		fields["targetZone"] = tokens[2]
	}
	csmlog.WithContext(ctx).WithFields(fields).Warnf("%s: rejected malformed volume handle: %v", operation, err)
}

// exportLookupError converts a failed (or empty) export-by-ID lookup into the gRPC
// status that names the real condition, instead of folding it into a client-conflict or
// generic error:
//
//	export does not exist (404 / not found / empty) -> codes.NotFound
//	identity not authorized for the zone            -> codes.FailedPrecondition
//	any other PAPI/transport failure                -> codes.Internal (sidecar retries)
//
// err may be nil for an empty response, which is reported as not found. The message
// names the export ID and access zone and never includes credentials.
func exportLookupError(err error, exportID int, accessZone string) error {
	notFound := status.Errorf(codes.NotFound, "export ID %d was not found in access zone '%s'", exportID, accessZone)
	if err == nil {
		return notFound
	}
	var jsonErr *isiApi.JSONError
	if errors.As(err, &jsonErr) {
		switch {
		case jsonErr.StatusCode == http.StatusNotFound:
			return notFound
		case jsonErr.StatusCode == http.StatusUnauthorized || jsonErr.StatusCode == http.StatusForbidden:
			return status.Errorf(codes.FailedPrecondition,
				"identity not authorized to read export ID %d in access zone '%s'; no System-zone fallback was attempted", exportID, accessZone)
		case jsonErr.StatusCode >= http.StatusInternalServerError:
			return status.Errorf(codes.Internal, "failed to read export ID %d in access zone '%s': %s", exportID, accessZone, err.Error())
		}
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			return notFound
		}
		return status.Errorf(codes.FailedPrecondition,
			"export ID %d in access zone '%s' could not be read: %s; no System-zone fallback was attempted", exportID, accessZone, err.Error())
	}
	return status.Errorf(codes.Internal, "failed to read export ID %d in access zone '%s': %v", exportID, accessZone, err)
}
