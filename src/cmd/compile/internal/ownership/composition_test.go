// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
)

// TestOwnershipCombinations uses ordinary Go as a reference for programs
// that combine several kinds of storage on each switch and loop edge.
// Keep the seed stable so a failing case always names the same function.
func TestOwnershipCombinations(t *testing.T) {
	dir := setup(t)
	run := func(source string, flags ...string) string {
		t.Helper()
		write(t, dir, "main.go", source)
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v\n%s", flags, err, out)
		}
		return string(out)
	}

	var funcs strings.Builder
	funcs.WriteString(`package main
func cell() *int { return new(int) }
func buf() []byte { return make([]byte,0,2) }
func page(n int) *[12289]byte {
	p:=new([12289]byte)
	p[1]=byte(n)
	return p
}
func note(n int){ if n<0 {println("negative")} }
`)
	rng := rand.New(rand.NewPCG(27, 27))
	var calls []string
	for i := range 36 {
		fmt.Fprintf(&funcs, `
func work%d(n int) (int,bool) {
	s:=buf()
	total:=%d
	defer note(total)
	r:=cell()
	*r=n
	m:=make(map[int]int,n)
	for j:=range n {
		p:=page(j)
		b:=make(map[bool]int,j)
		b[true]=%d
		m[j]=j+%d
		s=append(s,byte(j),byte(n))
		ch:=make(chan *[12289]byte,2)
		first:=page(j+%d)
		second:=page(n+j)
		ch<-first
		ch<-second
		v:=<-ch
		close(ch)
		q:=<-ch
		a:=cell()
		*a=total+j
		switch x:=buf(); (j+n+len(x))&3 {
`, i, i, rng.IntN(16)+1, rng.IntN(16)+1, rng.IntN(16)+1)
		reads := []string{"*a", "len(s)", "int(p[1])", "m[j]", "b[true]", "int(v[1])", "int(q[1])", "*r"}
		rng.Shuffle(len(reads), func(i, j int) { reads[i], reads[j] = reads[j], reads[i] })
		actions := []string{"delete(m,j)", "clear(m)", "clear(b)", "delete(b,true)"}
		edges := []string{"continue", "break", "if j>=2 { return total,true }", ""}
		for k, tag := range rng.Perm(4) {
			label := fmt.Sprintf("case %d", tag)
			if tag == 3 {
				label = "default"
			}
			fmt.Fprintf(&funcs, "%s: total+=%s; %s; total+=%s; %s\n", label, reads[2*k], actions[k], reads[2*k+1], edges[k])
		}
		funcs.WriteString("}\ntotal+=j\n}\nreturn total+len(m)+len(s),false\n}\n")
		for n := range 12 {
			calls = append(calls, fmt.Sprintf("work%d(%d)", i, n))
		}
	}

	// Checked output is restricted to constant strings. Bake the ordinary
	// results into comparisons instead of linking a formatter into the test.
	var reference, checked strings.Builder
	for _, call := range calls {
		fmt.Fprintf(&reference, "println(%s)\n", call)
	}
	program := funcs.String() + "func main(){\n"
	results := strings.Fields(run(program + reference.String() + "}"))
	if len(results) != 2*len(calls) {
		t.Fatalf("got %d scalar results from %d calls", len(results), len(calls))
	}
	for i, call := range calls {
		fmt.Fprintf(&checked, "if a,b:=%s; a!=%s || b!=%s {println(%q);return}\n", call, results[2*i], results[2*i+1], call)
	}
	source := program + checked.String() + "println(\"pass\")\n}"
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if got := run(source, flags...); got != "pass\n" {
			t.Errorf("mismatch %v: %s", flags, got)
		}
	}
}
