// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// The panic in the source body of boolToUint8 is a fallback for an
// intrinsic that produces one byte. Adding a second result to that call
// used to make SSA try to select a tuple field from a scalar.
func TestIntrinsicResultConvention(t *testing.T) {
	dir := setup(t)
	const pkg = "crypto/internal/constanttime"
	source := filepath.Join(testenv.GOROOT(t), "src", pkg, "constant_time.go")
	for _, opts := range [][]string{nil, {"-N", "-l"}} {
		args := []string{"tool", "compile", "-p", pkg, "-complete", "-o", "out.o"}
		args = append(args, opts...)
		run := func(flags ...string) (string, error) {
			cmd := testenv.Command(t, testenv.GoToolPath(t), append(append(args, flags...), source)...)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		if out, err := run(); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		out, err := run("-ownership")
		if err == nil || !strings.Contains(out, "ownership: cannot change the result convention of an intrinsic") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("checked %v: %v %s", opts, err, out)
		}
	}
}

// Use the real standard library source and the same -std contract as
// cmd/go. Both the package and the importing program use the checked
// ABI. Neither may depend on a definition of the panic stub.
func TestIntrinsicDirectCall(t *testing.T) {
	const pkg = "crypto/internal/constanttime"
	tool := testenv.GoToolPath(t)
	source := filepath.Join(testenv.GOROOT(t), "src", pkg, "constant_time.go")
	for _, mode := range []string{"optimized", "debug"} {
		t.Run(mode, func(t *testing.T) {
			dir := setup(t)
			_, must := archiveCommands(t, dir)
			compile := func(args ...string) {
				flags := []string{"tool", "compile", "-complete", "-ownership", "-pack"}
				if mode == "debug" {
					flags = append(flags, "-N", "-l")
				}
				must(tool, append(flags, args...)...)
			}
			compile("-std", "-p", pkg, "-o", "leaf.a", source)
			for _, line := range strings.Split(must(tool, "tool", "nm", "leaf.a"), "\n") {
				if strings.HasSuffix(line, " "+pkg+".boolToUint8") {
					t.Fatalf("unexpected intrinsic definition or reference: %s", line)
				}
			}
			cfg := must(tool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
			write(t, dir, "importcfg", cfg+"packagefile "+pkg+"=leaf.a\n")
			write(t, dir, "main.go", `package main
import ct "crypto/internal/constanttime"
func main(){
 for i:=0;i<256;i++{
  for j:=0;j<256;j++{
   x:=ct.ByteEq(byte(i),byte(j))
   if (x==1)!=(i==j) || (x==0)!=(i!=j) {println("wrong");return}
   if ct.Eq(int32(i),int32(j))!=x {println("wrong");return}
   y:=ct.LessOrEq(i,j)
   if (y==1)!=(i<=j) || (y==0)!=(i>j) {println("wrong");return}
   if ct.Select(x,10,20)!=20-10*x{println("wrong");return}
  }
 }
 println("pass")
}
`)
			compile("-p", "main", "-importcfg", "importcfg", "-o", "main.a", "main.go")
			must(tool, "tool", "link", "-linkmode=internal", "-importcfg", "importcfg", "-o", "app", "main.a")
			if out := must(filepath.Join(dir, "app")); out != "pass\n" {
				t.Fatalf("got %q", out)
			}
		})
	}
}

func TestIntrinsicStubReject(t *testing.T) {
	const stub = `package constanttime
func boolToUint8(b bool) uint8{panic("no implementation")}
`
	for _, tc := range []struct {
		name, source string
		off          bool
	}{
		{"disabled", stub + "func F(b bool)uint8{return boolToUint8(b)}", true},
		{"wrong parameter", strings.Replace(stub, "b bool", "b int", 1), false},
		{"wrong result", strings.Replace(stub, "uint8", "int", 1), false},
		{"other body", strings.Replace(stub, `panic("no implementation")`, "return 1", 1), false},
		{"side effect", strings.Replace(stub, "panic", "println(1);panic", 1), false},
		{"indirect", stub + "func F(b bool)uint8{f:=boolToUint8;return f(b)}", false},
		{"package binding", stub + "var f=boolToUint8;func F(b bool)uint8{return f(b)}", false},
		{"alias", stub + "func F(b bool)uint8{f:=boolToUint8;g:=f;return g(b)}", false},
		{"deferred", stub + "func F(b bool){defer boolToUint8(b)}", false},
		{"worker", stub + "func F(b bool){go boolToUint8(b)}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			run, _ := archiveCommands(t, dir)
			write(t, dir, "leaf.go", tc.source)
			args := []string{"tool", "compile", "-p", "crypto/internal/constanttime", "-std", "-complete", "-ownership", "-o", "out.o"}
			if tc.off {
				args = append(args, "-d=ssa/intrinsics/off")
			}
			out, err := run(testenv.GoToolPath(t), append(args, "leaf.go")...)
			want := "compiler intrinsic"
			if tc.name == "worker" {
				// The source checker rejects this launch before IR construction.
				want = "goroutines are unsupported outside direct worker spawns"
			}
			if err == nil || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}
