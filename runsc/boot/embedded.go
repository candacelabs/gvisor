// Copyright 2018 The gVisor Authors.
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
	"fmt"
	"os"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/cleanup"
	"gvisor.dev/gvisor/pkg/lisafs"
	"gvisor.dev/gvisor/pkg/log"
	"gvisor.dev/gvisor/pkg/unet"
	"gvisor.dev/gvisor/runsc/boot/sentryapi"
	"gvisor.dev/gvisor/runsc/config"
	fsgofer "gvisor.dev/gvisor/runsc/gofer/fs"
	"gvisor.dev/gvisor/runsc/specutils"
)

// StartHiveShell starts a trusted, nested shell with no control server.
// It returns the loader, the guest boot ID and a cleanup function.
func StartHiveShell(conf *config.Config, spec *specs.Spec, worker HiveWorker, pass []sentryapi.FDMapping) (*Loader, string, func(), error) {
	if !conf.DisableSeccomp || conf.DirectFS || conf.Network != config.NetworkNone || conf.Platform != "ptrace" {
		return nil, "", nil, fmt.Errorf("Hive shell requires nested ptrace, no networking, no directfs and explicit opt-in to disabling inner seccomp")
	}
	if err := fsgofer.OpenProcSelfFD("/proc/self/fd"); err != nil {
		return nil, "", nil, err
	}
	l, stop, err := newEmbeddedLoader("hive", conf, spec, -1, func(args *Args) {
		args.PassFDs = pass
	})
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() {
		l.Destroy()
		stop()
	}
	if err := l.PrepareHive(worker, "/hive"); err != nil {
		cleanup()
		return nil, "", nil, err
	}
	if err := l.run(); err != nil {
		cleanup()
		return nil, "", nil, err
	}
	return l, l.k.BootID(), func() {
		// An error in the supervisor can leave the shell waiting for a reply.
		l.k.Kill(linux.WaitStatusTerminationSignal(linux.SIGKILL))
		l.k.WaitExited()
		cleanup()
	}, nil
}

// startGofer serves root in this process. It returns the sandbox end of
// the connection and a function that stops the gofer.
func startGofer(root string, conf *config.Config) (int, func(), error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, nil, err
	}
	sandboxEnd, goferEnd := fds[0], fds[1]
	socket, err := unet.NewSocket(goferEnd)
	if err != nil {
		unix.Close(sandboxEnd)
		unix.Close(goferEnd)
		return 0, nil, fmt.Errorf("error creating server on FD %d: %w", goferEnd, err)
	}
	server := lisafs.NewServer()
	connImpl := fsgofer.NewConnectionImpl(&fsgofer.Config{
		HostUDS:            conf.GetHostUDS(),
		HostFifo:           conf.HostFifo,
		DonateMountPointFD: conf.DirectFS,
	})
	c, err := server.CreateConnection(socket, root, fsgofer.ConnectionOpts(true), connImpl)
	if err != nil {
		unix.Close(sandboxEnd)
		socket.Close()
		server.Destroy()
		return 0, nil, err
	}
	server.StartConnection(c)
	cleanup := func() {
		// The gofer closes the socket once the sandbox releases its end.
		if err := socket.Close(); err != nil && err != unix.EBADF {
			log.Warningf("Error closing gofer socket: %v", err)
		}
		server.Wait()
		server.Destroy()
	}
	return sandboxEnd, cleanup, nil
}

// newEmbeddedLoader shares a process with its gofers and requires an
// enclosing sandbox for isolation. It does not start a control server.
func newEmbeddedLoader(id string, conf *config.Config, spec *specs.Spec, procSelfFD int, setArgs func(*Args)) (*Loader, func(), error) {
	// The controller requires a socket, but this loader never serves RPCs.
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("creating control socket: %w", err)
	}
	var cu, errCu cleanup.Cleanup
	defer cu.Clean()
	defer errCu.Clean()
	errCu.Add(func() { unix.Close(fd) })
	args := Args{
		ID:               id,
		Spec:             spec,
		Conf:             conf,
		ControllerFD:     fd,
		DevGoferFD:       -1,
		PodInitConfigFD:  -1,
		ExecFD:           -1,
		ProcSelfFD:       procSelfFD,
		RootfsUpperTarFD: -1,
		CPUDMALatencyFD:  -1,
	}
	roots := []string{spec.Root.Path}
	for _, m := range spec.Mounts {
		if specutils.HasMountConfig(m) {
			roots = append(roots, m.Source)
		}
	}
	for _, root := range roots {
		sandEnd, stopGofer, err := startGofer(root, conf)
		if err != nil {
			return nil, nil, fmt.Errorf("starting gofer for %q: %w", root, err)
		}
		cu.Add(stopGofer)
		errCu.Add(func() { unix.Close(sandEnd) })
		args.GoferFDs = append(args.GoferFDs, sandEnd)
		args.GoferMountConfs = append(args.GoferMountConfs, specutils.GoferMountConf{Lower: specutils.Lisafs, Upper: specutils.NoOverlay})
	}
	// Loader takes ownership of stdio.
	for _, file := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		dup, err := unix.Dup(int(file.Fd()))
		if err != nil {
			return nil, nil, fmt.Errorf("duplicating %s: %w", file.Name(), err)
		}
		errCu.Add(func() { unix.Close(dup) })
		args.StdioFDs = append(args.StdioFDs, dup)
	}
	setArgs(&args)
	errCu.Release()
	l, err := New(args)
	if err != nil {
		return nil, nil, fmt.Errorf("boot.New: %w", err)
	}
	return l, cu.Release(), nil
}
