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

// Package forwardcmd forwards commands to another binary.
package forwardcmd

import (
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"gvisor.dev/gvisor/runsc/config"
	"gvisor.dev/gvisor/runsc/flag"
)

// HiveShell describes the trusted nested Hive demo.
type HiveShell struct {
	UnsafeNoInnerSeccomp bool
}

// Name implements subcommands.Command.Name.
func (*HiveShell) Name() string { return "hive-shell" }

// Synopsis implements subcommands.Command.Synopsis.
func (*HiveShell) Synopsis() string { return "start the Hive debug shell inside stock gVisor" }

// Usage implements subcommands.Command.Usage.
func (*HiveShell) Usage() string { return "hive-shell --unsafe-no-inner-seccomp (demo/ only)\n" }

// SetFlags implements subcommands.Command.SetFlags.
func (h *HiveShell) SetFlags(f *flag.FlagSet) {
	f.BoolVar(&h.UnsafeNoInnerSeccomp, "unsafe-no-inner-seccomp", false, "allow the trusted nested Sentry to connect to PostgreSQL without its own seccomp filter")
}

// FetchSpec implements util.SubCommand.FetchSpec.
func (*HiveShell) FetchSpec(*config.Config, *flag.FlagSet) (string, *specs.Spec, error) {
	return "", nil, nil
}
