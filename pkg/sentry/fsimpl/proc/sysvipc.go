// Copyright 2026 The gVisor Authors.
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

package proc

import (
	"bytes"

	"gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/errors/linuxerr"
	"gvisor.dev/gvisor/pkg/sentry/fsimpl/kernfs"
	"gvisor.dev/gvisor/pkg/sentry/kernel"
	"gvisor.dev/gvisor/pkg/sentry/kernel/auth"
)

const (
	sysvipcShm = "shm"
	sysvipcMsg = "msg"
	sysvipcSem = "sem"
)

func (fs *filesystem) newSysVIPCDir(ctx context.Context, creds *auth.Credentials) kernfs.Inode {
	children := make(map[string]kernfs.Inode)
	for _, name := range [...]string{sysvipcShm, sysvipcMsg, sysvipcSem} {
		children[name] = fs.newInode(ctx, creds, 0444, &sysvipcData{name: name})
	}
	return fs.newStaticDir(ctx, creds, children)
}

// sysvipcData resolves IPC objects against the reading task's IPC namespace,
// not the proc mount's PID namespace or the host.
//
// +stateify savable
type sysvipcData struct {
	kernfs.DynamicBytesFile
	name string
}

func (d *sysvipcData) Generate(ctx context.Context, buf *bytes.Buffer) error {
	task := kernel.TaskFromContext(ctx)
	if task == nil {
		return linuxerr.ESRCH
	}
	ns := task.GetIPCNamespace()
	if ns == nil {
		return linuxerr.ESRCH
	}
	defer ns.DecRef(ctx)

	switch d.name {
	case sysvipcShm:
		ns.ShmRegistry().WriteProcTable(ctx, buf)
	case sysvipcMsg:
		ns.MsgqueueRegistry().WriteProcTable(ctx, buf)
	case sysvipcSem:
		ns.SemaphoreRegistry().WriteProcTable(ctx, buf)
	}
	return nil
}
