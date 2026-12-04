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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dell/gofsutil"
	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Test_publishVolume_AuthFailureMetric verifies that authentication failure metric
// is recorded when NFS mount fails with "access denied by server while mounting"
func Test_publishVolume_AuthFailureMetric(t *testing.T) {
	// Save original functions
	defaultGetMountFunc := getMountFunc
	defaultGetGetMountsFunc := getGetMountsFunc
	defaultRecordAuthFailureFunc := recordAuthFailureFunc
	defaultMetricsEnabled := metricsEnabled

	defer func() {
		getMountFunc = defaultGetMountFunc
		getGetMountsFunc = defaultGetGetMountsFunc
		recordAuthFailureFunc = defaultRecordAuthFailureFunc
		metricsEnabled = defaultMetricsEnabled
	}()

	t.Run("metrics disabled - no recording", func(t *testing.T) {
		authFailureCalled := false
		recordAuthFailureFunc = func() {
			authFailureCalled = true
		}
		metricsEnabled = false

		// Mock GetMounts to return empty list
		getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) {
			return func(_ context.Context) ([]gofsutil.Info, error) {
				return []gofsutil.Info{}, nil
			}
		}

		// Simulate auth failure on mount
		getMountFunc = func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
			return func(_ context.Context, _, _, _ string, _ ...string) error {
				return fmt.Errorf("access denied by server while mounting")
			}
		}

		req := &csi.NodePublishVolumeRequest{
			VolumeId:   "vol-1",
			TargetPath: filepath.Join(t.TempDir(), "target"),
			VolumeCapability: &csi.VolumeCapability{
				AccessMode: &csi.VolumeCapability_AccessMode{
					Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
				},
				AccessType: &csi.VolumeCapability_Mount{
					Mount: &csi.VolumeCapability_MountVolume{
						MountFlags: []string{},
					},
				},
			},
		}

		err := publishVolume(context.Background(), req, "192.0.2.181:/ifs/data/csi/vol-1")

		// Should fail with auth error
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "access denied")

		// Auth failure metric should NOT have been called (metrics disabled)
		assert.False(t, authFailureCalled, "RecordAuthFailure should NOT be called when metrics disabled")
	})

	t.Run("metrics enabled - recording occurs", func(t *testing.T) {
		authFailureCalled := false
		recordAuthFailureFunc = func() {
			authFailureCalled = true
		}
		metricsEnabled = true

		// Mock GetMounts to return empty list
		getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) {
			return func(_ context.Context) ([]gofsutil.Info, error) {
				return []gofsutil.Info{}, nil
			}
		}

		// Simulate auth failure on mount
		getMountFunc = func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
			return func(_ context.Context, _, _, _ string, _ ...string) error {
				return fmt.Errorf("access denied by server while mounting")
			}
		}

		req := &csi.NodePublishVolumeRequest{
			VolumeId:   "vol-1",
			TargetPath: filepath.Join(t.TempDir(), "target"),
			VolumeCapability: &csi.VolumeCapability{
				AccessMode: &csi.VolumeCapability_AccessMode{
					Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
				},
				AccessType: &csi.VolumeCapability_Mount{
					Mount: &csi.VolumeCapability_MountVolume{
						MountFlags: []string{},
					},
				},
			},
		}

		err := publishVolume(context.Background(), req, "192.0.2.181:/ifs/data/csi/vol-1")

		// Should fail with auth error
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "access denied")

		// Auth failure metric should have been called (metrics enabled)
		assert.True(t, authFailureCalled, "RecordAuthFailure should be called when metrics enabled")
	})

	t.Run("metrics enabled - other error no recording", func(t *testing.T) {
		authFailureCalled := false
		recordAuthFailureFunc = func() {
			authFailureCalled = true
		}
		metricsEnabled = true

		// Mock GetMounts to return empty list
		getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) {
			return func(_ context.Context) ([]gofsutil.Info, error) {
				return []gofsutil.Info{}, nil
			}
		}

		// Simulate non-auth error on mount
		getMountFunc = func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
			return func(_ context.Context, _, _, _ string, _ ...string) error {
				return fmt.Errorf("network unreachable")
			}
		}

		req := &csi.NodePublishVolumeRequest{
			VolumeId:   "vol-1",
			TargetPath: filepath.Join(t.TempDir(), "target"),
			VolumeCapability: &csi.VolumeCapability{
				AccessMode: &csi.VolumeCapability_AccessMode{
					Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
				},
				AccessType: &csi.VolumeCapability_Mount{
					Mount: &csi.VolumeCapability_MountVolume{
						MountFlags: []string{},
					},
				},
			},
		}

		err := publishVolume(context.Background(), req, "192.0.2.181:/ifs/data/csi/vol-1")

		// Should fail with error
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "network unreachable")

		// Auth failure metric should NOT have been called (not an auth error)
		assert.False(t, authFailureCalled, "RecordAuthFailure should NOT be called for non-auth errors")
	})
}

// Split TestMkdir into separate tests to test each case
func TestMkdirCreateDir(t *testing.T) {
	ctx := context.Background()

	// Make temp directory to use for testing
	basepath, err := os.MkdirTemp("/tmp", "*")
	assert.NoError(t, err)
	defer os.RemoveAll(basepath)
	path := basepath + "/test"

	// Test creating a directory
	created, err := mkdir(ctx, path)
	assert.NoError(t, err)
	assert.True(t, created)
}

func TestMkdirExistingDir(t *testing.T) {
	ctx := context.Background()

	// Make temp directory to use for testing
	basepath, err := os.MkdirTemp("/tmp", "*")
	assert.NoError(t, err)
	defer os.RemoveAll(basepath)

	path := basepath + "/test"

	// Pre-create the directory
	err = os.Mkdir(path, 0o755)
	assert.NoError(t, err)

	// Test creating an existing directory
	created, err := mkdir(ctx, path)
	assert.NoError(t, err)
	assert.False(t, created)
}

func TestMkdirExistingFile(t *testing.T) {
	ctx := context.Background()

	// Make temp directory to use for testing
	basepath, err := os.MkdirTemp("/tmp", "*")
	assert.NoError(t, err)
	defer os.RemoveAll(basepath)

	path := basepath + "/file"
	file, err := os.Create(path)
	assert.NoError(t, err)
	file.Close()

	// Test creating a directory with an existing file path
	created, err := mkdir(ctx, path)
	assert.Error(t, err)
	assert.False(t, created)
}

func TestMkdirNotExistingFile(t *testing.T) {
	ctx := context.Background()

	// Make temp directory to use for testing
	basepath, err := os.MkdirTemp("/tmp", "*")
	assert.NoError(t, err)
	defer os.RemoveAll(basepath)

	path := ""
	file, err := os.Create(path)
	assert.Error(t, err)
	file.Close()

	// Test creating a directory with an existing file path
	created, err := mkdir(ctx, path)
	assert.Error(t, err)
	assert.False(t, created)
}

func Test_isVolumeMounted(t *testing.T) {
	defaultGetGetMountsFunc := getGetMountsFunc

	after := func() {
		getGetMountsFunc = defaultGetGetMountsFunc
	}

	type args struct {
		ctx       context.Context
		filterStr string
		target    string
	}
	tests := []struct {
		name             string
		getGetMountsFunc func() func(ctx context.Context) ([]gofsutil.Info, error)
		args             args
		want             bool
		wantErr          bool
	}{
		{
			name: "failure in getting mounts",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return nil, fmt.Errorf("injected error for unit test")
				}
			},
			args: args{
				ctx:       context.Background(),
				filterStr: "",
				target:    "/",
			},
			want:    false,
			wantErr: true,
		},
		{
			name: "no mounts exist",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return nil, nil
				}
			},
			args: args{
				ctx:       context.Background(),
				filterStr: "",
				target:    "/",
			},
			want:    false,
			wantErr: false,
		},
		{
			name: "not found",
			args: args{
				ctx:       context.Background(),
				filterStr: "test",
				target:    "/test",
			},
			want:    false,
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer after()

			if tt.getGetMountsFunc != nil {
				getGetMountsFunc = tt.getGetMountsFunc
			}

			got, err := isVolumeMounted(tt.args.ctx, tt.args.filterStr, tt.args.target)
			if (err != nil) != tt.wantErr {
				t.Errorf("isVolumeMounted() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("isVolumeMounted() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_contains(t *testing.T) {
	type args struct {
		list []string
		item string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "empty list",
			args: args{
				list: []string{},
				item: "test",
			},
			want: false,
		},
		{
			name: "single item in list",
			args: args{
				list: []string{"test"},
				item: "test",
			},
			want: true,
		},
		{
			name: "multiple items in list",
			args: args{
				list: []string{"test1", "test2", "test3"},
				item: "test2",
			},
			want: true,
		},
		{
			name: "item not in list",
			args: args{
				list: []string{"test1", "test2", "test3"},
				item: "test4",
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := contains(tt.args.list, tt.args.item); got != tt.want {
				t.Errorf("contains() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_unpublishVolume(t *testing.T) {
	defaultGetGetMountsFunc := getGetMountsFunc
	defaultGetMountFunc := getMountFunc
	defaultGetUnmountFunc := getUnmountFunc
	defaultGetOsRemoveFunc := getOsRemoveFunc

	after := func() {
		getGetMountsFunc = defaultGetGetMountsFunc
		getMountFunc = defaultGetMountFunc
		getUnmountFunc = defaultGetUnmountFunc
		getOsRemoveFunc = defaultGetOsRemoveFunc
	}

	type args struct {
		ctx       context.Context
		req       *csi.NodeUnpublishVolumeRequest
		filterStr string
	}
	successfulUnmountMountChecks := 0
	cleanupFailureMountChecks := 0
	tests := []struct {
		name             string
		getGetMountsFunc func() func(ctx context.Context) ([]gofsutil.Info, error)
		getMountFunc     func() func(ctx context.Context, source, target, fsType string, opts ...string) error
		getUnmountFunc   func() func(ctx context.Context, target string) error
		getOsRemoveFunc  func() func(path string) error
		args             args
		wantErr          bool
	}{
		{
			name: "empty request",
			args: args{
				ctx:       context.Background(),
				req:       &csi.NodeUnpublishVolumeRequest{},
				filterStr: "",
			},
			wantErr: true,
		},
		{
			name: "volume not mounted",
			args: args{
				ctx: context.Background(),
				req: &csi.NodeUnpublishVolumeRequest{
					VolumeId:   "test",
					TargetPath: "/test",
				},
				filterStr: "test",
			},
			wantErr: false,
		},
		{
			name: "error determining volume is mounted",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return nil, fmt.Errorf("injected error for unit test")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodeUnpublishVolumeRequest{
					VolumeId:   "test",
					TargetPath: "/test",
				},
				filterStr: "test",
			},
			wantErr: true,
		},
		{
			name: "failure to unmount",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					mounts := []gofsutil.Info{
						{
							Path:   "/data1",
							Opts:   []string{"rw", "remount"},
							Device: "10.0.0.1:/ifs/data/data1",
							Type:   "nfs",
						},
					}
					return mounts, nil
				}
			},
			getUnmountFunc: func() func(ctx context.Context, target string) error {
				return func(_ context.Context, _ string) error {
					return fmt.Errorf("injected error for unit test")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodeUnpublishVolumeRequest{
					VolumeId:   "testdata1",
					TargetPath: "/data1",
				},
				filterStr: "data1",
			},
			wantErr: true,
		},
		{
			name: "successful unmount",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					successfulUnmountMountChecks++
					if successfulUnmountMountChecks > 1 {
						return nil, nil
					}
					mounts := []gofsutil.Info{
						{
							Path:   "/data1",
							Opts:   []string{"rw", "remount"},
							Device: "10.0.0.1:/ifs/data/data1",
							Type:   "nfs",
						},
					}
					return mounts, nil
				}
			},
			getUnmountFunc: func() func(ctx context.Context, target string) error {
				return func(_ context.Context, _ string) error {
					return nil
				}
			},
			getOsRemoveFunc: func() func(path string) error {
				return func(_ string) error {
					return nil
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodeUnpublishVolumeRequest{
					VolumeId:   "testdata1",
					TargetPath: "/data1",
				},
				filterStr: "data1",
			},
			wantErr: false,
		},
		{
			name: "cleanup fails after unmount",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					cleanupFailureMountChecks++
					if cleanupFailureMountChecks > 1 {
						return nil, nil
					}
					mounts := []gofsutil.Info{
						{
							Path:   "/data1",
							Opts:   []string{"rw", "remount"},
							Device: "10.0.0.1:/ifs/data/data1",
							Type:   "nfs",
						},
					}
					return mounts, nil
				}
			},
			getUnmountFunc: func() func(ctx context.Context, target string) error {
				return func(_ context.Context, _ string) error {
					return nil
				}
			},
			getOsRemoveFunc: func() func(path string) error {
				return func(_ string) error {
					return fmt.Errorf("injected error for unit test")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodeUnpublishVolumeRequest{
					VolumeId:   "testdata1",
					TargetPath: "/data1",
				},
				filterStr: "data1",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer after()

			if tt.getGetMountsFunc != nil {
				getGetMountsFunc = tt.getGetMountsFunc
			}

			if tt.getMountFunc != nil {
				getMountFunc = tt.getMountFunc
			}

			if tt.getUnmountFunc != nil {
				getUnmountFunc = tt.getUnmountFunc
			}

			if tt.getOsRemoveFunc != nil {
				getOsRemoveFunc = tt.getOsRemoveFunc
			}

			if err := unpublishVolume(tt.args.ctx, tt.args.req, tt.args.filterStr, knownExportPaths("/ifs/data/data1")); (err != nil) != tt.wantErr {
				t.Errorf("unpublishVolume() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_publishVolume(t *testing.T) {
	defaultGetGetMountsFunc := getGetMountsFunc
	defaultGetMountFunc := getMountFunc
	defaultGetUnmountFunc := getUnmountFunc

	mountCallsInTest := 0

	after := func() {
		getGetMountsFunc = defaultGetGetMountsFunc
		getMountFunc = defaultGetMountFunc
		getUnmountFunc = defaultGetUnmountFunc
		mountCallsInTest = 0
	}

	type args struct {
		ctx          context.Context
		req          *csi.NodePublishVolumeRequest
		nfsExportURL string
	}
	tests := []struct {
		name             string
		getGetMountsFunc func() func(ctx context.Context) ([]gofsutil.Info, error)
		getMountFunc     func() func(ctx context.Context, source, target, fsType string, opts ...string) error
		getUnmountFunc   func() func(ctx context.Context, target string) error
		args             args
		wantErr          bool
		errorChecker     func(t *testing.T, err error)
	}{
		{
			name: "empty request",
			args: args{
				ctx:          context.Background(),
				req:          &csi.NodePublishVolumeRequest{},
				nfsExportURL: "",
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.InvalidArgument, status.Code(err))
			},
		},
		{
			name: "empty access mode",
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId:         "ut-vol",
					VolumeCapability: &csi.VolumeCapability{},
				},
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.InvalidArgument, status.Code(err))
			},
		},
		{
			name: "invalid access mode",
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_UNKNOWN,
						},
					},
				},
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.InvalidArgument, status.Code(err))
			},
		},
		{
			name: "invalid target path",
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
				},
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.InvalidArgument, status.Code(err))
			},
		},
		{
			name: "failure to create target path",
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/dev/null",
				},
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			},
		},
		{
			name: "failure to get mounts",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return nil, fmt.Errorf("injected error for unit test")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: filepath.Join(t.TempDir(), "/mount-test"),
				},
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.Internal, status.Code(err))
			},
		},
		{
			name: "do not mount when already mounted with same options",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					mounts := []gofsutil.Info{
						{
							Path: "/tmp",
							Opts: []string{"rw", "remount"},
						},
					}
					return mounts, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("mount function should not be called T1=T2, P1=P2 ret OK")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
			},
			wantErr: false,
		},
		{
			name: "return error when already mounted with different options",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					mounts := []gofsutil.Info{
						{
							Path: "/tmp",
							Opts: []string{"ro", "remount"},
						},
					}
					return mounts, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("mount function should not be called T1=T2, P1!=P2 ret FailedPrecondition")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.AlreadyExists, status.Code(err))
			},
		},
		{
			name: "return error when mount point in use by same device,singlenodewriter",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					mounts := []gofsutil.Info{
						{
							Path:   "/tmp/notsameastargetpath",
							Opts:   []string{"rw", "remount"},
							Device: "server:/export/path",
						},
					}
					return mounts, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("mount function should not be called T1!=T2, P1==P2 || P1!=P2 FailedPrecondition")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			},
		},
		{
			name: "return error when mount point in use by same device,singlenodereaderonly",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					mounts := []gofsutil.Info{
						{
							Path:   "/tmp/notsameastargetpath",
							Opts:   []string{"rw", "remount"},
							Device: "server:/export/path",
						},
					}
					return mounts, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("mount function should not be called T1!=T2, P1==P2 || P1!=P2 FailedPrecondition")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			},
		},
		{
			name: "return error when mount point in use by same device,singlenodesinglewriter",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					mounts := []gofsutil.Info{
						{
							Path:   "/tmp/notsameastargetpath",
							Opts:   []string{"rw", "remount"},
							Device: "server:/export/path",
						},
					}
					return mounts, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("mount function should not be called T1!=T2, P1==P2 || P1!=P2 FailedPrecondition")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_SINGLE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			},
		},
		{
			name: "mount returns access denied by server while mounting",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return []gofsutil.Info{}, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("injected error: access denied by server while mounting")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "injected error: access denied by server while mounting")
			},
		},
		{
			name: "mount returns no such file or directory",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return []gofsutil.Info{}, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					return fmt.Errorf("injected error: no such file or directory")
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: true,
			errorChecker: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "injected error: no such file or directory")
			},
		},
		{
			name: "mount successful after retry",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return []gofsutil.Info{}, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, _ ...string) error {
					if mountCallsInTest < 4 {
						mountCallsInTest++
						return fmt.Errorf("injected error %d: no such file or directory", mountCallsInTest)
					}
					return nil
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: false,
		},
		{
			name: "support ro mount and validate mount options",
			getGetMountsFunc: func() func(ctx context.Context) ([]gofsutil.Info, error) {
				return func(_ context.Context) ([]gofsutil.Info, error) {
					return []gofsutil.Info{}, nil
				}
			},
			getMountFunc: func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, nfsExportURL, target, fsType string, mntOptions ...string) error {
					assert.Contains(t, nfsExportURL, "server:/export/path")
					assert.Contains(t, target, "/tmp")
					assert.Contains(t, fsType, "nfs")
					assert.Contains(t, mntOptions, "ro")
					return nil
				}
			},
			args: args{
				ctx: context.Background(),
				req: &csi.NodePublishVolumeRequest{
					VolumeId: "ut-vol",
					VolumeCapability: &csi.VolumeCapability{
						AccessMode: &csi.VolumeCapability_AccessMode{
							Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
						},
						AccessType: &csi.VolumeCapability_Mount{
							Mount: &csi.VolumeCapability_MountVolume{},
						},
					},
					TargetPath: "/tmp",
					Readonly:   true,
				},
				nfsExportURL: "server:/export/path",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer after()

			if tt.getGetMountsFunc != nil {
				getGetMountsFunc = tt.getGetMountsFunc
			}

			if tt.getMountFunc != nil {
				getMountFunc = tt.getMountFunc
			}

			if tt.getUnmountFunc != nil {
				getUnmountFunc = tt.getUnmountFunc
			}

			err := publishVolume(tt.args.ctx, tt.args.req, tt.args.nfsExportURL)
			if (err != nil) != tt.wantErr {
				t.Errorf("publishVolume() error = %v, wantErr %v", err, tt.wantErr)
			}

			if tt.wantErr && err != nil && tt.errorChecker != nil {
				tt.errorChecker(t, err)
			}
		})
	}
}

func Test_containsPrefix(t *testing.T) {
	tests := []struct {
		name   string
		list   []string
		prefix string
		want   bool
	}{
		{"empty list", []string{}, "xprtsec=", false},
		{"no match", []string{"rw", "hard"}, "xprtsec=", false},
		{"exact match", []string{"xprtsec=mtls"}, "xprtsec=", true},
		{"case insensitive", []string{"Xprtsec=MTLS"}, "xprtsec=", true},
		{"among others", []string{"rw", "xprtsec=mtls", "hard"}, "xprtsec=", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containsPrefix(tt.list, tt.prefix)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Test_publishVolume_mTLS_xprtsec_injection verifies that when
// NFSTransportSecurity is set to "mtls" in VolumeContext, the mount command
// automatically receives the "xprtsec=mtls" option. Non-mTLS requests must
// remain untouched for backward compatibility.
func Test_publishVolume_mTLS_xprtsec_injection(t *testing.T) {
	defaultGetGetMountsFunc := getGetMountsFunc
	defaultGetMountFunc := getMountFunc

	defer func() {
		getGetMountsFunc = defaultGetGetMountsFunc
		getMountFunc = defaultGetMountFunc
	}()

	// stub GetMounts to return nothing (fresh mount)
	getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) {
		return func(_ context.Context) ([]gofsutil.Info, error) {
			return []gofsutil.Info{}, nil
		}
	}

	tests := []struct {
		name           string
		volumeContext  map[string]string
		userMountFlags []string
		wantXprtsec    bool // expect xprtsec=mtls in mount options
		wantDuplicate  bool // must NOT see a duplicate
	}{
		{
			name:          "mTLS enabled - injects xprtsec=mtls",
			volumeContext: map[string]string{"NFSTransportSecurity": "mtls"},
			wantXprtsec:   true,
		},
		{
			name:          "mTLS enabled case insensitive",
			volumeContext: map[string]string{"NFSTransportSecurity": "MTLS"},
			wantXprtsec:   true,
		},
		{
			name:          "no transport security - no injection",
			volumeContext: map[string]string{},
			wantXprtsec:   false,
		},
		{
			name:          "none transport security - no injection",
			volumeContext: map[string]string{"NFSTransportSecurity": "none"},
			wantXprtsec:   false,
		},
		{
			name:          "tls transport security - no injection (mTLS only)",
			volumeContext: map[string]string{"NFSTransportSecurity": "tls"},
			wantXprtsec:   false,
		},
		{
			name:           "user already provides xprtsec=mtls - no duplicate",
			volumeContext:  map[string]string{"NFSTransportSecurity": "mtls"},
			userMountFlags: []string{"xprtsec=mtls"},
			wantXprtsec:    true,
			wantDuplicate:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedOpts []string

			getMountFunc = func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
				return func(_ context.Context, _, _, _ string, opts ...string) error {
					capturedOpts = opts
					return nil
				}
			}

			req := &csi.NodePublishVolumeRequest{
				VolumeId: "test-vol",
				VolumeCapability: &csi.VolumeCapability{
					AccessMode: &csi.VolumeCapability_AccessMode{
						Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
					},
					AccessType: &csi.VolumeCapability_Mount{
						Mount: &csi.VolumeCapability_MountVolume{
							MountFlags: tt.userMountFlags,
						},
					},
				},
				TargetPath:    filepath.Join(t.TempDir(), "target"),
				VolumeContext: tt.volumeContext,
			}

			err := publishVolume(context.Background(), req, "powerscale.test.local:/ifs/data/test-vol")
			assert.NoError(t, err)

			hasXprtsec := false
			xprtsecCount := 0
			for _, o := range capturedOpts {
				if o == "xprtsec=mtls" {
					hasXprtsec = true
					xprtsecCount++
				}
			}

			if tt.wantXprtsec {
				assert.True(t, hasXprtsec, "expected xprtsec=mtls in mount options, got: %v", capturedOpts)
			} else {
				assert.False(t, hasXprtsec, "did not expect xprtsec=mtls in mount options, got: %v", capturedOpts)
			}

			// Never duplicate
			assert.LessOrEqual(t, xprtsecCount, 1, "xprtsec=mtls must not be duplicated, count=%d opts=%v", xprtsecCount, capturedOpts)
		})
	}
}

func Test_bindRemountOptions(t *testing.T) {
	assert.Empty(t, bindRemountOptions([]string{"vers=3", "nfsvers=4", "hard"}, false), "fs specific options must not reach the bind remount")
	assert.Equal(t, []string{"ro"}, bindRemountOptions([]string{"vers=3"}, true))
	assert.Equal(t, []string{"noexec", "nosuid", "ro"}, bindRemountOptions([]string{"noexec", "vers=3", "nosuid", "rw"}, true))
	assert.Equal(t, []string{"ro"}, bindRemountOptions([]string{"ro"}, false), "ro in the mount flags must be honoured on the bind mount")
	assert.Equal(t, []string{"ro"}, bindRemountOptions([]string{"ro"}, true), "ro must not be duplicated")
	assert.Equal(t, []string{"suid", "dev", "exec", "diratime", "atime", "strictatime", "nostrictatime", "nosymfollow"},
		bindRemountOptions([]string{"suid", "dev", "exec", "diratime", "atime", "strictatime", "nostrictatime", "nosymfollow"}, false),
		"every per-mount VFS flag must be applied to the bind mount")
	assert.Equal(t, []string{"nodev"}, bindRemountOptions([]string{"nodev", "nodev"}, false), "flags must not be duplicated")
	assert.Empty(t, bindRemountOptions(nonPerMountFlags, false),
		"superblock and no-op flags are not per-mount options and must be left to the staging mount")
}

// kernelObservedBindOpts is the per-mount option list (mountinfo field 6) that the RHEL 9 kernel
// (5.14, util-linux 2.37) reports after "mount --bind" + "mount -o remount,bind,<flag>" on a mount
// whose options are "rw,relatime". It was captured in a private mount namespace and is the ground
// truth for which flags can be applied to, and verified on, a bind mount.
var kernelObservedBindOpts = map[string][]string{
	"nosuid": {"rw", "nosuid", "relatime"}, "suid": {"rw", "relatime"},
	"nodev": {"rw", "nodev", "relatime"}, "dev": {"rw", "relatime"},
	"noexec": {"rw", "noexec", "relatime"}, "exec": {"rw", "relatime"},
	"noatime": {"rw", "noatime"}, "atime": {"rw", "relatime"},
	"nodiratime": {"rw", "nodiratime", "relatime"}, "diratime": {"rw", "relatime"},
	"relatime": {"rw", "relatime"}, "strictatime": {"rw"}, "nostrictatime": {"rw", "relatime"},
	"nosymfollow": {"rw", "relatime", "nosymfollow"},
	"ro":          {"ro", "relatime"},
}

// nonPerMountFlags are accepted by "remount,bind" but are not reported as per-mount options: they
// are superblock options (sync, dirsync, mand, lazytime and their negations) or have no per-mount
// effect (symfollow, norelatime). Re-applying them to the bind could never be verified on retry.
var nonPerMountFlags = []string{"sync", "async", "dirsync", "mand", "nomand", "lazytime", "nolazytime", "symfollow", "norelatime"}

// kernelBindOpts models the per-mount options the kernel reports for a bind mount of a "rw,relatime"
// staging mount after remount,bind with remountOpts.
func kernelBindOpts(remountOpts []string) []string {
	opts := []string{"rw", "relatime"}
	for _, o := range remountOpts {
		switch o {
		case "ro":
			opts[0] = "ro"
		case "nosuid", "nodev", "noexec", "nodiratime", "nosymfollow":
			if !contains(opts, o) {
				opts = append(opts, o)
			}
		case "noatime", "strictatime":
			kept := opts[:0]
			for _, x := range opts {
				if x != "relatime" && x != "noatime" {
					kept = append(kept, x)
				}
			}
			opts = kept
			if o == "noatime" {
				opts = append(opts, "noatime")
			}
		}
	}
	return opts
}

// Every flag applied to a bind mount must be one whose effect the kernel reports, otherwise a retried
// publish of an already correct target could never be recognised.
func Test_bindRemountFlags_AreKernelVerifiable(t *testing.T) {
	for f := range bindRemountFlags {
		observed, ok := kernelObservedBindOpts[f]
		if !assert.True(t, ok, "flag %q has no kernel-observed behaviour; verify it before applying it to bind mounts", f) {
			continue
		}
		assert.ElementsMatch(t, observed, kernelBindOpts([]string{f}), "kernel model for %q", f)
		assert.True(t, bindOptionsMatch(observed, []string{f}, false), "a bind created with %q must match on retry", f)
	}
	assert.True(t, bindOptionsMatch(kernelObservedBindOpts["ro"], []string{"ro"}, false))
	for _, f := range nonPerMountFlags {
		assert.False(t, bindRemountFlags[f], "%q is not a per-mount flag", f)
		assert.True(t, bindOptionsMatch([]string{"rw", "relatime"}, []string{"vers=3", f}, false),
			"%q is applied by the staging mount and must not block a retried publish", f)
	}
}

func Test_bindOptionsMatch(t *testing.T) {
	tests := []struct {
		name     string
		opts     []string
		flags    []string
		readonly bool
		want     bool
	}{
		{"rw matches rw request", []string{"rw", "relatime"}, []string{"vers=3"}, false, true},
		{"rw does not satisfy readonly", []string{"rw", "relatime"}, nil, true, false},
		{"ro does not satisfy read-write", []string{"ro", "relatime"}, nil, false, false},
		{"ro flag requires ro", []string{"rw"}, []string{"ro"}, false, false},
		{"ro satisfies readonly", []string{"ro", "relatime"}, nil, true, true},
		{"missing noexec", []string{"rw", "nosuid"}, []string{"noexec", "nosuid"}, false, false},
		{"present noexec", []string{"rw", "nosuid", "noexec"}, []string{"noexec", "nosuid"}, false, true},
		{"exec conflicts with noexec", []string{"rw", "noexec"}, []string{"exec"}, false, false},
		{"strictatime conflicts with relatime", []string{"rw", "relatime"}, []string{"strictatime"}, false, false},
		{"atime conflicts with noatime", []string{"rw", "noatime"}, []string{"atime"}, false, false},
		{"nosymfollow present", []string{"rw", "relatime", "nosymfollow"}, []string{"nosymfollow"}, false, true},
		{"nosymfollow missing", []string{"rw", "relatime"}, []string{"nosymfollow"}, false, false},
		{"sync is a staging option", []string{"rw", "relatime"}, []string{"vers=3", "sync"}, false, true},
		{"norelatime is not verifiable", []string{"rw", "relatime"}, []string{"norelatime"}, false, true},
		{"empty options never match", nil, nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, bindOptionsMatch(tt.opts, tt.flags, tt.readonly))
		})
	}
}

func Test_isNFSMountOf(t *testing.T) {
	export := "10.0.0.1:/ifs/data/vol"
	assert.True(t, isNFSMountOf(gofsutil.Info{Type: "nfs", Device: export}, export))
	assert.True(t, isNFSMountOf(gofsutil.Info{Type: "nfs4", Device: "10.0.0.1:/ifs/data/vol/"}, export), "trailing slash is not significant")
	assert.True(t, isNFSMountOf(gofsutil.Info{Type: "nfs", Device: "Array.Example.COM:/ifs/data/vol"}, "array.example.com:/ifs/data/vol"), "host names are case insensitive")
	assert.False(t, isNFSMountOf(gofsutil.Info{Type: "nfs", Device: "10.0.0.1:/ifs/data/other"}, export), "different export")
	assert.False(t, isNFSMountOf(gofsutil.Info{Type: "nfs", Device: "10.0.0.2:/ifs/data/vol"}, export), "same path on another array")
	assert.False(t, isNFSMountOf(gofsutil.Info{Type: "xfs", Device: export}, export), "not NFS")
	assert.False(t, isNFSMountOf(gofsutil.Info{Type: "nfs", Device: "garbage"}, export))
}

func Test_lockMountPath(t *testing.T) {
	unlock, err := lockMountPath(context.Background(), "/p")
	assert.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = lockMountPath(ctx, "/p")
	if assert.Error(t, err, "a second caller must wait for the first") {
		assert.Equal(t, codes.Aborted, status.Code(err))
	}

	other, err := lockMountPath(context.Background(), "/other")
	assert.NoError(t, err, "different paths do not block each other")
	other()

	unlock()
	again, err := lockMountPath(context.Background(), "/p")
	assert.NoError(t, err, "the lock is released")
	again()
	mountPathLocks.mu.Lock()
	assert.Empty(t, mountPathLocks.locks, "released locks must not leak")
	mountPathLocks.mu.Unlock()
}

// Test_bindMount verifies the exact mount invocations: the options are applied with remount,bind so the
// shared NFS superblock is never remounted, and vers=3 is not passed.
func Test_bindMount(t *testing.T) {
	old := execMountFunc
	defer func() { execMountFunc = old }()
	var calls [][]string
	execMountFunc = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, args)
		return nil, nil
	}

	assert.NoError(t, bindMount(context.Background(), "/stage", "/target", []string{"vers=3"}, false))
	assert.Equal(t, [][]string{{"--bind", "--", "/stage", "/target"}}, calls, "no remount is needed for a read-write bind mount")

	calls = nil
	assert.NoError(t, bindMount(context.Background(), "/stage", "/target", []string{"vers=3"}, true))
	assert.Equal(t, [][]string{{"--bind", "--", "/stage", "/target"}, {"-o", "remount,bind,ro", "--", "/target"}}, calls)

	execMountFunc = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "-o" {
			return []byte("mount point is busy"), errors.New("exit status 32")
		}
		return nil, nil
	}
	err := bindMount(context.Background(), "/stage", "/target", nil, true)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "mount point is busy")
	}
}

func Test_unmountAllLayers(t *testing.T) {
	defer func(g func() func(context.Context) ([]gofsutil.Info, error), u func() func(context.Context, string) error) {
		getGetMountsFunc, getUnmountFunc = g, u
	}(getGetMountsFunc, getUnmountFunc)

	t.Run("removes every stacked layer", func(t *testing.T) {
		table := newFakeMountTable()
		for i := 0; i < 5; i++ {
			table.entries = append(table.entries, gofsutil.Info{Path: "/t", Device: "d", Type: "nfs"})
		}
		table.entries = append(table.entries, gofsutil.Info{Path: "/other", Device: "d", Type: "nfs"})
		getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) { return table.list }
		getUnmountFunc = func() func(context.Context, string) error { return table.unmount }
		assert.NoError(t, unmountAllLayers(context.Background(), "/t"))
		n, _ := countMountsAt(context.Background(), "/t")
		assert.Zero(t, n)
		o, _ := countMountsAt(context.Background(), "/other")
		assert.Equal(t, 1, o, "unrelated mounts must be left alone")
	})

	t.Run("unmount failure is reported", func(t *testing.T) {
		getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) {
			return func(context.Context) ([]gofsutil.Info, error) { return []gofsutil.Info{{Path: "/t"}}, nil }
		}
		getUnmountFunc = func() func(context.Context, string) error {
			return func(context.Context, string) error { return errors.New("busy") }
		}
		err := unmountAllLayers(context.Background(), "/t")
		if assert.Error(t, err) {
			assert.Contains(t, err.Error(), "error unmounting target")
		}
	})

	t.Run("stops instead of looping when layers do not go away", func(t *testing.T) {
		calls := 0
		getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) {
			return func(context.Context) ([]gofsutil.Info, error) { return []gofsutil.Info{{Path: "/t"}}, nil }
		}
		getUnmountFunc = func() func(context.Context, string) error {
			return func(context.Context, string) error { calls++; return nil }
		}
		err := unmountAllLayers(context.Background(), "/t")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "cleanup made no progress")
		assert.Equal(t, 1, calls)
	})

	t.Run("removes a very large stack of layers", func(t *testing.T) {
		table := newFakeMountTable()
		for i := 0; i < 5000; i++ {
			table.entries = append(table.entries, gofsutil.Info{Path: "/t", Device: "d", Type: "nfs"})
		}
		getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) { return table.list }
		getUnmountFunc = func() func(context.Context, string) error {
			return func(_ context.Context, target string) error {
				table.mu.Lock()
				defer table.mu.Unlock()
				for i := len(table.entries) - 1; i >= 0; i-- {
					if table.entries[i].Path == target {
						table.entries = append(table.entries[:i], table.entries[i+1:]...)
						return nil
					}
				}
				return nil
			}
		}

		assert.NoError(t, unmountAllLayers(context.Background(), "/t"))
		n, _ := countMountsAt(context.Background(), "/t")
		assert.Zero(t, n, "all mount layers must be removed")
	})

	t.Run("expired context stops the cleanup", func(t *testing.T) {
		calls := 0
		getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) {
			return func(context.Context) ([]gofsutil.Info, error) { return []gofsutil.Info{{Path: "/t"}}, nil }
		}
		getUnmountFunc = func() func(context.Context, string) error {
			return func(context.Context, string) error { calls++; return nil }
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := unmountAllLayers(ctx, "/t")
		if assert.Error(t, err) {
			assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
		}
		assert.Zero(t, calls)
	})

	t.Run("mount table unreadable", func(t *testing.T) {
		getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) {
			return func(context.Context) ([]gofsutil.Info, error) { return nil, errors.New("no mountinfo") }
		}
		assert.Error(t, unmountAllLayers(context.Background(), "/t"))
	})
}

// CSME-334 stateful mount-table test fixture.
type fakeMountTable struct {
	mu        sync.Mutex
	entries   []gofsutil.Info
	unmounted []string
	// hidden counts the layers per path that exist in the kernel but that gofsutil.GetMounts does not
	// list, such as a tmpfs or an overlay.
	hidden map[string]int
	// hiddenPaths are mount points, not listed by gofsutil.GetMounts, that rawSubmounts reports.
	hiddenPaths []string
}

// rawSubmounts mirrors rawSubmountsOf: every mount point below p, listed or not.
func (m *fakeMountTable) rawSubmounts(_ context.Context, p string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var below []string
	for _, mp := range m.hiddenPaths {
		if strings.HasPrefix(mp, p+"/") {
			below = append(below, mp)
		}
	}
	for _, e := range m.entries {
		if strings.HasPrefix(e.Path, p+"/") {
			below = append(below, e.Path)
		}
	}
	return below, nil
}

// rawCount mirrors countRawMountsAt: every layer on p, listed or not.
func (m *fakeMountTable) rawCount(_ context.Context, p string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.hidden[p]
	for _, e := range m.entries {
		if e.Path == p {
			n++
		}
	}
	return n, nil
}

func newFakeMountTable(initial ...gofsutil.Info) *fakeMountTable {
	return &fakeMountTable{entries: append([]gofsutil.Info(nil), initial...)}
}

func (m *fakeMountTable) list(_ context.Context) ([]gofsutil.Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]gofsutil.Info(nil), m.entries...), nil
}

// mount records the mount. A bind mount of a path that is not itself a mount point exposes the
// node's local filesystem, exactly as the kernel does for an unstaged directory.
func (m *fakeMountTable) mount(source, target, fsType string, opts ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fsType == "nfs" {
		m.entries = append(m.entries, gofsutil.Info{Device: source, Path: target, Type: "nfs", Opts: []string{"rw"}})
		return nil
	}
	if contains(opts, "bind") {
		entry := gofsutil.Info{Device: "/dev/sda4", Path: target, Type: "xfs"}
		for _, e := range m.entries {
			if e.Path == source {
				entry = gofsutil.Info{Device: e.Device, Path: target, Type: e.Type}
			}
		}
		m.entries = append(m.entries, entry)
	}
	return nil
}

// bind mirrors bindMount: the target exposes whatever backs source, or the local filesystem when
// source is not itself a mount point, and carries the per-mount options the remount applies.
func (m *fakeMountTable) bind(_ context.Context, source, target string, flags []string, ro bool) error {
	if err := m.mount(source, target, "", "bind"); err != nil {
		return err
	}
	opts := kernelBindOpts(bindRemountOptions(flags, ro))
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[len(m.entries)-1].Opts = opts
	return nil
}

// unmount removes only the topmost layer on target, as umount(2) does.
func (m *fakeMountTable) unmount(_ context.Context, target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.unmounted = append(m.unmounted, target)
	for i := len(m.entries) - 1; i >= 0; i-- {
		if m.entries[i].Path == target {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			break
		}
	}
	return nil
}

func TestUnpublishVolume_RemovesEveryLayer(t *testing.T) {
	layer := gofsutil.Info{Device: "10.0.0.1:/ifs/data/vol-export", Path: "/pods/p/volumes/vol/mount", Type: "nfs"}
	table := newFakeMountTable(layer, layer, layer, layer)
	oldGet, oldUnmount, oldRemove := getGetMountsFunc, getUnmountFunc, getOsRemoveFunc
	defer func() { getGetMountsFunc, getUnmountFunc, getOsRemoveFunc = oldGet, oldUnmount, oldRemove }()
	getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) { return table.list }
	getUnmountFunc = func() func(ctx context.Context, target string) error { return table.unmount }
	removedAtZero := false
	getOsRemoveFunc = func() func(string) error {
		return func(target string) error {
			n, _ := countMountsAt(context.Background(), target)
			assert.Zero(t, n)
			removedAtZero = true
			return nil
		}
	}

	err := unpublishVolume(context.Background(), &csi.NodeUnpublishVolumeRequest{TargetPath: layer.Path}, "vol-export", knownExportPaths("/ifs/data/vol-export"))
	assert.NoError(t, err)
	assert.Len(t, table.unmounted, 4)
	assert.True(t, removedAtZero)
	n, _ := countMountsAt(context.Background(), layer.Path)
	assert.Zero(t, n)
}

// useFakeUnmountTable routes the mount table, the raw mount count, unmount and path removal to table.
func useFakeUnmountTable(t *testing.T, table *fakeMountTable) {
	oldGet, oldUnmount, oldRemove, oldRaw, oldSub := getGetMountsFunc, getUnmountFunc, getOsRemoveFunc, getRawMountCountFunc, getRawSubmountsFunc
	t.Cleanup(func() {
		getGetMountsFunc, getUnmountFunc, getOsRemoveFunc, getRawMountCountFunc, getRawSubmountsFunc = oldGet, oldUnmount, oldRemove, oldRaw, oldSub
	})
	getRawSubmountsFunc = func() func(context.Context, string) ([]string, error) { return table.rawSubmounts }
	getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) { return table.list }
	getUnmountFunc = func() func(ctx context.Context, target string) error { return table.unmount }
	getOsRemoveFunc = func() func(string) error { return func(string) error { return nil } }
	getRawMountCountFunc = func() func(context.Context, string) (int, error) { return table.rawCount }
}

const (
	unpublishTarget     = "/pods/p/volumes/vol/mount"
	unpublishVolume1    = "vol-export"
	unpublishExportPath = "/ifs/data/vol-export"
)

func ownedUnpublishLayer() gofsutil.Info {
	return gofsutil.Info{Device: "10.0.0.1:" + unpublishExportPath, Path: unpublishTarget, Type: "nfs"}
}

func ownedExportPaths() exportPathsFunc {
	return knownExportPaths(unpublishExportPath)
}

func unpublishReq() *csi.NodeUnpublishVolumeRequest {
	return &csi.NodeUnpublishVolumeRequest{TargetPath: unpublishTarget}
}

// CSME-334 review: unpublish and unstage must only remove layers of the requested volume. Ownership is
// the exact normalized export path of an NFS mount, never a match on the volume name.
func TestUnpublishVolume_PreservesForeignStackedLayer(t *testing.T) {
	foreign := map[string]gofsutil.Info{
		"local file system":                 {Device: "/dev/sda4", Path: unpublishTarget, Type: "xfs"},
		"another NFS export":                {Device: "10.0.0.1:/ifs/data/other-vol", Path: unpublishTarget, Type: "nfs"},
		"sibling whose name has the vol":    {Device: "10.0.0.1:/ifs/data/vol-export-2", Path: unpublishTarget, Type: "nfs"},
		"prefix sibling":                    {Device: "10.0.0.1:/ifs/data/vol-exp", Path: unpublishTarget, Type: "nfs"},
		"same name under another isiPath":   {Device: "10.0.0.1:/ifs/other/vol-export", Path: unpublishTarget, Type: "nfs"},
		"directory under the export":        {Device: "10.0.0.1:/ifs/data/vol-export/pvc-1", Path: unpublishTarget, Type: "nfs"},
		"same path, not an NFS file system": {Device: "10.0.0.1:/ifs/data/vol-export", Path: unpublishTarget, Type: "fuse.sshfs"},
	}
	for name, layer := range foreign {
		t.Run(name, func(t *testing.T) {
			table := newFakeMountTable(ownedUnpublishLayer(), layer)
			useFakeUnmountTable(t, table)

			err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.Contains(t, err.Error(), layer.Device, "the conflicting mount must be named")
			assert.Contains(t, err.Error(), "findmnt --mountpoint '"+unpublishTarget+"'", "the recovery step must be given")
			assert.Empty(t, table.unmounted, "nothing may be unmounted")
			assert.Len(t, table.entries, 2, "both layers must be preserved")
		})
	}
}

// A target that only holds a mount of something else is not the volume's and is not unmounted, even
// when the device contains the volume name.
func TestUnpublishVolume_ForeignOnlyTargetIsRejected(t *testing.T) {
	for _, layer := range []gofsutil.Info{
		{Device: "10.0.0.1:/ifs/data/vol-export-2", Path: unpublishTarget, Type: "nfs"},
		{Device: "/dev/sda4", Path: unpublishTarget, Type: "xfs"},
	} {
		table := newFakeMountTable(layer)
		useFakeUnmountTable(t, table)

		err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), layer.Device)
		assert.Empty(t, table.unmounted, layer.Device)
		assert.Len(t, table.entries, 1, layer.Device)
	}
}

// Every layer of the volume must come from the same NFS server. A layer of the same path from another
// server is not proven to be the volume's, so nothing is unmounted.
func TestUnpublishVolume_MixedServerStackIsRejected(t *testing.T) {
	other := ownedUnpublishLayer()
	other.Device = "10.0.0.2:" + unpublishExportPath
	table := newFakeMountTable(ownedUnpublishLayer(), other)
	useFakeUnmountTable(t, table)

	err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "different NFS servers")
	assert.Empty(t, table.unmounted)
	assert.Len(t, table.entries, 2)
}

// The export path is normalized and the server name compared without case, so an NFSv4 mount, a
// trailing slash or a differently cased SmartConnect name is still the volume's.
func TestUnpublishVolume_OwnedLayerVariants(t *testing.T) {
	table := newFakeMountTable(
		gofsutil.Info{Device: "Zone.Example.com:" + unpublishExportPath + "/", Path: unpublishTarget, Type: "nfs4"},
		gofsutil.Info{Device: "zone.example.com:/ifs//data/vol-export", Path: unpublishTarget, Type: "nfs"},
	)
	useFakeUnmountTable(t, table)

	err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, knownExportPaths(unpublishExportPath+"/"))
	assert.NoError(t, err)
	assert.Len(t, table.unmounted, 2)
	assert.Empty(t, table.entries)
}

// The array is only asked for the export path when the target holds a mount, and a failed lookup
// unmounts nothing.
func TestUnpublishVolume_ExportPathsLookup(t *testing.T) {
	calls := 0
	failing := func(context.Context) ([]string, error) {
		calls++
		return nil, status.Error(codes.Unavailable, "array unreachable")
	}

	useFakeUnmountTable(t, newFakeMountTable())
	assert.NoError(t, unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, failing))
	assert.Zero(t, calls, "an unmounted target must not need the array")

	table := newFakeMountTable(ownedUnpublishLayer())
	useFakeUnmountTable(t, table)
	err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, failing)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, calls)
	assert.Empty(t, table.unmounted)
}

// A tmpfs or an overlay is not listed by gofsutil.GetMounts, so it must be found through the raw
// mount table. This is the case that removed a foreign tmpfs bind mount on the cluster.
func TestUnpublishVolume_PreservesUnlistedLayer(t *testing.T) {
	table := newFakeMountTable(ownedUnpublishLayer())
	table.hidden = map[string]int{unpublishTarget: 1}
	useFakeUnmountTable(t, table)

	err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "1 mount(s) of a file system type this driver does not manage")
	assert.Contains(t, err.Error(), "findmnt --mountpoint '"+unpublishTarget+"'", "the recovery step must be given")
	assert.Empty(t, table.unmounted, "nothing may be unmounted")
	assert.Len(t, table.entries, 1)
}

// A mount below the target, of a listed (xfs bind of /etc) or an unlisted (tmpfs) file system, is not
// the volume's and makes umount of the target fail with EBUSY. It must be reported as a conflict
// before any unmount is attempted.
func TestUnpublishVolume_MountBelowTargetIsRejected(t *testing.T) {
	below := unpublishTarget + "/foreign-layer"
	cases := map[string]func(*fakeMountTable){
		"listed xfs bind mount": func(m *fakeMountTable) {
			m.entries = append(m.entries, gofsutil.Info{Device: "/dev/sda4", Path: below, Type: "xfs"})
		},
		"unlisted tmpfs": func(m *fakeMountTable) { m.hiddenPaths = []string{below} },
	}
	for name, addBelow := range cases {
		t.Run(name, func(t *testing.T) {
			table := newFakeMountTable(ownedUnpublishLayer())
			addBelow(table)
			useFakeUnmountTable(t, table)

			err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.Contains(t, err.Error(), below)
			assert.Contains(t, err.Error(), "findmnt -R '"+unpublishTarget+"'")
			assert.Empty(t, table.unmounted, "nothing may be unmounted")
		})
	}
}

// A sibling path that only shares the target as a string prefix is not below it.
func TestRawSubmountsOf(t *testing.T) {
	below, err := rawSubmountsOf(context.Background(), "/proc")
	assert.NoError(t, err)
	for _, mp := range below {
		assert.True(t, strings.HasPrefix(mp, "/proc/"), mp)
	}
	below, err = rawSubmountsOf(context.Background(), "/pro")
	assert.NoError(t, err)
	assert.Empty(t, below, "/proc is not below /pro")
}

func TestUnpublishVolume_HiddenOnlyLayerIsRejected(t *testing.T) {
	table := newFakeMountTable()
	table.hidden = map[string]int{unpublishTarget: 1}
	useFakeUnmountTable(t, table)

	err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, table.unmounted)
}

// Ownership is verified again before every unmount: a foreign mount that appears on the target while
// the cleanup runs must stop it.
func TestUnpublishVolume_StopsWhenForeignLayerAppearsDuringCleanup(t *testing.T) {
	table := newFakeMountTable(ownedUnpublishLayer(), ownedUnpublishLayer())
	useFakeUnmountTable(t, table)
	getUnmountFunc = func() func(ctx context.Context, target string) error {
		return func(ctx context.Context, target string) error {
			if err := table.unmount(ctx, target); err != nil {
				return err
			}
			table.mu.Lock()
			table.entries = append(table.entries, gofsutil.Info{Device: "/dev/sda4", Path: target, Type: "xfs"})
			table.mu.Unlock()
			return nil
		}
	}

	err := unpublishVolume(context.Background(), unpublishReq(), unpublishVolume1, ownedExportPaths())
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Len(t, table.unmounted, 1, "only one unmount may run before the foreign layer is noticed")
}

func TestUnmountVolumeLayers_FailsWithoutProgress(t *testing.T) {
	table := newFakeMountTable(ownedUnpublishLayer(), ownedUnpublishLayer())
	useFakeUnmountTable(t, table)
	calls := 0
	getUnmountFunc = func() func(ctx context.Context, target string) error {
		return func(context.Context, string) error { calls++; return nil }
	}

	err := unmountVolumeLayers(context.Background(), unpublishTarget, unpublishVolume1, []string{unpublishExportPath})
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Equal(t, 1, calls, "cleanup must not loop when unmount makes no progress")
}

func TestUnmountVolumeLayers_UnmountErrorAndExpiredContext(t *testing.T) {
	table := newFakeMountTable(ownedUnpublishLayer())
	useFakeUnmountTable(t, table)
	getUnmountFunc = func() func(ctx context.Context, target string) error {
		return func(context.Context, string) error { return errors.New("busy") }
	}
	err := unmountVolumeLayers(context.Background(), unpublishTarget, unpublishVolume1, []string{unpublishExportPath})
	assert.Equal(t, codes.Internal, status.Code(err))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = unmountVolumeLayers(ctx, unpublishTarget, unpublishVolume1, []string{unpublishExportPath})
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
}

func TestPrepareBindTarget_PreservesUnlistedLayer(t *testing.T) {
	table := newFakeMountTable(ownedUnpublishLayer(), ownedUnpublishLayer())
	table.hidden = map[string]int{unpublishTarget: 1}
	useFakeUnmountTable(t, table)

	_, err := prepareBindTarget(context.Background(), unpublishTarget, "10.0.0.1:/ifs/data/vol-export", nil, false)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, table.unmounted)
	assert.Len(t, table.entries, 2)
}

func TestPrepareBindTarget_HiddenOnlyLayerIsRejected(t *testing.T) {
	table := newFakeMountTable()
	table.hidden = map[string]int{unpublishTarget: 1}
	useFakeUnmountTable(t, table)

	alreadyMounted, err := prepareBindTarget(context.Background(), unpublishTarget, "10.0.0.1:/ifs/data/vol-export", nil, false)
	assert.False(t, alreadyMounted)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, table.unmounted)
}

func TestTargetRemovalDoesNotRecurse(t *testing.T) {
	target := filepath.Join(t.TempDir(), "target")
	file := filepath.Join(target, "data", "file")
	assert.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	assert.NoError(t, os.WriteFile(file, []byte("data"), 0o600))

	err := getOsRemoveFunc()(target)
	assert.Error(t, err)
	assert.FileExists(t, file)
}

func TestUnpublishVolume_PreservesNonEmptyTarget(t *testing.T) {
	target := filepath.Join(t.TempDir(), "target")
	file := filepath.Join(target, "data", "file")
	assert.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	assert.NoError(t, os.WriteFile(file, []byte("data"), 0o600))

	layer := gofsutil.Info{Device: "10.0.0.1:/ifs/data/vol", Path: target, Type: "nfs"}
	table := newFakeMountTable(layer)
	useFakeUnmountTable(t, table)
	getOsRemoveFunc = func() func(string) error { return os.Remove }

	err := unpublishVolume(context.Background(), &csi.NodeUnpublishVolumeRequest{TargetPath: target}, "vol", knownExportPaths("/ifs/data/vol"))
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "verified mount layers of volume 'vol' were unmounted")
	assert.Contains(t, err.Error(), "local file system, not to the volume")
	assert.FileExists(t, file)
	assert.Len(t, table.unmounted, 1)
}

// A removal failure other than a non-empty directory (for example a path still busy) keeps the
// generic error and never claims that only local files remain.
func TestUnpublishVolume_OtherRemoveErrorIsInternal(t *testing.T) {
	table := newFakeMountTable(ownedUnpublishLayer())
	useFakeUnmountTable(t, table)
	getOsRemoveFunc = func() func(string) error {
		return func(p string) error { return &os.PathError{Op: "remove", Path: p, Err: syscall.EBUSY} }
	}

	err := unpublishVolume(context.Background(), &csi.NodeUnpublishVolumeRequest{TargetPath: unpublishTarget}, unpublishVolume1, knownExportPaths(unpublishExportPath))
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "error removing target path")
	assert.NotContains(t, err.Error(), "local file system")
}

// A failed mount attempt that still left a layer on the target is not retried, so the retry loop can
// never stack a second layer.
func TestPublishVolume_RetryStopsWhenFailedMountLeftLayer(t *testing.T) {
	oldMount, oldGet, oldRaw, oldSub := getMountFunc, getGetMountsFunc, getRawMountCountFunc, getRawSubmountsFunc
	defer func() {
		getMountFunc, getGetMountsFunc, getRawMountCountFunc, getRawSubmountsFunc = oldMount, oldGet, oldRaw, oldSub
	}()
	getGetMountsFunc = func() func(context.Context) ([]gofsutil.Info, error) {
		return func(context.Context) ([]gofsutil.Info, error) { return nil, nil }
	}
	getRawSubmountsFunc = func() func(context.Context, string) ([]string, error) {
		return func(context.Context, string) ([]string, error) { return nil, nil }
	}
	layers := 0
	getRawMountCountFunc = func() func(context.Context, string) (int, error) {
		return func(context.Context, string) (int, error) { return layers, nil }
	}
	attempts := 0
	getMountFunc = func() func(context.Context, string, string, string, ...string) error {
		return func(context.Context, string, string, string, ...string) error {
			attempts++
			layers = 1
			return errors.New("access denied by server while mounting")
		}
	}

	req := &csi.NodePublishVolumeRequest{
		VolumeId:   "vol-1",
		TargetPath: filepath.Join(t.TempDir(), "target"),
		VolumeCapability: &csi.VolumeCapability{
			AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
			AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
		},
	}
	err := publishVolume(context.Background(), req, "10.0.0.1:/ifs/data/vol-1")
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "was not retried")
	assert.Equal(t, 1, attempts)
}

func TestCountRawMountsAt(t *testing.T) {
	n, err := countRawMountsAt(context.Background(), "/proc")
	assert.NoError(t, err)
	assert.GreaterOrEqual(t, n, 1, "/proc is a mount point")
	n, err = countRawMountsAt(context.Background(), "/no/such/mount/point")
	assert.NoError(t, err)
	assert.Zero(t, n)
}

func TestEnsureNoUnlistedLayers_RawCountError(t *testing.T) {
	old := getRawMountCountFunc
	defer func() { getRawMountCountFunc = old }()
	getRawMountCountFunc = func() func(context.Context, string) (int, error) {
		return func(context.Context, string) (int, error) { return 0, errors.New("boom") }
	}
	assert.Equal(t, codes.Internal, status.Code(ensureNoUnlistedLayers(context.Background(), "/t", 0)))
}

// Publishing must not hide a foreign mount below the target: a target holding only a mount below it,
// or already holding the volume's bind with a mount below it, is a conflict.
func TestPrepareBindTarget_MountBelowTargetIsRejected(t *testing.T) {
	below := unpublishTarget + "/foreign-layer"
	for name, entries := range map[string][]gofsutil.Info{
		"nothing on the target": nil,
		"volume already bound":  {ownedUnpublishLayer()},
	} {
		t.Run(name, func(t *testing.T) {
			table := newFakeMountTable(entries...)
			table.hiddenPaths = []string{below}
			useFakeUnmountTable(t, table)

			done, err := prepareBindTarget(context.Background(), unpublishTarget, "10.0.0.1:"+unpublishExportPath, nil, false)
			assert.False(t, done)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.Empty(t, table.unmounted)
		})
	}
}
