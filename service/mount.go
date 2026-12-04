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
package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dell/csi-powerscale/v2/common/constants"
	csmlog "github.com/dell/csmlog"
	"github.com/dell/gofsutil"
	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func publishVolume(
	ctx context.Context,
	req *csi.NodePublishVolumeRequest,
	nfsExportURL string,
) error {
	return publishVolumeFunc(ctx, req, nfsExportURL)
}

var (
	getGetMountsFunc = func() func(ctx context.Context) ([]gofsutil.Info, error) {
		return gofsutil.GetMounts
	}

	getMountFunc = func() func(ctx context.Context, source, target, fsType string, opts ...string) error {
		return gofsutil.Mount
	}

	getUnmountFunc = func() func(ctx context.Context, target string) error {
		return gofsutil.Unmount
	}

	// getRawMountCountFunc counts every mount stacked on a path, including the pseudo file systems
	// (tmpfs, overlay, proc ...) that gofsutil.GetMounts leaves out of its table.
	getRawMountCountFunc = func() func(ctx context.Context, p string) (int, error) {
		return countRawMountsAt
	}

	// getRawSubmountsFunc lists every mount below a path, of any file system type.
	getRawSubmountsFunc = func() func(ctx context.Context, p string) ([]string, error) {
		return rawSubmountsOf
	}

	getOsRemoveFunc = func() func(name string) error {
		return os.Remove
	}

	recordAuthFailureFunc = func() {
		// Default no-op; will be set by service if metrics enabled
	}

	publishVolumeFunc = func(
		ctx context.Context,
		req *csi.NodePublishVolumeRequest,
		nfsExportURL string,
	) error {
		volCap := req.GetVolumeCapability()
		if volCap == nil {
			return status.Error(codes.InvalidArgument,
				"Volume Capability is required")
		}

		accMode := volCap.GetAccessMode()
		if accMode == nil {
			return status.Error(codes.InvalidArgument,
				"Volume Access Mode is required")
		}
		mntVol := volCap.GetMount()
		if mntVol == nil {
			return status.Error(codes.InvalidArgument, "Invalid access type")
		}

		var mntOptions []string
		mntOptions = mntVol.GetMountFlags()
		csmlog.WithContext(ctx).Infof("The mountOptions received are: %s", mntOptions)

		// Inject xprtsec mount option when mTLS is enabled.
		// This is only triggered when NFSTransportSecurity is explicitly set
		// to "mtls" in the StorageClass; non-mTLS volumes are untouched.
		if nfsSec := req.GetVolumeContext()[constants.NFSTransportSecurityParam]; IsMTLSEnabled(nfsSec) {
			if !containsPrefix(mntOptions, "xprtsec=") {
				mntOptions = append(mntOptions, "xprtsec=mtls")
				csmlog.WithContext(ctx).Infof("Injected mount option 'xprtsec=mtls' for mTLS enforcement")
			}
		}

		target := req.GetTargetPath()
		if target == "" {
			return status.Error(codes.InvalidArgument,
				"Target Path is required")
		}

		// make sure target is created
		_, err := mkdir(ctx, target)
		if err != nil {
			return status.Error(codes.FailedPrecondition, fmt.Sprintf("Could not create '%s': '%s'", target, err.Error()))
		}
		roFlag := req.GetReadonly()
		rwOption := "rw"
		if roFlag {
			rwOption = "ro"
		}

		mntOptions = append(mntOptions, rwOption)

		f := csmlog.Fields{
			"ID":         req.VolumeId,
			"TargetPath": target,
			"ExportPath": nfsExportURL,
			"AccessMode": accMode.GetMode(),
		}
		csmlog.WithContext(ctx).WithFields(f).Info("Node publish volume params ")
		mnts, err := getGetMountsFunc()(ctx)
		if err != nil {
			return status.Errorf(codes.Internal,
				"could not reliably determine existing mount status: '%s'",
				err.Error())
		}

		listed := 0
		for _, m := range mnts {
			if m.Path == target {
				listed++
			}
		}
		if err := ensureNoUnlistedLayers(ctx, target, listed); err != nil {
			return err
		}

		// A mount is the requested export when its device matches exactly or, normalized, it is an NFS
		// mount of the same host and export path. Anything else directly on the target is not the
		// volume's: mounting over it would hide it, so it is reported and left in place.
		isExport := func(m gofsutil.Info) bool { return m.Device == nfsExportURL || isNFSMountOf(m, nfsExportURL) }
		for _, m := range mnts {
			if m.Path == target && !isExport(m) {
				return mountConflict(ctx, target,
					"target '%s' holds a mount of '%s' (%s), which is not NFS export '%s'",
					target, m.Device, m.Type, nfsExportURL)
			}
		}

		if len(mnts) != 0 {
			for _, m := range mnts {
				// check for idempotency
				// same volume
				if isExport(m) {
					if m.Path == target {
						// as per specs, T1=T2, P1=P2 - return OK
						if contains(m.Opts, rwOption) {
							csmlog.WithContext(ctx).WithFields(f).Debug(
								"mount already in place with same options",
							)
							return nil
						}
						// T1=T2, P1!=P2 - return AlreadyExists
						csmlog.WithContext(ctx).WithFields(f).Error("Mount point already in use by device with different options")
						return status.Error(codes.AlreadyExists, "Mount point already in use by device with different options")
					}
					// T1!=T2, P1==P2 || P1 != P2 - return FailedPrecondition for single node
					if accMode.GetMode() == csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER ||
						accMode.GetMode() == csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY ||
						accMode.GetMode() == csi.VolumeCapability_AccessMode_SINGLE_NODE_SINGLE_WRITER {
						csmlog.WithContext(ctx).WithFields(f).Error("Mount point already in use for same device")
						return status.Error(codes.FailedPrecondition, "Mount point already in use for same device")
					}
				}
			}
		}

		csmlog.WithContext(ctx).Infof("The mountOptions being used for mount are: %s", mntOptions)
		if err := getMountFunc()(ctx, nfsExportURL, target, "nfs", mntOptions...); err != nil {
			count := 0
			errmsg := err.Error()
			// Both substring validation is for NFSv3 and NFSv4 errors resp.
			for (strings.Contains(strings.ToLower(errmsg), "access denied by server while mounting") || strings.Contains(strings.ToLower(errmsg), "no such file or directory")) && count < 5 {
				// Record authentication failure on "access denied by server while mounting"
				if strings.Contains(strings.ToLower(errmsg), "access denied by server while mounting") && metricsEnabled {
					recordAuthFailureFunc()
				}
				time.Sleep(2 * time.Second)
				// The target held no mount before the first attempt. A failed attempt that still left a
				// layer must not be retried, or the retry would stack a second layer on it.
				if n, rawErr := getRawMountCountFunc()(ctx, target); rawErr != nil || n > 0 {
					return status.Errorf(codes.Internal,
						"mount of '%s' on '%s' failed (%v) and the mount status of the target could not be confirmed as empty "+
							"(layers: %d, error: %v), so it was not retried; kubelet's next retry re-checks the target",
						nfsExportURL, target, err, n, rawErr)
				}
				csmlog.WithContext(ctx).Infof("Mount retry attempt-%d", count)
				err = getMountFunc()(ctx, nfsExportURL, target, "nfs", mntOptions...)
				if err != nil {
					errmsg = err.Error()
				} else {
					break
				}
				count++
			}
			if err != nil {
				// Record authentication failure on final error if it's access denied
				if strings.Contains(strings.ToLower(err.Error()), "access denied by server while mounting") && metricsEnabled {
					recordAuthFailureFunc()
				}

				csmlog.WithContext(ctx).Errorf("%v", err)

				return err
			}
		}
		return nil
	}
)

// exportPathsFunc returns the normalized NFS export paths that a volume is mounted from. Cleanup calls
// it only when the path being cleaned holds a mount, so a path with nothing mounted is cleaned without
// contacting the array.
type exportPathsFunc func(ctx context.Context) ([]string, error)

// knownExportPaths returns an exportPathsFunc for export paths that the caller already knows.
func knownExportPaths(paths ...string) exportPathsFunc {
	return func(context.Context) ([]string, error) { return paths, nil }
}

// unpublishVolume unmounts the volume from the target path and removes the path. A layer belongs to
// the volume only when it is an NFS mount of one of the paths returned by exportPaths; volName only
// names the volume in messages and never authorizes an unmount.
func unpublishVolume(
	ctx context.Context,
	req *csi.NodeUnpublishVolumeRequest, volName string, exportPaths exportPathsFunc,
) error {
	target := req.GetTargetPath()
	if target == "" {
		return status.Error(codes.InvalidArgument,
			"Target Path is required")
	}

	csmlog.WithContext(ctx).Debugf("attempting to unmount '%s'", target)
	// Optimization: Only call exportPaths if there are NFS mounts at the target.
	// Pseudo filesystems are checked separately by ensureNoUnlistedLayers below.
	// This ensures ownership verification happens before any unmount attempt.
	layers, err := mountsAt(ctx, target)
	if err != nil {
		return err
	}
	if len(layers) == 0 {
		// No NFS mounts, check for pseudo filesystems (tmpfs, overlay) via ensureNoUnlistedLayers.
		// This catches hidden layers that gofsutil.GetMounts does not list.
		if err := ensureNoUnlistedLayers(ctx, target, 0); err != nil {
			return err
		}
		csmlog.WithContext(ctx).Debugf("target '%s' is not mounted", target)
		return nil
	}
	// There are NFS mounts, verify ownership before unmounting.
	// volumeLayersAt will check that each layer is an NFS mount of the volume's export path
	// and will reject foreign layers, mixed-host stacks, and hidden layers with FailedPrecondition.
	paths, err := exportPaths(ctx)
	if err != nil {
		return err
	}
	if err := unmountVolumeLayers(ctx, target, volName, paths); err != nil {
		return err
	}
	csmlog.WithContext(ctx).Debugf("unmounting '%s' succeeded", target)

	// Remove the target path after unmounting. The removal is never recursive: files left in the
	// directory were written to the node's local file system, not to the volume, and are preserved.
	if err := getOsRemoveFunc()(target); err != nil && !os.IsNotExist(err) {
		if errors.Is(err, syscall.ENOTEMPTY) {
			msg := fmt.Sprintf("the verified mount layers of volume '%s' were unmounted from '%s', but the directory is not empty, "+
				"so it was left in place: the files in it were written to the node's local file system, not to the volume. "+
				"Inspect them (ls -A '%s') and move them off the path: until then kubelet cannot remove the directory "+
				"and the volume stays attached to this node",
				volName, target, target)
			csmlog.WithContext(ctx).Warn(msg)
			return status.Error(codes.Internal, msg)
		}
		return status.Errorf(codes.Internal,
			"error removing target path '%s': '%s'", target, err.Error())
	}
	csmlog.WithContext(ctx).Debugf("removing target path '%s' succeeded", target)

	return nil
}

// mkdir creates the directory specified by path if needed.
// return pair is a bool flag of whether dir was created, and an error
func mkdir(ctx context.Context, path string) (bool, error) {
	st, err := os.Stat(path)
	if err == nil {
		if !st.IsDir() {
			return false, fmt.Errorf("existing path is not a directory")
		}
		return false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		csmlog.WithContext(ctx).WithFields(csmlog.Fields{"dir": path}).Errorf("Unable to stat dir : %v", err)
		return false, err
	}

	// Case when there is error and the error is fs.ErrNotExists.
	if err := os.MkdirAll(path, 0o750); err != nil {
		csmlog.WithContext(ctx).WithFields(csmlog.Fields{"dir": path}).Errorf("Unable to create dir : %v", err)
		return false, err
	}

	csmlog.WithContext(ctx).WithFields(csmlog.Fields{"path": path}).Debug("created directory")
	return true, nil
}

func contains(list []string, item string) bool {
	for _, x := range list {
		if x == item {
			return true
		}
	}
	return false
}

// containsPrefix returns true if any element in list starts with prefix.
func containsPrefix(list []string, prefix string) bool {
	for _, x := range list {
		if strings.HasPrefix(strings.ToLower(x), strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

// bindRollbackTimeout bounds the cleanup of a failed publish, which runs on its own context
// because the request context may already be expired.
const bindRollbackTimeout = 30 * time.Second

var (
	// execMountFunc runs the mount binary. It is a variable so tests can intercept it.
	execMountFunc = func(ctx context.Context, args ...string) ([]byte, error) {
		/* #nosec G204 */
		return exec.CommandContext(ctx, "mount", args...).CombinedOutput()
	}

	bindMountFunc = bindMount

	// bindRemountFlags are the per-mount VFS flags that can be applied to a bind mount with
	// "remount,bind" and whose effect the kernel reports in the per-mount options of mountinfo, so a
	// retried publish can verify them. Every other mount flag is applied only when the export is
	// mounted on the staging path, by NodeStageVolume or by re-staging, which receive the same mount
	// flags: file system options such as vers=3, hard or xprtsec, and superblock options such as
	// sync, dirsync, mand or lazytime, which a bind remount silently ignores.
	// "ro" is handled separately because it can also be requested through the readonly argument.
	bindRemountFlags = map[string]bool{
		"nosuid": true, "suid": true, "nodev": true, "dev": true, "noexec": true, "exec": true,
		"noatime": true, "atime": true, "nodiratime": true, "diratime": true,
		"relatime": true, "strictatime": true, "nostrictatime": true, "nosymfollow": true,
	}

	mountPathLocks = &pathLocker{locks: map[string]*pathLock{}}
)

// bindRemountOptions returns the per-mount options to apply to a bind mount after it is created.
func bindRemountOptions(mountFlags []string, readonly bool) []string {
	var opts []string
	for _, f := range mountFlags {
		if f == "ro" {
			readonly = true
		} else if bindRemountFlags[f] && !contains(opts, f) {
			opts = append(opts, f)
		}
	}
	if readonly {
		opts = append(opts, "ro")
	}
	return opts
}

// bindOptionsMatch reports whether a mount carrying the per-mount options opts (as listed in
// /proc/self/mountinfo) satisfies a publish with mountFlags and readonly.
func bindOptionsMatch(opts, mountFlags []string, readonly bool) bool {
	want := "rw"
	if readonly || contains(mountFlags, "ro") {
		want = "ro"
	}
	if !contains(opts, want) {
		return false
	}
	for _, f := range bindRemountOptions(mountFlags, readonly) {
		switch f {
		case "ro":
		case "suid", "dev", "exec", "diratime":
			if contains(opts, "no"+f) {
				return false
			}
		case "atime":
			if contains(opts, "noatime") {
				return false
			}
		case "strictatime":
			if contains(opts, "relatime") || contains(opts, "noatime") {
				return false
			}
		case "nostrictatime":
			// Not reported in mountinfo; the kernel falls back to relatime.
		default:
			if !contains(opts, f) {
				return false
			}
		}
	}
	return true
}

// bindMount bind-mounts source on target. Options are applied with "remount,bind" so that they only
// affect this mount and never the NFS superblock shared with the staging mount and other pods.
func bindMount(ctx context.Context, source, target string, mountFlags []string, readonly bool) error {
	if out, err := execMountFunc(ctx, "--bind", "--", source, target); err != nil {
		return fmt.Errorf("bind mount of '%s' on '%s' failed: %v: %s", source, target, err, strings.TrimSpace(string(out)))
	}
	if opts := bindRemountOptions(mountFlags, readonly); len(opts) > 0 {
		if out, err := execMountFunc(ctx, "-o", "remount,bind,"+strings.Join(opts, ","), "--", target); err != nil {
			return fmt.Errorf("remount of bind mount '%s' with options %v failed: %v: %s", target, opts, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// isNFSMountOf reports whether m is an NFS mount of exportURL ("host:/path"). It is the ownership
// test for mounts on the staging and target paths of a volume.
func isNFSMountOf(m gofsutil.Info, exportURL string) bool {
	if !strings.HasPrefix(m.Type, "nfs") {
		return false
	}
	host, exportPath, ok := splitNFSDevice(m.Device)
	wantHost, wantPath, wantOK := splitNFSDevice(exportURL)
	return ok && wantOK && strings.EqualFold(host, wantHost) && exportPath == wantPath
}

func splitNFSDevice(device string) (string, string, bool) {
	i := strings.Index(device, ":/")
	if i <= 0 {
		return "", "", false
	}
	return device[:i], path.Clean(device[i+1:]), true
}

// mountsAt returns the mounts stacked on p, bottom first.
func mountsAt(ctx context.Context, p string) ([]gofsutil.Info, error) {
	mnts, err := getGetMountsFunc()(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal,
			"could not reliably determine existing mount status: '%s'", err.Error())
	}
	var layers []gofsutil.Info
	for _, m := range mnts {
		if m.Path == p {
			layers = append(layers, m)
		}
	}
	return layers, nil
}

// countMountsAt returns how many mounts are stacked on path.
func countMountsAt(ctx context.Context, p string) (int, error) {
	layers, err := mountsAt(ctx, p)
	return len(layers), err
}

var mountinfoPathUnescaper = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// countRawMountsAt counts every mount stacked on p in /proc/self/mountinfo. gofsutil.GetMounts only
// lists NFS, FUSE, devtmpfs and device-backed mounts, so a layer such as a tmpfs or an overlay on
// the same path is not part of mountsAt and must be detected separately.
func countRawMountsAt(_ context.Context, p string) (int, error) {
	points, err := rawMountPoints()
	if err != nil {
		return 0, err
	}
	p = path.Clean(p)
	n := 0
	for _, mp := range points {
		if mp == p {
			n++
		}
	}
	return n, nil
}

// rawSubmountsOf returns the mount points in /proc/self/mountinfo that are below p, of any file system
// type.
func rawSubmountsOf(_ context.Context, p string) ([]string, error) {
	points, err := rawMountPoints()
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimSuffix(path.Clean(p), "/") + "/"
	var below []string
	for _, mp := range points {
		if strings.HasPrefix(mp, prefix) {
			below = append(below, mp)
		}
	}
	return below, nil
}

// rawMountPoints returns the mount point of every entry in /proc/self/mountinfo.
func rawMountPoints() ([]string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	var points []string
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 4 {
			points = append(points, mountinfoPathUnescaper.Replace(f[4]))
		}
	}
	return points, nil
}

// ensureNoSubmounts fails when a mount exists below target. Such a mount is not the volume's, and it
// makes the unmount of target fail with "device or resource busy", so nothing is unmounted.
func ensureNoSubmounts(ctx context.Context, target string) error {
	below, err := getRawSubmountsFunc()(ctx, target)
	if err != nil {
		return status.Errorf(codes.Internal,
			"could not reliably determine existing mount status: '%s'", err.Error())
	}
	if len(below) > 0 {
		return mountConflict(ctx, target,
			"target '%s' has %d mount(s) below it, for example '%s' (list them with: findmnt -R '%s')",
			target, len(below), below[0], target)
	}
	return nil
}

// ensureNoUnlistedLayers fails when target holds more mounts than the listed ones. The extra layers
// are unknown, so their owner cannot be proven and they must not be unmounted.
func ensureNoUnlistedLayers(ctx context.Context, target string, listed int) error {
	n, err := getRawMountCountFunc()(ctx, target)
	if err != nil {
		return status.Errorf(codes.Internal,
			"could not reliably determine existing mount status: '%s'", err.Error())
	}
	if n > listed {
		return mountConflict(ctx, target,
			"target '%s' holds %d mount(s) of a file system type this driver does not manage (for example tmpfs or overlay)",
			target, n-listed)
	}
	// A mount below target is not the volume's either: publishing over it would hide it, and it makes
	// the unmount of target fail with "device or resource busy".
	return ensureNoSubmounts(ctx, target)
}

// mountConflict reports a mount on target that the driver did not create and therefore leaves in place.
// The message says how to recover, and it is logged as an error so that it is visible in the driver
// log as well as in the kubelet log.
func mountConflict(ctx context.Context, target, format string, args ...interface{}) error {
	msg := fmt.Sprintf(format, args...) + fmt.Sprintf(
		"; it cannot be proven to belong to this volume, so it was left in place and nothing was unmounted. "+
			"To recover, unmount it on the node (list every mount on the path with: findmnt --mountpoint '%s'); "+
			"kubelet's next retry then completes the request", target)
	csmlog.WithContext(ctx).Error(msg)
	return status.Error(codes.FailedPrecondition, msg)
}

// isNFSType reports whether fsType is a file system type the driver mounts volumes with.
func isNFSType(fsType string) bool {
	return fsType == "nfs" || fsType == "nfs4"
}

// volumeLayersAt returns the layers stacked on target after proving that every one of them belongs to
// the volume: an NFS mount whose normalized export path is one of exportPaths, all from the same NFS
// server. A layer of anything else, layers from different servers, or a layer gofsutil.GetMounts does
// not list is a conflict: the target is left untouched and FailedPrecondition is returned. The NFS
// server is not compared with the array configuration, because a volume can be mounted through any
// address of the array (AzServiceIP, SmartConnect FQDN, custom topology endpoint).
func volumeLayersAt(ctx context.Context, target, volName string, exportPaths []string) ([]gofsutil.Info, error) {
	layers, err := mountsAt(ctx, target)
	if err != nil {
		return nil, err
	}
	var server string
	for i, l := range layers {
		host, exportPath, ok := splitNFSDevice(l.Device)
		if !isNFSType(l.Type) || !ok || !containsExportPath(exportPaths, exportPath) {
			return nil, mountConflict(ctx, target,
				"target '%s' of volume '%s' holds a mount of '%s' (%s), which is not an NFS mount of the volume's export path %v",
				target, volName, l.Device, l.Type, exportPaths)
		}
		if i > 0 && !strings.EqualFold(host, server) {
			return nil, mountConflict(ctx, target,
				"target '%s' of volume '%s' holds mounts of '%s' from different NFS servers ('%s' and '%s')",
				target, volName, exportPath, server, host)
		}
		server = host
	}
	if err := ensureNoUnlistedLayers(ctx, target, len(layers)); err != nil {
		return nil, err
	}
	return layers, nil
}

// containsExportPath reports whether p, a normalized export path, equals one of exportPaths.
func containsExportPath(exportPaths []string, p string) bool {
	for _, e := range exportPaths {
		if e != "" && path.Clean(e) == p {
			return true
		}
	}
	return false
}

// unmountVolumeLayers unmounts the layers of the volume from target, one at a time. Ownership of every
// remaining layer is verified before each unmount, so a mount of anything else is never removed, even
// when it appears on the target while cleanup runs.
func unmountVolumeLayers(ctx context.Context, target, volName string, exportPaths []string) error {
	prev := -1
	for {
		layers, err := volumeLayersAt(ctx, target, volName, exportPaths)
		if err != nil {
			return err
		}
		if len(layers) == 0 {
			return nil
		}
		if prev >= 0 && len(layers) >= prev {
			return status.Errorf(codes.Internal,
				"target '%s' still has %d mount(s) after unmounting one; cleanup made no progress",
				target, len(layers))
		}
		if err := ctx.Err(); err != nil {
			return status.Errorf(codes.DeadlineExceeded,
				"context expired while cleaning target '%s': %v", target, err)
		}
		if err := getUnmountFunc()(ctx, target); err != nil {
			return status.Errorf(codes.Internal,
				"error unmounting target '%s': '%s'", target, err.Error())
		}
		prev = len(layers)
	}
}

// unmountAllLayers unmounts every mount stacked on target. Failed or retried publishes can leave
// several layers on one path, and a single unmount would leave the path busy.
func unmountAllLayers(ctx context.Context, target string) error {
	for {
		before, err := countMountsAt(ctx, target)
		if err != nil {
			return err
		}
		if before == 0 {
			return nil
		}
		for i := 0; i < before; i++ {
			if err := ctx.Err(); err != nil {
				return status.Errorf(codes.DeadlineExceeded,
					"context expired while cleaning target '%s': %v", target, err)
			}
			if err := getUnmountFunc()(ctx, target); err != nil {
				return status.Errorf(codes.Internal,
					"error unmounting target '%s': '%s'", target, err.Error())
			}
		}
		after, err := countMountsAt(ctx, target)
		if err != nil {
			return err
		}
		if after == 0 {
			return nil
		}
		if after >= before {
			return status.Errorf(codes.Internal,
				"target '%s' still has %d mount(s) after unmounting %d; cleanup made no progress",
				target, after, before)
		}
	}
}

// prepareBindTarget makes target ready for a bind mount of exportURL. It reports true when the target
// already holds a single bind of exportURL with the requested per-mount options, so a retried publish
// is a no-op. Only layers of exportURL are owned by this volume and may be removed (several layers are
// left by failed or retried publishes); a target holding anything else is a conflict and is preserved.
func prepareBindTarget(ctx context.Context, target, exportURL string, mountFlags []string, readonly bool) (bool, error) {
	layers, err := mountsAt(ctx, target)
	if err != nil {
		return false, err
	}
	// This check must also run when mountsAt returns no driver-visible layers. A hidden tmpfs or
	// overlay mount must not be mistaken for an empty target and covered by the CSI bind mount.
	if err := ensureNoUnlistedLayers(ctx, target, len(layers)); err != nil {
		return false, err
	}
	if len(layers) == 0 {
		return false, nil
	}
	for _, l := range layers {
		if !isNFSMountOf(l, exportURL) {
			return false, status.Errorf(codes.FailedPrecondition,
				"target '%s' holds a mount of '%s' (%s) that does not belong to export '%s'; it is left in place",
				target, l.Device, l.Type, exportURL)
		}
	}
	if len(layers) == 1 {
		if bindOptionsMatch(layers[0].Opts, mountFlags, readonly) {
			return true, nil
		}
		return false, status.Errorf(codes.AlreadyExists,
			"target '%s' is already published from '%s' with options %v, which do not match the requested options %v",
			target, exportURL, layers[0].Opts, bindRemountOptions(mountFlags, readonly))
	}
	csmlog.WithContext(ctx).Warnf("target '%s' has %d stacked mounts of '%s'; unmounting them before bind-mounting", target, len(layers), exportURL)
	return false, unmountAllLayers(ctx, target)
}

type pathLock struct {
	ch   chan struct{}
	refs int
}

type pathLocker struct {
	mu    sync.Mutex
	locks map[string]*pathLock
}

// lockMountPath serializes mount table changes on one path across concurrent requests, so that a
// check of the mounts on the path and the mount or unmount that follows cannot interleave with
// another request. It fails with Aborted when ctx ends first; kubelet retries the request.
func lockMountPath(ctx context.Context, p string) (func(), error) {
	l := mountPathLocks
	l.mu.Lock()
	pl := l.locks[p]
	if pl == nil {
		pl = &pathLock{ch: make(chan struct{}, 1)}
		l.locks[p] = pl
	}
	pl.refs++
	l.mu.Unlock()

	release := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if pl.refs--; pl.refs == 0 {
			delete(l.locks, p)
		}
	}
	select {
	case pl.ch <- struct{}{}:
		return func() { <-pl.ch; release() }, nil
	case <-ctx.Done():
		release()
		return nil, status.Errorf(codes.Aborted, "an operation on '%s' is already in progress: %v", p, ctx.Err())
	}
}

func isVolumeMounted(ctx context.Context, filterStr string, target string) (bool, error) {
	mnts, err := getGetMountsFunc()(ctx)
	if err != nil {
		return false, status.Errorf(codes.Internal,
			"could not reliably determine existing mount status: '%s'",
			err.Error())
	}

	if len(mnts) != 0 {
		// Idempotence check not to return error if not published
		mounted := false
		for _, m := range mnts {
			if strings.Contains(m.Device, filterStr) {
				if m.Path == target {
					mounted = true
					return mounted, nil
				}
			}
		}
		if mounted == false {
			csmlog.WithContext(ctx).Debugf("target '%s' does not exist", target)
			return mounted, nil
		}
	}
	// No mount exists also means not published
	csmlog.WithContext(ctx).Debugf("target '%s' does not exist", target)
	return false, nil
}
