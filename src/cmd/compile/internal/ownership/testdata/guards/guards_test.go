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
	"strings"
	"testing"
)

// An input bit represents one possible state immediately before the
// branch. The thresholds below cannot distinguish lengths above four.
// Only the first three lengths are too short for p = p[3:].
type condition struct {
	text  string
	truth uint64
}

func inputs(test func(n, m int, flag bool) bool) uint64 {
	var result uint64
	for n := range 5 {
		for m := range 5 {
			for bit := range 2 {
				if test(n, m, bit == 1) {
					result |= 1 << (10*n + 2*m + bit)
				}
			}
		}
	}
	return result
}

func TestAdvance(t *testing.T) {
	const all = uint64(1)<<50 - 1
	short := inputs(func(n, m int, flag bool) bool { return n < 3 })
	bases := []condition{
		{"len(p)>=3", inputs(func(n, m int, flag bool) bool { return n >= 3 })},
		{"len(p)<3", inputs(func(n, m int, flag bool) bool { return n < 3 })},
		{"len(p)>2", inputs(func(n, m int, flag bool) bool { return n > 2 })},
		{"3==len(p)", inputs(func(n, m int, flag bool) bool { return n == 3 })},
		{"2>=len(p)", inputs(func(n, m int, flag bool) bool { return n <= 2 })},
		{"len(p)!=3", inputs(func(n, m int, flag bool) bool { return n != 3 })},
		{"len(q)>=3", inputs(func(n, m int, flag bool) bool { return m >= 3 })},
		{"flag", inputs(func(n, m int, flag bool) bool { return flag })},
	}
	var tests []condition
	for _, x := range bases {
		tests = append(tests, x)
		for _, y := range bases {
			tests = append(tests, condition{x.text + " && " + y.text, x.truth & y.truth}, condition{x.text + " || " + y.text, x.truth | y.truth})
		}
	}
	for _, x := range tests {
		tests = append(tests, condition{"!(" + x.text + ")", all ^ x.truth})
	}

	// Compile each example independently. After reporting an error
	// elsewhere in a package the compiler may skip later audits.
	dir := t.TempDir()
	file := filepath.Join(dir, "scan.go")
	compiler := filepath.Join(testenv.GOROOT(t), "pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH, "compile")
	for _, typ := range []string{"[]byte", "string"} {
		for _, debug := range []bool{false, true} {
			args := []string{"-p", "scan", "-complete", "-ownership", "-o", filepath.Join(dir, "scan.a")}
			if debug {
				args = append(args, "-N", "-l")
			}
			args = append(args, file)
			var accepted, rejected int
			for _, x := range tests {
				for _, tc := range []struct {
					body string
					path uint64
				}{
					{"if %s {p=p[3:]}", x.truth},
					{"if %s {return len(p)};p=p[3:]", all ^ x.truth},
					{"if %s {};p=p[3:]", all},
					{"for ;%s;p=p[3:]{continue}", x.truth},
					{"switch {case %s:p=p[3:]}", x.truth},
				} {
					body := fmt.Sprintf(tc.body, x.text)
					source := "package scan\nfunc Trim(p,q " + typ + ",flag bool)int{" + body + ";return len(p)}\n"
					if err := os.WriteFile(file, []byte(source), 0600); err != nil {
						t.Fatal(err)
					}
					out, err := testenv.Command(t, compiler, args...).CombinedOutput()
					if tc.path&short == 0 {
						if err != nil {
							t.Fatalf("rejected safe advance (%s, debug=%v): %s: %v: %s", typ, debug, body, err, out)
						}
						accepted++
						continue
					}
					if err == nil || !strings.Contains(string(out), "cannot prove remaining length for slice advance") || strings.Contains(string(out), "internal compiler error") || strings.Contains(string(out), "panic:") {
						t.Fatalf("want advance rejection (%s, debug=%v): %s: %v: %s", typ, debug, body, err, out)
					}
					rejected++
				}
			}
			t.Logf("%s debug=%v: %d accepted, %d unsafe rejected", typ, debug, accepted, rejected)
		}
	}
}
