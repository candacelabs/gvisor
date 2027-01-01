// Copyright 2027 The gVisor Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package csf exposes predeclared Hive files on a private mount.
package csf

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/context"
	gverrors "gvisor.dev/gvisor/pkg/errors"
	"gvisor.dev/gvisor/pkg/errors/linuxerr"
	"gvisor.dev/gvisor/pkg/sentry/fsimpl/kernfs"
	"gvisor.dev/gvisor/pkg/sentry/kernel/auth"
	"gvisor.dev/gvisor/pkg/sentry/vfs"
	"gvisor.dev/gvisor/pkg/sync"
	"gvisor.dev/gvisor/pkg/usermem"
)

// Name is the csf filesystem name.
const Name = "csf"

const magic = 0x43534631 // "CSF1"

// Each I/O submits one backend request. Larger I/O returns a short count.
const maxTransferSize = 64 * 1024

// Files provides the contents and logical sizes of the predeclared files.
// Names are paths relative to the mount root. Calls may be concurrent and must
// not reenter the mount. ReadAt returns the requested range clipped to EOF.
// At or past EOF, it returns an empty slice with no error. WriteAt writes all
// of data on success.
// Errors can wrap a linuxerr; other backend errors are reported as EIO.
type Files interface {
	ReadAt(name string, offset int64, length int32) ([]byte, error)
	WriteAt(name string, offset int64, data []byte) error
	Size(name string) (int64, error)
	Truncate(name string, size int64) error
}

// filesystemType identifies the mount without registering it with VFS.
type filesystemType struct{}

func (filesystemType) Name() string { return Name }

func (filesystemType) GetFilesystem(context.Context, *vfs.VirtualFilesystem, *auth.Credentials, string, vfs.GetFilesystemOptions) (*vfs.Filesystem, *vfs.Dentry, error) {
	return nil, nil, linuxerr.ENODEV
}

func (filesystemType) Release(context.Context) {}

type filesystem struct {
	kernfs.Filesystem
	devMinor uint32
}

func (fs *filesystem) Release(ctx context.Context) {
	fs.Filesystem.Release(ctx)
	fs.VFSFilesystem().VirtualFilesystem().PutAnonBlockDevMinor(fs.devMinor)
}

func (*filesystem) MountOptions() string { return "" }

func (fs *filesystem) StatFSAt(ctx context.Context, rp *vfs.ResolvingPath) (linux.Statfs, error) {
	d, err := fs.GetDentryAt(ctx, rp, vfs.GetDentryOptions{})
	if err != nil {
		return linux.Statfs{}, err
	}
	d.DecRef(ctx)
	return vfs.GenericStatFS(magic), nil
}

// NewMount creates a disconnected csf mount owned by creds. The backend must
// already contain the paths in modes, whose values are "regular", "executable",
// or "symlink". The caller owns the returned mount reference.
func NewMount(ctx context.Context, vfsObj *vfs.VirtualFilesystem, creds *auth.Credentials, modes map[string]string, files Files, noExec bool) (*vfs.Mount, error) {
	if len(modes) != 0 && files == nil {
		return nil, linuxerr.EINVAL
	}
	devMinor, err := vfsObj.GetAnonBlockDevMinor()
	if err != nil {
		return nil, err
	}
	fs := &filesystem{devMinor: devMinor}
	vfsfs := fs.VFSFilesystem()
	vfsfs.Init(vfsObj, filesystemType{}, fs)
	defer vfsfs.DecRef(ctx)

	newDir := func() *kernfs.StaticDirectory {
		return kernfs.NewStaticDir(ctx, creds, linux.UNNAMED_MAJOR, devMinor, fs.NextIno(), 0700, nil, kernfs.GenericDirectoryFDOptions{})
	}
	root := newDir()
	var d kernfs.Dentry
	d.InitRoot(&fs.Filesystem, root)
	defer d.DecRef(ctx)

	dirs := make(map[string]*kernfs.StaticDirectory)
	for name, mode := range modes {
		parts := splitRelativePath(name)
		if parts == nil {
			return nil, fmt.Errorf("invalid csf file path %q: %w", name, linuxerr.EINVAL)
		}
		parent := root
		prefixLen := 0
		for _, part := range parts[:len(parts)-1] {
			prefixLen += len(part)
			prefix := name[:prefixLen]
			prefixLen++ // Slash.
			dir := dirs[prefix]
			if dir == nil {
				if _, exists := modes[prefix]; exists {
					return nil, fmt.Errorf("csf path %q used as a file and directory: %w", prefix, linuxerr.EINVAL)
				}
				dir = newDir()
				parent.IncLinks(parent.Populate(map[string]kernfs.Inode{part: dir}))
				dirs[prefix] = dir
			}
			parent = dir
		}

		var inode kernfs.Inode
		switch mode {
		case "regular", "executable":
			perm := linux.FileMode(0600)
			if mode == "executable" {
				perm = 0700
			}
			file := &fileInode{name: name, files: files}
			file.InodeAttrs.Init(ctx, creds, linux.UNNAMED_MAJOR, devMinor, fs.NextIno(), linux.ModeRegular|perm)
			inode = file
		case "symlink":
			data, err := files.ReadAt(name, 0, linux.PATH_MAX)
			if err != nil {
				return nil, fmt.Errorf("read csf symlink %q: %w", name, backendError(err))
			}
			if len(data) >= linux.PATH_MAX {
				return nil, fmt.Errorf("csf symlink %q target is too long: %w", name, linuxerr.ENAMETOOLONG)
			}
			target := string(data)
			if splitRelativePath(target) == nil {
				return nil, fmt.Errorf("invalid csf symlink target for %q: %w", name, linuxerr.EINVAL)
			}
			inode = kernfs.NewStaticSymlink(ctx, creds, linux.UNNAMED_MAJOR, devMinor, fs.NextIno(), target)
		default:
			return nil, fmt.Errorf("invalid csf mode %q for %q: %w", mode, name, linuxerr.EINVAL)
		}
		parent.Populate(map[string]kernfs.Inode{parts[len(parts)-1]: inode})
	}
	return vfsObj.NewDisconnectedMount(vfsfs, d.VFSDentry(), &vfs.MountOptions{
		Flags:             vfs.MountFlags{NoDev: true, NoSUID: true, NoExec: noExec},
		Locked:            true,
		LockSecurityFlags: true,
	}), nil
}

func splitRelativePath(name string) []string {
	if len(name) >= linux.PATH_MAX || strings.IndexByte(name, 0) >= 0 {
		return nil
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || len(part) > linux.NAME_MAX {
			return nil
		}
	}
	return parts
}

func checkOpenFlags(flags uint32) error {
	const allowed = linux.O_ACCMODE | linux.O_CREAT | linux.O_TRUNC | linux.O_NOCTTY | linux.O_NOFOLLOW | linux.O_DIRECTORY | linux.O_LARGEFILE
	if flags&^allowed != 0 {
		return linuxerr.EOPNOTSUPP
	}
	if flags&linux.O_ACCMODE == linux.O_ACCMODE {
		return linuxerr.EINVAL
	}
	return nil
}

type fileInode struct {
	kernfs.InodeAttrs
	kernfs.InodeNoStatFS
	kernfs.InodeNoopRefCount
	kernfs.InodeNotAnonymous
	kernfs.InodeNotDirectory
	kernfs.InodeNotSymlink
	kernfs.InodeWatches
	kernfs.InodeFSOwned

	name  string
	files Files
	// timeMu serializes updates to the inode's modification and change times.
	timeMu sync.Mutex
}

func (i *fileInode) finishWrite(ctx context.Context, err error) error {
	if err != nil {
		return backendError(err)
	}
	i.timeMu.Lock()
	i.TouchCMtime(ctx)
	i.timeMu.Unlock()
	return nil
}

func (i *fileInode) Open(ctx context.Context, rp *vfs.ResolvingPath, d *kernfs.Dentry, opts vfs.OpenOptions) (*vfs.FileDescription, error) {
	if err := checkOpenFlags(opts.Flags); err != nil {
		return nil, err
	}
	// Kernfs checks truncation permissions and holds a mount write reference.
	if opts.Flags&linux.O_TRUNC != 0 {
		if err := i.finishWrite(ctx, i.files.Truncate(i.name, 0)); err != nil {
			return nil, err
		}
	}
	fd := &fileDescription{inode: i}
	if err := fd.vfsfd.Init(fd, opts.Flags, rp.Credentials(), rp.Mount(), d.VFSDentry(), &vfs.FileDescriptionOptions{UseDentryMetadata: true}); err != nil {
		return nil, err
	}
	return &fd.vfsfd, nil
}

func (i *fileInode) size() (int64, error) {
	size, err := i.files.Size(i.name)
	if err != nil {
		return 0, backendError(err)
	}
	if size < 0 {
		return 0, linuxerr.EIO
	}
	return size, nil
}

func (i *fileInode) Stat(ctx context.Context, fs *vfs.Filesystem, opts vfs.StatOptions) (linux.Statx, error) {
	stat, err := i.InodeAttrs.Stat(ctx, fs, opts)
	if err != nil || opts.Mask&linux.STATX_SIZE == 0 {
		return stat, err
	}
	size, err := i.size()
	if err != nil {
		return linux.Statx{}, err
	}
	stat.Size = uint64(size)
	stat.Mask |= linux.STATX_SIZE
	return stat, nil
}

func (i *fileInode) SetStat(ctx context.Context, _ *vfs.Filesystem, creds *auth.Credentials, opts vfs.SetStatOptions) error {
	if opts.Stat.Mask != linux.STATX_SIZE {
		return linuxerr.EPERM
	}
	size := int64(opts.Stat.Size)
	if size < 0 {
		return linuxerr.EINVAL
	}
	if err := vfs.CheckSetStat(ctx, creds, &opts, i.Mode(), nil, i.UID(), i.GID()); err != nil {
		return err
	}
	return i.finishWrite(ctx, i.files.Truncate(i.name, size))
}

type fileDescription struct {
	vfs.FileDescriptionDefaultImpl
	vfs.DentryMetadataFileDescriptionImpl
	vfs.NoLockFD

	vfsfd vfs.FileDescription
	inode *fileInode

	mu sync.Mutex
	// +checklocks:mu
	off int64
}

func (*fileDescription) Release(context.Context) {}

func (fd *fileDescription) PRead(ctx context.Context, dst usermem.IOSequence, offset int64, opts vfs.ReadOptions) (int64, error) {
	if offset < 0 {
		return 0, linuxerr.EINVAL
	}
	if opts.Flags != 0 {
		return 0, linuxerr.EOPNOTSUPP
	}
	if dst.NumBytes() == 0 {
		return 0, nil
	}
	length := min(dst.NumBytes(), maxTransferSize, math.MaxInt64-offset)
	if length == 0 {
		return 0, io.EOF
	}
	data, err := fd.inode.files.ReadAt(fd.inode.name, offset, int32(length))
	if err != nil {
		return 0, backendError(err)
	}
	if len(data) == 0 {
		return 0, io.EOF
	}
	if len(data) > int(length) {
		return 0, linuxerr.EIO
	}
	n, err := dst.CopyOut(ctx, data)
	return int64(n), err
}

func (fd *fileDescription) Read(ctx context.Context, dst usermem.IOSequence, opts vfs.ReadOptions) (int64, error) {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	n, err := fd.PRead(ctx, dst, fd.off, opts)
	fd.off += n
	return n, err
}

func (fd *fileDescription) PWrite(ctx context.Context, src usermem.IOSequence, offset int64, opts vfs.WriteOptions) (int64, error) {
	if offset < 0 {
		return 0, linuxerr.EINVAL
	}
	// F_SETFL can set O_APPEND after open. The backend has no atomic append.
	if opts.Flags != 0 || fd.vfsfd.StatusFlags()&linux.O_APPEND != 0 {
		return 0, linuxerr.EOPNOTSUPP
	}
	length := min(src.NumBytes(), maxTransferSize)
	if length == 0 {
		return 0, nil
	}
	if length > math.MaxInt64-offset {
		return 0, linuxerr.EFBIG
	}
	length, err := vfs.CheckLimit(ctx, offset, length)
	if err != nil {
		return 0, err
	}
	data := make([]byte, length)
	n, copyErr := src.CopyIn(ctx, data)
	if n == 0 {
		return 0, copyErr
	}
	if err := fd.inode.finishWrite(ctx, fd.inode.files.WriteAt(fd.inode.name, offset, data[:n])); err != nil {
		return 0, err
	}
	return int64(n), copyErr
}

func (fd *fileDescription) Write(ctx context.Context, src usermem.IOSequence, opts vfs.WriteOptions) (int64, error) {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	n, err := fd.PWrite(ctx, src, fd.off, opts)
	fd.off += n
	return n, err
}

func (fd *fileDescription) Seek(_ context.Context, offset int64, whence int32) (int64, error) {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	var base int64
	switch whence {
	case linux.SEEK_SET:
	case linux.SEEK_CUR:
		base = fd.off
	case linux.SEEK_END:
		size, err := fd.inode.size()
		if err != nil {
			return 0, err
		}
		base = size
	default:
		return 0, linuxerr.EINVAL
	}
	if offset < -base || offset > math.MaxInt64-base {
		return 0, linuxerr.EINVAL
	}
	fd.off = base + offset
	return fd.off, nil
}

func backendError(err error) error {
	if err == nil {
		return nil
	}
	var errno *gverrors.Error
	if errors.As(err, &errno) && errno != nil {
		return errno
	}
	return linuxerr.EIO
}
