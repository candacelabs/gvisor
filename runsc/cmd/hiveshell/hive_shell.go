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

// The runsc-hive-shell sidecar runs the trusted demo's embedded kernel.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/subcommands"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/abi/linux"
	gcontext "gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/cpuid"
	"gvisor.dev/gvisor/pkg/hive"
	"gvisor.dev/gvisor/pkg/log"
	"gvisor.dev/gvisor/pkg/sentry/seccheck"
	pb "gvisor.dev/gvisor/pkg/sentry/seccheck/points/points_go_proto"
	"gvisor.dev/gvisor/runsc/boot"
	"gvisor.dev/gvisor/runsc/boot/sentryapi"
	"gvisor.dev/gvisor/runsc/cli"
	"gvisor.dev/gvisor/runsc/cmd/sentry/forwardcmd"
	"gvisor.dev/gvisor/runsc/cmd/util"
	"gvisor.dev/gvisor/runsc/config"
	"gvisor.dev/gvisor/runsc/flag"
	"gvisor.dev/gvisor/runsc/gvisorbinaries"
)

func main() {
	cli.Run(&gvisorbinaries.HiveShell, map[util.SubCommand]string{new(HiveShell): "internal use only"}, nil)
}

// HiveShell runs the demo's nested Sentry under stock gVisor.
type HiveShell struct{ forwardcmd.HiveShell }

// Execute implements subcommands.Command.Execute.
func (h *HiveShell) Execute(ctx context.Context, f *flag.FlagSet, args ...any) subcommands.ExitStatus {
	if !h.UnsafeNoInnerSeccomp || f.NArg() != 0 {
		f.Usage()
		return subcommands.ExitUsageError
	}
	// Stock Docker installations need not enable --gvisor-marker-file.
	if info, err := os.Stat("/proc/gvisor/checkpoint"); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return util.Errorf("hive-shell requires a stock gVisor devcontainer")
	}
	const warning = "SECURITY: trusted Hive demo; inner seccomp disabled. Isolation relies on outer gVisor."
	log.Warningf(warning)
	fmt.Fprintln(os.Stderr, warning)
	cpuid.Initialize()
	conf := args[0].(*config.Config)
	conf.DisableSeccomp = true
	status, err := runHiveShell(ctx, conf)
	if err != nil {
		return util.Errorf("Hive shell: %v", err)
	}
	*args[1].(*unix.WaitStatus) = unix.WaitStatus(status)
	return subcommands.ExitSuccess
}

// Keep prompt boundaries and process events in one queue. A fast pipeline
// can finish while the supervisor is still writing its first exec event.
type shellEvent struct {
	at     time.Time
	pid    int32
	parent int32
	binary string
	exit   linux.WaitStatus
	line   string
}

type shellSink struct {
	seccheck.SinkDefaults
	events  chan shellEvent
	dropped atomic.Uint64
}

func (*shellSink) Name() string { return "hive-shell" }

func (s *shellSink) record(e shellEvent) {
	// ExitNotifyParent holds the task-set lock. Never wait for SQL here.
	select {
	case s.events <- e:
	default:
		s.dropped.Add(1)
	}
}

// Clone preserves the command number for descendants of background jobs.
func (s *shellSink) Clone(_ gcontext.Context, _ seccheck.FieldSet, info *pb.CloneInfo) error {
	if info.CreatedThreadGroupId != info.ContextData.ThreadGroupId {
		s.record(shellEvent{pid: info.CreatedThreadGroupId, parent: info.ContextData.ThreadGroupId})
	}
	return nil
}

// Record executable paths without arguments or environment.
func (s *shellSink) Execve(_ gcontext.Context, _ seccheck.FieldSet, info *pb.ExecveInfo) error {
	s.record(shellEvent{at: time.Now(), pid: info.ContextData.ThreadGroupId, binary: strings.ToValidUTF8(info.BinaryPath, "�")})
	return nil
}

func (s *shellSink) ExitNotifyParent(_ gcontext.Context, _ seccheck.FieldSet, info *pb.ExitNotifyParentInfo) error {
	s.record(shellEvent{at: time.Now(), pid: info.ContextData.ThreadGroupId, exit: linux.WaitStatus(info.ExitStatus)})
	return nil
}

func shellDB(ctx context.Context, db, user, key string) (*pgxpool.Pool, error) {
	password, err := os.ReadFile("/workspace/" + key)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig("host=/workspace/socket sslmode=disable dbname=" + db + " user=" + user)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Password = strings.TrimSpace(string(password))
	return pgxpool.NewWithConfig(ctx, cfg)
}

func runHiveShell(ctx context.Context, conf *config.Config) (linux.WaitStatus, error) {
	url := os.Getenv("HIVE_DASHBOARD")
	if url == "" {
		return 0, errors.New("use the interactive launcher in demo/README.md")
	}
	db, err := shellDB(ctx, "csf", "csf", "csf")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	metrics, err := shellDB(ctx, "csf_metrics", "csf_metrics_writer", "writer")
	if err != nil {
		return 0, err
	}
	defer metrics.Close()
	q := hive.New(db)
	const ref = "refs/heads/main"
	head := hive.HeadParams{Repository: "demo", RefName: ref}
	parent, err := q.Head(ctx, head)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	names := []string{"hello.c", "copy.c", "work.tar"}
	lifetime, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	w, err := q.NewWorker(lifetime, hive.OpenWorkerParams{
		Repository: "demo", BaseCommit: parent, FileNames: names, MaxFileSize: 16 << 20,
	})
	if err != nil {
		return 0, err
	}
	defer func() {
		if err := w.Close(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Closing Hive worker: %v\n", err)
		}
	}()
	if parent == "" {
		for _, name := range names[:2] {
			data, err := os.ReadFile("/workspace/" + name)
			if err != nil {
				return 0, err
			}
			if err := w.WriteAt(name, 0, data); err != nil {
				return 0, err
			}
		}
	}
	const workDir = "/src"
	spec := &specs.Spec{
		Hostname: "hive-fork",
		Root:     &specs.Root{Path: "/base", Readonly: true},
		Process: &specs.Process{
			Terminal: true, Cwd: workDir,
			Args: []string{"/bin/bash", "--noprofile", "--rcfile", "/etc/bashrc", "-i"},
			Env: []string{"PATH=/usr/bin:/bin", "HOME=/run", "TMPDIR=/run", "LANG=C.UTF-8",
				"TERM=" + os.Getenv("TERM"), "HIVE_DASHBOARD=" + url},
		},
		Mounts: []specs.Mount{
			{Type: "bind", Source: "/usr", Destination: "/usr", Options: []string{"rbind", "ro", "nosuid", "nodev"}},
			{Type: "tmpfs", Destination: "/run"},
			{Type: "tmpfs", Destination: workDir},
		},
	}

	recv, out, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer recv.Close()
	defer out.Close()
	in, send, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer in.Close()
	defer send.Close()
	var pass []sentryapi.FDMapping
	for i, file := range []*os.File{in, out} {
		fd, err := unix.Dup(int(file.Fd()))
		if err != nil {
			for _, mapping := range pass {
				unix.Close(mapping.Host)
			}
			return 0, err
		}
		pass = append(pass, sentryapi.FDMapping{Guest: 8 + i, Host: fd})
	}
	sink := &shellSink{events: make(chan shellEvent, 128)}
	fields := seccheck.FieldSet{Context: seccheck.MakeFieldMask(seccheck.FieldCtxtThreadGroupID)}
	seccheck.Global.AppendSink(sink, []seccheck.PointReq{
		{Pt: seccheck.PointClone, Fields: fields},
		{Pt: seccheck.PointExecve, Fields: fields},
		{Pt: seccheck.PointExitNotifyParent, Fields: fields},
	})
	l, bootID, cleanup, err := boot.StartHiveShell(conf, spec, w, pass)
	if err != nil {
		return 0, err
	}
	in.Close()
	out.Close()
	defer func() {
		cancel() // Interrupt worker I/O before waiting for tasks to exit.
		cleanup()
	}()
	fmt.Printf("  Hive kernel   %s\n", bootID)

	go func() {
		// Keep shell requests reliable even when the trace queue is full.
		scan := bufio.NewScanner(recv)
		for {
			ok := scan.Scan()
			select {
			case sink.events <- shellEvent{line: scan.Text()}:
			case <-lifetime.Done():
				return
			}
			if !ok {
				return
			}
		}
	}()
	var command int64
	byPID := make(map[int32]int64)
	running := make(map[int32]bool)
	defer func() {
		if len(running) > 0 {
			// Exit notifications can be lost on shutdown or queue overflow.
			if _, err := metrics.Exec(lifetime, "UPDATE metrics.exec SET result='Session ended; exit unobserved' WHERE boot=$1 AND finished IS NULL", bootID); err != nil {
				fmt.Fprintf(os.Stderr, "Finishing Hive trace: %v\n", err)
			}
		}
	}()
	type counters struct {
		reads, writes, misses, hits, dirtied int64
		ms                                   float64
	}
	sample := func() (counters, error) {
		var s counters
		err := db.QueryRow(lifetime, "SELECT * FROM shell_io").Scan(&s.reads, &s.writes, &s.misses, &s.hits, &s.dirtied, &s.ms)
		return s, err
	}
	var before counters
	for {
		var e shellEvent
		select {
		case <-lifetime.Done():
			return 0, lifetime.Err()
		case e = <-sink.events:
		}
		if e.parent != 0 {
			byPID[e.pid] = byPID[e.parent]
			continue
		}
		if e.pid != 0 {
			if running[e.pid] {
				result := e.exit.String()
				if e.binary != "" {
					result = "Replaced by exec"
				}
				if _, err := metrics.Exec(lifetime, "UPDATE metrics.exec SET finished=$1, result=$2 WHERE boot=$3 AND pid=$4 AND finished IS NULL", e.at, result, bootID, e.pid); err != nil {
					return 0, err
				}
				delete(running, e.pid)
			}
			if e.binary == "" {
				delete(byPID, e.pid)
			} else if n := byPID[e.pid]; n != 0 {
				if _, err := metrics.Exec(lifetime, "INSERT INTO metrics.exec (time,boot,command,pid,executable) VALUES ($1,$2,$3,$4,$5)", e.at, bootID, n, e.pid, e.binary); err != nil {
					return 0, err
				}
				running[e.pid] = true
			}
			continue
		}
		if lost := sink.dropped.Swap(0); lost != 0 {
			fmt.Fprintf(os.Stderr, "Incomplete process trace: %d events dropped\n", lost)
		}
		var reply string
		switch e.line {
		case "start":
			command++
			before, err = sample()
			if err != nil {
				return 0, err
			}
			byPID[1] = command // The interactive Bash process.
		case "save":
			revision, err := l.CommitHive(lifetime, ref, parent)
			if err != nil {
				return 0, err
			}
			if _, err := fmt.Fprintln(send, revision); err != nil {
				return 0, err
			}
			return l.WaitExit(), nil
		case "":
			return 0, errors.New("shell exited without saving " + workDir)
		default:
			var code uint8
			var us int64
			if _, err := fmt.Sscan(e.line, &code, &us); err != nil {
				return 0, err
			}
			after, err := sample()
			if err != nil {
				return 0, err
			}
			reads, writes := after.reads-before.reads, after.writes-before.writes
			ms := after.ms - before.ms
			_, err = metrics.Exec(lifetime, "INSERT INTO metrics.shell VALUES (DEFAULT,$1,$2,$3,$4,$5,$6,$7,$8,$9,$10)",
				bootID, command, int(code), us, reads, writes, after.misses-before.misses, after.hits-before.hits, after.dirtied-before.dirtied, ms)
			if err != nil {
				return 0, err
			}
			reply = fmt.Sprintf("#%d  csf · %d reads  %d writes  %.3f ms SQL", command, reads, writes, ms)
			delete(byPID, 1)
		}
		if _, err := fmt.Fprintln(send, reply); err != nil {
			return 0, err
		}
	}
}
