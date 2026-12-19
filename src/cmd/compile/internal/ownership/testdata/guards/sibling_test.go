// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && amd64

package guards

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Both pointers are read after the call, so neither may write. Compile
// the cases together, with one function per line. Each line must get
// its own diagnostic even if other functions in the file are invalid.
func TestSiblingWrites(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package writes
type box struct{ n int }
func set(p *int) { *p = 2 }
func relay(p *int) { set(p) }
func second(a, b *int) { *b = *a + 1 }
func generic[T ~int](p *T) { *p = 2 }
func sum(a, b *int) int { return *a + *b }
`)
	first := strings.Count(src.String(), "\n") + 1
	var cases []string
	for _, root := range []string{
		"p:=new(n)",
		"x:=new(n);p:=x",
		"x:=new(box);x.n=n;p:=&x.n",
		"x:=new([2]int);x[1]=n;p:=&x[1]",
		"s:=make([]int,2);s[1]=n;p:=&s[1]",
	} {
		for _, bind := range []string{
			"a,b:=p,p",
			"a:=p;b:=p",
			"q:=p;a:=q;r:=p;b:=r",
			"q:=p;r:=p;a:=q;b:=r",
			"q:=p;a,b:=q,q",
			"q:=p;r:=q;a:=r;b:=q",
			"q:=p;r:=q;a:=r;b:=r",
		} {
			for _, arg := range []string{"a", "b"} {
				for _, call := range []string{"set(%s)", "relay(%s)", "generic(%s)", "second(%[1]s,%[1]s)"} {
					for _, form := range []string{"%s", "if n>0{%s}", "for range 2{%s}"} {
						write := fmt.Sprintf(form, fmt.Sprintf(call, arg))
						body := root + ";" + bind + ";" + write + ";return sum(a,b)"
						fmt.Fprintf(&src, "func f%d(n int)int{%s}\n", len(cases), body)
						cases = append(cases, body)
					}
				}
			}
		}
	}

	checkOverlappingWrites(t, src.String(), first, cases)
}

func checkOverlappingWrites(t *testing.T, src string, first int, cases []string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "write.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	compiler := filepath.Join(testenv.GOROOT(t), "pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH, "compile")
	for _, flags := range [][]string{nil, {"-N", "-l"}} {
		compile := func(mode ...string) ([]byte, error) {
			args := append([]string{"-e", "-complete", "-p", "writes"}, flags...)
			args = append(args, mode...)
			cmd := testenv.Command(t, compiler, append(args, "write.go")...)
			cmd.Dir = dir
			return cmd.CombinedOutput()
		}
		if out, err := compile(); err != nil {
			t.Fatalf("%v: ordinary compile: %v\n%s", flags, err, out)
		}
		out, err := compile("-ownership")
		if err == nil {
			t.Fatalf("%v: accepted overlapping writes", flags)
		}
		seen := make([]bool, len(cases))
		for line := range strings.Lines(string(out)) {
			pos, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(line), "write.go:"), ":")
			n, err := strconv.Atoi(pos)
			i := n - first
			if err != nil || i < 0 || i >= len(cases) || !strings.Contains(line, "ownership: overlapping exclusive borrows in call") {
				t.Fatalf("%v: unexpected diagnostic: %s", flags, line)
			}
			seen[i] = true
		}
		for i, ok := range seen {
			if !ok {
				t.Fatalf("%v: missing rejection at line %d: %s", flags, first+i, cases[i])
			}
		}
		t.Logf("%v rejected all %d writers", flags, len(cases))
	}
}
