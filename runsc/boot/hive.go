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
	"fmt"
	"path"

	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/fspath"
	"gvisor.dev/gvisor/pkg/hostarch"
	"gvisor.dev/gvisor/pkg/sentry/fsimpl/csf"
	"gvisor.dev/gvisor/pkg/sentry/kernel"
	"gvisor.dev/gvisor/pkg/sentry/mm/hivemem"
	"gvisor.dev/gvisor/pkg/sentry/vfs"
)

// HiveWorker is the supervisor's binding to one PostgreSQL worker. Its file
// and memory methods may run concurrently and must not reenter the kernel.
type HiveWorker interface {
	csf.Files
	FileModes() (map[string]string, error)
	MemoryRange() (start, end uint64, restore bool)
	ReadMemory(addr uint64) ([]byte, error)
	WriteMemory(stdcontext.Context, uint64, []byte) error
	Publish(ctx stdcontext.Context, ref, parent string) (string, error)
}

type hiveState struct {
	worker    HiveWorker
	workspace string
}

// PrepareHive binds the root init task to worker before Run. workspace must
// name an existing directory. The supervisor owns worker until Destroy.
func (l *Loader) PrepareHive(worker HiveWorker, workspace string) error {
	if worker == nil || !path.IsAbs(workspace) || path.Clean(workspace) != workspace || workspace == "/" {
		return fmt.Errorf("invalid Hive worker or workspace %q", workspace)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != created || l.noRootContainer.enabled || l.hive != nil {
		return fmt.Errorf("cannot prepare Hive outside a fresh root container")
	}
	l.hive = &hiveState{worker: worker, workspace: workspace}
	return nil
}

// install runs after exec loads the init task, before its first instruction.
func (h *hiveState) install(t *kernel.Task) error {
	ctx := t.AsyncContext()
	vfsObj := t.Kernel().VFS()
	creds := t.Credentials()
	w := h.worker
	modes, err := w.FileModes()
	if err != nil {
		return err
	}
	mnt, err := csf.NewMount(ctx, vfsObj, creds, modes, w)
	if err != nil {
		return err
	}
	defer mnt.DecRef(ctx)
	if start, end, restore := w.MemoryRange(); restore && start != end {
		m := getMM(t)
		if m == nil {
			return fmt.Errorf("root init task has no address space")
		}
		defer m.DecUsers(ctx)
		if err := hivemem.Map(ctx, m, hostarch.Addr(start), end-start, func(_ context.Context, addr uint64) ([]byte, error) {
			return w.ReadMemory(addr)
		}); err != nil {
			return err
		}
	}
	root := t.FSContext().RootDirectory()
	defer root.DecRef(ctx)
	return vfsObj.ConnectMountAt(ctx, creds, mnt, &vfs.PathOperation{
		Root:         root,
		Start:        root,
		Path:         fspath.Parse(h.workspace + "/"),
		ResolveFlags: linux.RESOLVE_NO_SYMLINKS,
	})
}

// CommitHive publishes one revision of the root init task's selected memory
// and files. The caller must serialize it with Run, Destroy and external
// changes to the task. All tasks stay paused until PostgreSQL takes the snapshot.
func (l *Loader) CommitHive(ctx stdcontext.Context, ref, parent string) (string, error) {
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	l.mu.Lock()
	h, running := l.hive, l.state == started
	l.mu.Unlock()
	if h == nil || !running {
		return "", fmt.Errorf("no running Hive worker")
	}
	l.k.Pause()
	defer l.k.Unpause()
	t := l.k.RootPIDNamespace().TaskWithID(1)
	if t == nil {
		return "", fmt.Errorf("no root init task")
	}
	w := h.worker
	if start, end, _ := w.MemoryRange(); start != end {
		m := getMM(t)
		if m == nil {
			return "", fmt.Errorf("root init task has no address space")
		}
		defer m.DecUsers(t.AsyncContext())
		if err := hivemem.Capture(t.AsyncContext(), m, hostarch.Addr(start), end-start, func(addr uint64, page []byte) error {
			return w.WriteMemory(ctx, addr, page)
		}); err != nil {
			return "", err
		}
	}
	return w.Publish(ctx, ref, parent)
}
