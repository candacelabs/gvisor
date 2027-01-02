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

// Binary checkstyle compares Go function names with the conventions in pkg/bpf.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const baseline = "tools/checkstyle/baseline.json"

// Match only function and method names. ABI constants and assembly symbols
// follow different conventions.
var rules = map[string]*regexp.Regexp{
	"underscore": regexp.MustCompile(`_`),
	// At least one lowercase letter in BPF, with an optional plural s.
	"BPF": regexp.MustCompile(`(b[Pp][Ff]|Bp[Ff]|BPf)s?($|[A-Z0-9])`),
}

type metrics struct {
	Files      int
	Functions  int
	Methods    int
	Exported   int
	Documented int
	BPFNames   int
}

type report struct {
	Tests      int
	Generated  int
	Bodyless   int
	Source     metrics
	BPF        metrics
	Exceptions map[string]int
}

func (m *metrics) record(fn *ast.FuncDecl) {
	if fn.Recv.NumFields() == 0 {
		m.Functions++
	} else {
		m.Methods++
	}
	if strings.Contains(fn.Name.Name, "BPF") {
		m.BPFNames++
	}
	if fn.Name.IsExported() {
		m.Exported++
		if words := strings.Fields(fn.Doc.Text()); len(words) > 0 && words[0] == fn.Name.Name {
			m.Documented++
		}
	}
}

func (r *report) checkFile(path string, src any) error {
	if strings.HasSuffix(path, "_test.go") {
		r.Tests++
		return nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	// The runtime options protobuf lacks the standard generated code marker.
	if ast.IsGenerated(f) || path == "pkg/shim/v1/runtimeoptions/runtimeoptions_cri.go" {
		r.Generated++
		return nil
	}
	r.Source.Files++
	isBPF := filepath.Dir(path) == "pkg/bpf"
	if isBPF {
		r.BPF.Files++
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name == "_" {
			continue
		}
		if fn.Body == nil {
			r.Bodyless++
			continue
		}
		r.Source.record(fn)
		if isBPF {
			r.BPF.record(fn)
		}
		// An initialism can be lowercase at the start of an unexported name.
		suffix, ok := strings.CutPrefix(fn.Name.Name, "bpf")
		if !ok {
			suffix = strings.TrimPrefix(fn.Name.Name, "ebpf")
		}
		for rule, pattern := range rules {
			if !pattern.MatchString(suffix) {
				continue
			}
			name := fn.Name.Name
			if fn.Recv.NumFields() != 0 {
				name = types.ExprString(fn.Recv.List[0].Type) + "." + name
			}
			r.Exceptions[rule+" "+path+":"+name]++
		}
	}
	return nil
}

func scan() (report, error) {
	var r report
	paths, err := exec.Command("git", "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		return r, fmt.Errorf("git ls-files: %w", err)
	}
	r.Exceptions = make(map[string]int)
	for path := range strings.SplitSeq(strings.TrimSuffix(string(paths), "\x00"), "\x00") {
		if err := r.checkFile(path, nil); err != nil {
			return r, err
		}
	}
	if r.BPF.Functions == 0 {
		return r, fmt.Errorf("no functions found in pkg/bpf")
	}
	return r, nil
}

// check rejects each new exception, even if another one disappeared.
func (r report) check(path string, update bool) error {
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var base report
	if err := json.Unmarshal(old, &base); err != nil {
		return err
	}
	var added []string
	for key, count := range r.Exceptions {
		if count > base.Exceptions[key] {
			added = append(added, key)
		}
	}
	if len(added) != 0 {
		slices.Sort(added)
		return fmt.Errorf("new naming exceptions (use mixedCaps and capitalize BPF):\n%s", strings.Join(added, "\n"))
	}
	if update {
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(path, append(data, '\n'), 0644)
	}
	if !maps.Equal(r.Exceptions, base.Exceptions) {
		return fmt.Errorf("remove obsolete naming exceptions with bazel run //tools/checkstyle -- -update")
	}
	return nil
}

func main() {
	stats := flag.Bool("stats", false, "print the current source measurements as JSON")
	update := flag.Bool("update", false, "record current measurements if no new exceptions were found")
	flag.Parse()
	log.SetFlags(0)
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		if err := os.Chdir(dir); err != nil {
			log.Fatal(err)
		}
	}
	r, err := scan()
	if err != nil {
		log.Fatal(err)
	}
	if *stats {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := r.check(baseline, *update); err != nil {
		log.Fatal(err)
	}
	log.Printf("checkstyle: %d Go files, %d functions, %d methods, %d existing exceptions", r.Source.Files, r.Source.Functions, r.Source.Methods, len(r.Exceptions))
}
