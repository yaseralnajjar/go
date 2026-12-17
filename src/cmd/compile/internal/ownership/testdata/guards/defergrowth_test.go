// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && amd64

package guards

import (
	"fmt"
	"strings"
	"testing"
)

// Check whether a write through the new header reaches a local or
// deferred reader of the old one. The compiler can select a different small
// buffer policy for each combination of uses and optimization flags.
func TestRetainedGrowth(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, elem := range []string{"int", "int32", "byte"} {
		fmt.Fprintf(&src, `//go:noinline
func show%[1]s(s []%[1]s){if len(s)>0{print(" ",len(s),"/",cap(s),"/",s[0])}}
//go:noinline
func head%[1]s(s []%[1]s){if len(s)>0{print(" ",len(s),"/",s[0])}}
`, elem)
		show := "show" + elem + "(s)"
		keep := "defer " + show
		for _, start := range []string{"var s []" + elem, "s:=[]" + elem + "{0}", "s:=make([]" + elem + ",0,2)"} {
			for n := 1; n <= 5; n++ {
				for _, form := range []struct{ save, after, read string }{
					{keep, "", ""},
					{"defer head" + elem + "(s)", "", ""},
					{keep, show, ""},
					{"if yes{" + keep + "}", show, ""},
					{keep, keep + ";" + show, ""},
					{"defer show" + elem + "(s[:])", "", ""},
					{"v:=s", "", "show" + elem + "(v)"},
					{"v:=s", "", "head" + elem + "(v)"},
					{"v:=s[:]", show, "show" + elem + "(v)"},
					{"v:=s;w:=v[:1]", show, "show" + elem + "(w)"},
					{"v:=s;" + keep, "", "v[0]++;show" + elem + "(v)"},
					{"v:=s;w:=s[:1]", "", "w[0]++;show" + elem + "(v)"},
				} {
					for _, reset := range []string{"", "s=s[:0];"} {
						id := len(cases)
						body := start + ";" + strings.Repeat("s=append(s,1);", n) + "s[0]=3;" + form.save + ";" + reset + "s=append(s,7);" + form.after + ";s[0]=9;" + form.read
						cases = append(cases, body)
						fmt.Fprintf(&src, "//go:noinline\nfunc f%d(yes bool){%s}\n", id, body)
						fmt.Fprintf(&main, "f%d(true);f%d(false);println()\n", id, id)
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// Rebinding a view must preserve the same growth policy on every
// iteration, including when an earlier append executes on a backedge.
func TestLoopViewGrowth(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, elem := range []string{"byte", "int32", "int"} {
		for _, start := range []string{"var s []" + elem, "s:=[]" + elem + "{1}", "s:=make([]" + elem + ",0,2)"} {
			for _, before := range []string{"", "s=append(s,2);", "if i==2{continue};"} {
				for _, form := range []struct{ bind, after string }{
					{"v:=s", ""},
					{"v:=s[:1]", ""},
					{"w:=s;v:=w[:1:1]", ""},
					{"w:=s;v:=s[:1]", "w[0]++;print(w[0]);"},
					{"w:=s;u:=w[:1];v:=s", "u[0]++;print(u[0]);"},
					{"w:=s;s=append(s,3);print(w[0]);v:=s", ""},
				} {
					for _, grow := range []string{"s=append(s,1)", "s=append(s,s...)", "s=s[:0];s=append(s,7)"} {
						for _, read := range []string{"print(v[0])", "print(len(v),cap(v),v[0],cap(s))"} {
							id := len(cases)
							body := start + ";s=append(s,1);for i:=range 6{_ = i;if len(s)==0{return};" + before + form.bind + ";" + grow + ";" + form.after + "if len(v)==0||len(s)==0{return};s[0]++;" + read + ";v[0]++;print(s[0])}"
							cases = append(cases, body)
							fmt.Fprintf(&src, "//go:noinline\nfunc f%d(){%s}\n", id, body)
							fmt.Fprintf(&main, "f%d();println()\n", id)
						}
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

func compareTraces(t *testing.T, program string, cases []string) {
	t.Helper()
	run := traceRunner(t, program, len(cases))
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}, {"-gcflags=all=-N"}, {"-gcflags=all=-d=zerocopy=0"}} {
		want := run(flags...)
		got := run(append([]string{"-ownership"}, flags...)...)
		for i, line := range got {
			if line == "" || line != want[i] {
				t.Fatalf("%v %s: got %q, want %q", flags, cases[i], line, want[i])
			}
		}
		t.Logf("%v matched %d ordinary traces", flags, len(got))
	}
}
