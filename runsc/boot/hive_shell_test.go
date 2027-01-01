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
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/abi/linux"
	gcontext "gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/gvisordetect"
	"gvisor.dev/gvisor/pkg/hive"
	"gvisor.dev/gvisor/pkg/log"
	"gvisor.dev/gvisor/pkg/sentry/seccheck"
	pb "gvisor.dev/gvisor/pkg/sentry/seccheck/points/points_go_proto"
	"gvisor.dev/gvisor/runsc/boot/sentryapi"
	"gvisor.dev/gvisor/runsc/config"
)

// Keep prompt boundaries and process events in one queue. A fast pipeline
// can finish while the supervisor is still writing its first exec event.
type shellEvent struct {
	at     time.Time
	pid    int32
	binary string
	exit   linux.WaitStatus
	line   string
}

type shellSink struct {
	seccheck.SinkDefaults
	events chan shellEvent
	done   <-chan struct{}
}

func (*shellSink) Name() string { return "hive-shell" }

func (s *shellSink) record(e shellEvent) {
	select {
	case s.events <- e:
	case <-s.done:
	}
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

// demo/shell runs just this spec in a private stock sandbox with a terminal on stdin.
var _ = ginkgo.It("runs the interactive Hive shell", func(ctx ginkgo.SpecContext) {
	url := os.Getenv("HIVE_DASHBOARD")
	if url == "" {
		ginkgo.Skip("use ./demo/run in a terminal")
	}
	gomega.Expect(gvisordetect.RunningInGVisor()).To(gomega.BeTrue())
	log.SetLevel(log.Warning)
	connect := func(db, user, key string) *pgxpool.Pool {
		password, err := os.ReadFile(key)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		cfg, err := pgxpool.ParseConfig("host=/socket sslmode=disable dbname=" + db + " user=" + user)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		cfg.ConnConfig.Password = strings.TrimSpace(string(password))
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.DeferCleanup(pool.Close)
		return pool
	}
	db := connect("csf", "csf", "/csf")
	metrics := connect("csf_metrics", "csf_metrics_writer", "/writer")
	q := hive.New(db)
	const ref = "refs/heads/main"
	parent, err := q.Head(ctx, hive.HeadParams{Repository: "demo", RefName: ref})
	if !errors.Is(err, pgx.ErrNoRows) {
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
	}
	names := []string{"hello.c", "copy.c", "work.tar"}
	lifetime, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	w, err := q.NewWorker(lifetime, hive.OpenWorkerParams{
		Repository: "demo", BaseCommit: parent, FileNames: names, MaxFileSize: 16 << 20,
	})
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer func() { gomega.Expect(w.Close(ctx)).To(gomega.Succeed()) }()
	if parent == "" {
		for _, name := range names[:2] {
			data, err := os.ReadFile("/" + name)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(w.WriteAt(name, 0, data)).To(gomega.Succeed())
		}
	}
	conf := testConfig()
	conf.Platform = "ptrace"
	conf.DirectFS = false
	conf.GVisorMarkerFile = true
	conf.SignalUnkillablePolicy = config.SignalUnkillableLinux
	spec := testSpec()
	spec.Root.Path = "/base"
	spec.Hostname = "hive-fork"
	spec.Process.Terminal = true
	spec.Process.Cwd = "/work"
	spec.Process.Args = []string{"/bin/bash", "--noprofile", "--rcfile", "/etc/bashrc", "-i"}
	spec.Process.Env = []string{"PATH=/usr/bin:/bin", "HOME=/run", "TMPDIR=/run", "LANG=C.UTF-8",
		"TERM=" + os.Getenv("TERM"), "HIVE_DASHBOARD=" + url}
	spec.Mounts = []specs.Mount{{Type: "tmpfs", Destination: "/run"}, {Type: "tmpfs", Destination: "/work"}}

	recv, out, err := os.Pipe()
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer recv.Close()
	in, send, err := os.Pipe()
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer send.Close()
	l, cleanup, err := createLoaderWithArgs(conf, spec, func(args *Args) {
		for i, file := range []*os.File{in, out} {
			fd, err := unix.Dup(int(file.Fd()))
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			args.PassFDs = append(args.PassFDs, sentryapi.FDMapping{Guest: 8 + i, Host: fd})
		}
	})
	in.Close()
	out.Close()
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer cleanup()
	defer l.Destroy()
	gomega.Expect(l.PrepareHive(w, "/hive")).To(gomega.Succeed())
	tracing, stop := context.WithCancel(lifetime)
	defer stop()
	sink := &shellSink{events: make(chan shellEvent, 128), done: tracing.Done()}
	fields := seccheck.FieldSet{Context: seccheck.MakeFieldMask(seccheck.FieldCtxtThreadGroupID)}
	seccheck.Global.AppendSink(sink, []seccheck.PointReq{
		{Pt: seccheck.PointExecve, Fields: fields},
		{Pt: seccheck.PointExitNotifyParent, Fields: fields},
	})
	// The loader forwards Ctrl-C to the foreground job. Ginkgo would also
	// interpret it as an instruction to cancel the entire suite.
	signal.Reset(os.Interrupt)
	go func() { <-l.ctrl.manager.startResultChan }()
	gomega.Expect(l.Run()).To(gomega.Succeed())

	go func() {
		scan := bufio.NewScanner(recv)
		for scan.Scan() {
			sink.record(shellEvent{line: scan.Text()})
		}
		sink.record(shellEvent{}) // EOF before save.
	}()
	boot := l.k.BootID()
	var command int64
	var active bool
	running := make(map[int32]bool)
	type counters struct {
		reads, writes, misses, hits, dirtied int64
		ms                                   float64
	}
	sample := func() (s counters) {
		err := db.QueryRow(ctx, "SELECT * FROM shell_io").Scan(&s.reads, &s.writes, &s.misses, &s.hits, &s.dirtied, &s.ms)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		return s
	}
	var before counters
	for {
		var e shellEvent
		select {
		case <-lifetime.Done():
			ginkgo.Fail(lifetime.Err().Error())
		case e = <-sink.events:
		}
		switch {
		case e.binary != "":
			if active {
				_, err := metrics.Exec(ctx, "INSERT INTO metrics.exec (time,boot,command,pid,executable) VALUES ($1,$2,$3,$4,$5)", e.at, boot, command, e.pid, e.binary)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				running[e.pid] = true
			}
			continue
		case e.pid != 0:
			if running[e.pid] {
				_, err := metrics.Exec(ctx, "UPDATE metrics.exec SET finished=$1, result=$2 WHERE boot=$3 AND pid=$4 AND finished IS NULL", e.at, e.exit.String(), boot, e.pid)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				delete(running, e.pid)
			}
			continue
		}
		var reply string
		switch e.line {
		case "start":
			command++
			before = sample()
			active = true
		case "save":
			stop() // No task may block on the event queue while CommitHive pauses the kernel.
			revision, err := l.CommitHive(ctx, ref, parent)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: "demo", RefName: ref})).To(gomega.Equal(revision))
			_, err = fmt.Fprintln(send, revision)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			status := l.WaitExit()
			gomega.Expect(status.Exited()).To(gomega.BeTrue())
			fmt.Printf("\nhive-exit %d\n", status.ExitStatus())
			return
		case "":
			ginkgo.Fail("shell exited without saving /work")
		default:
			var code uint8
			var us int64
			_, err := fmt.Sscan(e.line, &code, &us)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			after := sample()
			reads, writes := after.reads-before.reads, after.writes-before.writes
			ms := after.ms - before.ms
			_, err = metrics.Exec(ctx, "INSERT INTO metrics.shell VALUES (DEFAULT,$1,$2,$3,$4,$5,$6,$7,$8,$9,$10)",
				boot, command, int(code), us, reads, writes, after.misses-before.misses, after.hits-before.hits, after.dirtied-before.dirtied, ms)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			reply = fmt.Sprintf("#%d  csf · %d reads  %d writes  %.3f ms SQL", command, reads, writes, ms)
			active = false
		}
		_, err := fmt.Fprintln(send, reply)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
	}
})
