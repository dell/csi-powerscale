# Copyright © 2019-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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

Feature: Isilon CSI interface
    As a consumer of the CSI interface
    I want to test service methods
    So that they are known to work

    Scenario: Calling create quota in isiService with negative sizeInBytes
      Given a Isilon service
      When I call CreateQuota in isiService with <softLimit> <advisoryLimit> <softgraceprd> <sizeInBytes>
      Then the error contains "none"
      Examples:
      | softLimit | advisoryLimit | softgraceprd | sizeInBytes
      | "0"       | "30"          | "0"          | -1   
      | "40"      | "0"           | "85600"      | 53687091
      | "60"      | "80"          | "85600"      | 53687091
      | "110"     | "80"          | "85600"      | 53687091
      | "-1"      | "-1"          | "85600"      | 53687091
      | "ab"      | "-1"          | "85600"      | 53687091

    Scenario: Calling get export with no result
      Given a Isilon service
      When I induce error "GetExportInternalError"
      And I call get export related functions in isiService
      Then the error contains "EOF"

    Scenario Outline: GetSnapshotNameFromIsiPath with params
    Given a Isilon service
    And I call GetSnapshotNameFromIsiPath with <isipath>
    Then the error contains <errormsg>
    Examples:
      | isipath                                  | errormsg                                                              |
      | ""                                       | "invalid snapshot isilon path"                                        |
      | "/ifs/.snapshot"                         | "invalid snapshot isilon path"                                        |
      | "/ifs/.snapshot/data/csiislon"           | "none"                                                                |
      | "/ifs/.snapshot/snap4/vol-4"             | "none"                                                                |
      | "/ifs/data/.snapshot/snap4/vol-4"        | "invalid snapshot isilon path"                                        |

    Scenario: GetSnapshotIsiPathComponents
    Given a Isilon service
    And I call GetSnapshotIsiPathComponents
    Then the error contains "none"

    Scenario: GetSubDirectoryCount
    Given a Isilon service
    And I call GetSubDirectoryCount
    Then the error contains "none"

    Scenario: DeleteSnapshot case
    Given a Isilon service
    And I call DeleteSnapshotIsiService
    Then the error contains "none"
