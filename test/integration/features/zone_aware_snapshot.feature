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

Feature: zone-scoped snapshots

  @zone-scoped
  Scenario: Create and delete a System-zone snapshot
    Given a Isilon service
    And a basic volume request "integration-zone-delete" "8"
    When I call CreateVolume
    And I call CreateSnapshot "snapshot-zone-delete" "integration-zone-delete"
    Then there is a snapshot "snapshot-zone-delete"
    When I call DeleteVolume
    And I call DeleteSnapshot
    Then there is not a snapshot "snapshot-zone-delete"

  @zone-scoped
  Scenario: Reject restore from a snapshot into another access zone
    Given a Isilon service
    And a basic volume request "integration-zone-cross-source" "8"
    When I call CreateVolume
    And I call CreateSnapshot "snapshot-zone-cross" "integration-zone-cross-source"
    Then there is a snapshot "snapshot-zone-cross"
    When I call DeleteVolume
    And the snapshot restore target zone is "ns-snap" with path "/ifs/ns-snap"
    And I call CreateVolumeFromSnapshot "integration-zone-cross-restore"
    Then the error contains "Cross-zone restore is not supported"
    And I call DeleteSnapshot

  @zone-scoped
  Scenario: List snapshots returns snapshots for the configured access zone
    Given a Isilon service
    And a basic volume request "integration-zone-list" "8"
    When I call CreateVolume
    And I call CreateSnapshot "snapshot-zone-list" "integration-zone-list"
    Then there is a snapshot "snapshot-zone-list"
    When I call ListSnapshots
    Then the snapshot list contains "snapshot-zone-list"
    When I call DeleteVolume
    And I call DeleteSnapshot
    Then there is not a snapshot "snapshot-zone-list"
