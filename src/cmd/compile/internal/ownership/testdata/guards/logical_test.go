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
	"strings"
	"testing"
)

// Compare the call order, recovery and committed result with ordinary
// Go. Each operand independently returns true or false. At most one
// raises a panic, which must remain invisible if the operand is skipped.
func TestLogicalOrder(t *testing.T) {
	const prelude = `package main
var trace int
func step(i,mask,stop int)bool{
	trace=trace*10+i+1
	if i==stop{panic(i)}
	return mask&(1<<uint(i))!=0
}
`
	var source, main strings.Builder
	source.WriteString(prelude)
	main.WriteString("func main(){for mask:=range 8{for stop:=range 4{\n")
	a, b, c := "step(0,m,s)", "step(1,m,s)", "step(2,m,s)"
	var cases []string
	for _, left := range []string{"&&", "||"} {
		for _, right := range []string{"&&", "||"} {
			for _, negate := range []string{"", "!"} {
				for _, tree := range []string{
					negate + "(" + a + left + b + ")" + right + c,
					a + left + negate + "(" + b + right + c + ")",
				} {
					for _, expression := range []string{tree, "!(" + tree + ")"} {
						for _, form := range []string{"return %s", "v=%s;return", "if %s{v=false};return", "for %s{v=false;break};return"} {
							id := len(cases)
							body := fmt.Sprintf(form, expression)
							cases = append(cases, body)
							fmt.Fprintf(&source, `func run%d(m,s int)(v bool){
	v=true
	defer func(){if recover()!=nil{trace+=1000}}()
	%s
}
`, id, body)
							fmt.Fprintf(&main, "{ trace=0; v:=run%d(mask,stop);println(v,trace) }\n", id)
						}
					}
				}
			}
		}
	}
	main.WriteString("}}}\n")
	run := traceRunner(t, source.String()+main.String(), len(cases)*32)
	want := run()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		got := run(flags...)
		for i, line := range got {
			if line != want[i] {
				input := i / len(cases)
				t.Fatalf("%v %s mask %d stop %d: got %s, want %s", flags, cases[i%len(cases)], input/4, input%4, line, want[i])
			}
		}
		t.Logf("%v matched %d ordinary traces", flags, len(got))
	}
}

func traceRunner(t *testing.T, program string, traces int) func(...string) []string {
	t.Helper()
	dir := t.TempDir()
	file, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "app")
	if err := os.WriteFile(file, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	return func(flags ...string) []string {
		t.Helper()
		args := append([]string{"build", "-o", bin}, flags...)
		if out, err := testenv.Command(t, testenv.GoToolPath(t), append(args, file)...).CombinedOutput(); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, bin).CombinedOutput()
		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if err != nil || len(lines) != traces {
			t.Fatalf("run %v: %v, got %d traces", flags, err, len(lines))
		}
		return lines
	}
}
