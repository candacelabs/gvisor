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

package boot

import (
	stdcontext "context"
	"errors"
	"fmt"
	"path"

	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/fspath"
	"gvisor.dev/gvisor/pkg/hostarch"
	"gvisor.dev/gvisor/pkg/sentry/fsimpl/csf"
	"gvisor.dev/gvisor/pkg/sentry/kernel/auth"
	"gvisor.dev/gvisor/pkg/sentry/mm"
	"gvisor.dev/gvisor/pkg/sentry/mm/hivemem"
	"gvisor.dev/gvisor/pkg/sentry/vfs"
)

var errHiveCheckpoint = errors.New("cannot checkpoint a Hive worker; use CommitHive for its selected memory and files")

// HiveWorker is the supervisor's binding to one PostgreSQL worker. Its file
// and memory methods may run concurrently and must not reenter the kernel.
// They must honor a worker deadline since Pause waits for in-flight I/O.
type HiveWorker interface {
	csf.Files
	FileModes() (map[string]string, error)
	MemoryRange() (start, end uint64, restore bool)
	ReadMemory(addr uint64) ([]byte, error)
	Publish(ctx stdcontext.Context, ref, parent string, capture func(read func(uint64) ([]byte, error), write func(uint64, []byte) error) error) (string, error)
}

type hiveState struct {
	worker    HiveWorker
	workspace string
}

// PrepareHive binds the root init task to worker before Run. workspace must
// name an existing directory. The supervisor owns worker until Destroy.
// Direct PostgreSQL access is supported only in trusted embedded Sentries
// under stock gVisor. The normal Sentry filters disallow new connections.
func (l *Loader) PrepareHive(worker HiveWorker, workspace string) error {
	if worker == nil || !path.IsAbs(workspace) || path.Clean(workspace) != workspace || workspace == "/" {
		return fmt.Errorf("invalid Hive worker or workspace %q", workspace)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != created || l.noRootContainer.enabled || l.fsRestore != nil || l.hive != nil {
		return fmt.Errorf("cannot prepare Hive outside a fresh root container")
	}
	l.hive = &hiveState{worker: worker, workspace: workspace}
	return nil
}

func (h *hiveState) mount(ctx context.Context, vfsObj *vfs.VirtualFilesystem, root vfs.VirtualDentry, creds *auth.Credentials) error {
	target, err := vfsObj.GetDentryAt(ctx, creds, &vfs.PathOperation{
		Root:         root,
		Start:        root,
		Path:         fspath.Parse(h.workspace + "/"),
		ResolveFlags: linux.RESOLVE_NO_SYMLINKS,
	}, &vfs.GetDentryOptions{})
	if err != nil {
		return err
	}
	defer target.DecRef(ctx)
	modes, err := h.worker.FileModes()
	if err != nil {
		return err
	}
	mnt, err := csf.NewMount(ctx, vfsObj, creds, modes, h.worker, target.Mount().Options().Flags.NoExec)
	if err != nil {
		return err
	}
	defer mnt.DecRef(ctx)
	return vfsObj.ConnectMountAt(ctx, creds, mnt, &vfs.PathOperation{Root: root, Start: target})
}

func (h *hiveState) initMemory(ctx context.Context, m *mm.MemoryManager) error {
	start, end, restore := h.worker.MemoryRange()
	if !restore || start == end {
		return nil
	}
	return hivemem.Map(ctx, m, hostarch.Addr(start), end-start, func(ctx context.Context, addr uint64) ([]byte, error) {
		if read, ok := ctx.Value(h).(func(uint64) ([]byte, error)); ok {
			return read(addr)
		}
		return h.worker.ReadMemory(addr)
	})
}

// CommitHive publishes one revision of the root init task's selected memory
// and files. The caller must serialize it with Run, Destroy and external
// changes to the task. Pause waits synchronously for in-flight task I/O.
// The worker deadline bounds task SQL. ctx governs capture and commit.
func (l *Loader) CommitHive(ctx stdcontext.Context, ref, parent string) (string, error) {
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	l.mu.Lock()
	h, running := l.hive, l.state == started
	l.mu.Unlock()
	if h == nil || !running {
		return "", fmt.Errorf("no running Hive worker")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	l.k.Pause()
	defer l.k.Unpause()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	t := l.k.RootPIDNamespace().TaskWithID(1)
	if t == nil {
		return "", fmt.Errorf("no root init task")
	}
	return h.worker.Publish(ctx, ref, parent, func(read func(uint64) ([]byte, error), write func(uint64, []byte) error) error {
		start, end, _ := h.worker.MemoryRange()
		if start == end {
			return nil
		}
		m := getMM(t)
		if m == nil {
			return fmt.Errorf("root init task has no address space")
		}
		taskCtx := t.AsyncContext()
		defer m.DecUsers(taskCtx)
		// A cold page must use the capture transaction, not acquire a
		// second connection while the first is held.
		return hivemem.Capture(context.WithValue(taskCtx, h, read), m, hostarch.Addr(start), end-start, write)
	})
}
