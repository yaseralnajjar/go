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

func TestOwnershipScalarReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page() *[12289]byte { return new([12289]byte) }
func buf() []byte { return make([]byte, 1, 8193) }
func count() *int { return new(int) }
func work(i int) int {
	p := page()
	s := buf()
	c := count()
	if p[12288] != 0 || p[0] != 0 || *c != 0 { return -1 }
	p[0] = 7
	p[12288] = byte(i)
	p[0] += p[12288]
	*c = cap(s)+len(s)
	if i == 0 { return *c }
	return int(p[0]) + *c
}
func main(){ if work(0)==8194 && work(2)==8203 {println("pass")} }
`)
	for _, flags := range [][]string{nil, {"-ownership", "-gcflags=-m=2"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		msg, err := build(t, dir, flags...)
		if err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		app := filepath.Join(dir, "app")
		if got, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(got) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, got)
		}
		if len(flags) == 0 {
			continue
		}
		if flags[1] == "-gcflags=-m=2" {
			for _, want := range []string{"p (2 slots)", "s (0 slots)", "c (1 slots)"} {
				if !strings.Contains(msg, "ownership: scalarized "+want) {
					t.Fatalf("missing %q\n%s", want, msg)
				}
			}
			checkOwnershipMappingTrace(t, app, "write")
		} else {
			checkOwnershipMappingTrace(t, app, "1 2 -2 -1 3 4 -4 -3 write", 12289, 8193, 12289, 8193)
		}
	}
}

func TestOwnershipPhysicalStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page() *[12289]byte { return new([12289]byte) }
func buf() []byte { return make([]byte, 1, 8193) }
func inc(p *byte) byte { *p++;return *p }
func use(s []byte) int{return cap(s)}
func fill() *[12289]byte { p:=new([12289]byte);p[0]=3;return p }
func probe(i uint) {
	p:=page()
	s:=buf()
	q:=fill()
	r:=page()
	r[i&3]=9
	if v:=inc(&p[0]); v==1 && p[0]==1 && use(s)==8193 && q[0]==3 && r[2]==9 {println("pass")}
}
func main(){probe(2)}`)
	if msg, err := build(t, dir, "-ownership", "-gcflags=-m=2"); err != nil || strings.Contains(msg, "ownership: scalarized") {
		t.Fatalf("build: %v\n%s", err, msg)
	}
	checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 write -4 -3 -2 -1", 12289, 8193, 12289, 12289)
}
