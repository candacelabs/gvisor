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

// Command extract inserts Sentry Go declarations into the Gobra contracts.
package main

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"log"
	"os"
	"strings"
)

var files = token.NewFileSet()

func parse(path string) *ast.File {
	// Leave comments out of the verifier input, including any annotations.
	f, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
	if err != nil {
		log.Fatal(err)
	}
	return f
}

func code(n ast.Node) string {
	var b strings.Builder
	if err := format.Node(&b, files, n); err != nil {
		log.Fatal(err)
	}
	return b.String()
}

func decl(f *ast.File, prefix string) ast.Decl {
	for _, d := range f.Decls {
		if strings.HasPrefix(code(d), prefix) {
			return d
		}
	}
	log.Fatalf("%v: missing declaration starting with %q", files.Position(f.Pos()), prefix)
	return nil
}

func replace(s, from, to string) string {
	if strings.Count(s, from) != 1 {
		log.Fatalf("expected one occurrence of %q", from)
	}
	return strings.Replace(s, from, to, 1)
}

func main() {
	limits := parse("pkg/sentry/limits/limits.go")
	poll := parse("pkg/sentry/syscalls/linux/sys_poll.go")
	template, err := os.ReadFile("verification/limits.gobra")
	if err != nil {
		log.Fatal(err)
	}
	proof := string(template)
	insert := func(name, body string) {
		proof = replace(proof, "// INSERT "+name+"\n", body+"\n")
	}

	// Model the data protected by mu under exclusive access.
	types := []string{
		code(decl(limits, "type LimitType ")),
		code(decl(limits, "const (\n\tCPU ")),
		code(decl(limits, "const Infinity ")),
		code(decl(limits, "type Limit struct ")),
		replace(code(decl(limits, "type LimitSet struct ")), "sync.Mutex", "Mutex"),
		code(decl(poll, "const fileCap ")),
	}
	insert("Types", strings.Join(types, "\n\n"))

	method := func(signature string) *ast.BlockStmt {
		header := "func (l *LimitSet) " + signature + " "
		return decl(limits, header+"{").(*ast.FuncDecl).Body
	}
	// Insert loop invariants and a ghost set of visited keys at the range header.
	const rangeHeader = "for k, v := range l.data"
	beforeLoop, afterHeader, found := strings.Cut(code(method("GetCopy() *LimitSet")), "\n\t"+rangeHeader+" {")
	if !found {
		log.Fatalf("expected GetCopy loop header %q", rangeHeader+" {")
	}
	insert("GetCopy", beforeLoop)
	insert("GetCopyLoop", rangeHeader+" with visited {"+afterHeader)
	insert("Get", code(method("Get(t LimitType) Limit")))
	insert("GetCapped", code(method("GetCapped(t LimitType, max uint64) uint64")))
	body := method("Set(t LimitType, v Limit, privileged bool) (Limit, error)")
	// old is a Gobra keyword. Rename the local and its uses together.
	for n := range ast.Preorder(body) {
		if id, ok := n.(*ast.Ident); ok && id.Name == "old" {
			id.Name = "previous"
		}
	}
	set := replace(code(body), "return previous, nil", "return previous, 0")
	set = replace(set, "unix.EPERM", "EPERM")
	set = replace(set, "unix.EINVAL", "EINVAL")
	insert("Set", set)

	fn := decl(poll, "func CopyInPollFDs(t *kernel.Task, addr hostarch.Addr, nfds uint) ([]linux.PollFD, error) {").(*ast.FuncDecl)
	stmts := fn.Body.List
	if len(stmts) < 2 || code(stmts[1]) != "pfd := make([]linux.PollFD, nfds)" {
		log.Fatal("expected poll allocation immediately after the guard")
	}
	guard, ok := stmts[0].(*ast.IfStmt)
	if !ok || guard.Init != nil || guard.Else != nil || len(guard.Body.List) != 1 || code(guard.Body.List[0]) != "return nil, linuxerr.EINVAL" {
		log.Fatal("expected poll guard to return EINVAL")
	}
	// Collapse the pointer lookup only while both getters return these fields.
	decl(parse("pkg/sentry/kernel/threads.go"), "func (t *Task) ThreadGroup() *ThreadGroup {\n\treturn t.tg\n}")
	decl(parse("pkg/sentry/kernel/thread_group.go"), "func (tg *ThreadGroup) Limits() *limits.LimitSet {\n\treturn tg.limits\n}")
	condition := replace(code(guard.Cond), "t.ThreadGroup().Limits()", "l")
	condition = replace(condition, "limits.NumberOfFiles", "NumberOfFiles")
	insert("PollGuard", "if "+condition+" { return true }")

	fdTable := parse("pkg/sentry/kernel/fd_table.go")
	newFDAt := decl(fdTable, "func (f *FDTable) NewFDAt(ctx context.Context, fd int32, file *vfs.FileDescription, flags FDFlags) (*vfs.FileDescription, error) {").(*ast.FuncDecl)
	guards, _, found := strings.Cut(code(newFDAt.Body), "\n\tf.mu.Lock()\n\tdf := f.set(fd, file, flags)")
	if !found {
		log.Fatal("expected NewFDAt to lock the table and install the entry")
	}
	// Supply the two lookup results and keep the errno from each early return.
	guards = replace(guards, "f.k.MaxFDLimit.Load()", "maxFD")
	guards = replace(guards, "limits.FromContext(ctx)", "l")
	guards = strings.ReplaceAll(guards, "limits.", "")
	guards = strings.ReplaceAll(guards, "return nil, unix.", "return ")
	insert("NewFDAtGuards", guards)

	if _, err := fmt.Print(proof); err != nil {
		log.Fatal(err)
	}
}
