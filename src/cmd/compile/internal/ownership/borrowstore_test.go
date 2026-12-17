// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Exercise both edges in the same process, including a fresh binding
// on each trip around a loop. A write through a child can resume after
// a branch only if no path through the read reaches that write.
func TestBorrowStore(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", "p:=cell(21);q:=p;if flag{return *q+*p};*q+=21;return *p"},
		{"copy", "p:=cell(21);q:=p;r:=q;if flag{return *p+*r};*r+=21;return *p"},
		{"join", "p:=cell(21);q:=p;r:=q;n:=0;if flag{n=*p+*r}else{*r+=21;n=*r};return n"},
		{"field", "p:=pairOf(21);q:=p;r:=&q.a;if flag{return p.a+*r};*r+=21;return p.a"},
		{"array", "p:=new([2]int);p[1]=21;q:=p;if flag{return p[1]+q[1]};q[1]+=21;return p[1]"},
		{"siblings", "p:=pairOf(21);p.b=21;q:=p;r:=&q.a;s:=&q.b;n:=0;if flag{*s=1;n=q.a+*r}else{*r=1;n=q.b+*s};if p.a+p.b!=22{return 0};return n"},
		{"nested source", "p:=pairOf(21);q:=p;r:=&q.a;s:=r;if flag{return *s+p.a};*s=42;return p.a"},
		{"read call", "p:=cell(21);q:=p;r:=q;if flag{return read(p)+read(r)};*r+=21;return *p"},
		{"switch", "p:=cell(21);q:=p;r:=q;switch{case flag:return *p+*r;default:*r=42};return *p"},
		{"fresh binding", "p:=cell(20);n:=0;for i:=range 2{q:=p;r:=q;if i==0{*r++}else{n=*p+*r}};return n"},
		{"after loop", "p:=cell(21);q:=p;r:=q;if flag{return *p+*r};for range 3{*r+=7};return *p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+copyHelpers+"func run(flag bool)int{"+tc.body+"}\nfunc main(){println(run(true),run(false))}")
			checkProfiles(t, dir, "42 42\n")
		})
	}
}

func TestBorrowStoreReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"write after join", "if flag{println(*p,*r)};*r++"},
		{"write before split", "*r++;if flag{println(*p,*r)}"},
		{"loop backedge", "for range 2{if flag{println(*p,*r)}else{*r++};flag=!flag}"},
		{"continue", "for range 2{if flag{println(*p,*r);flag=false;continue};*r++}"},
		{"outer loan", "for range 2{s:=r;if flag{println(*p,*s)}else{*s++};flag=!flag}"},
		{"fallthrough", "switch{case flag:println(*p,*r);fallthrough;default:*r++}"},
		{"both arms", "if flag{println(*p,*r);*r++}else{*r++}"},
		{"same statement", "if flag{*r=*p+1}else{*r++}"},
		{"same statement op", "if flag{*r+=*p}else{*r++}"},
		{"write via call", "if flag{write(p);println(*r)}else{*r++}"},
		{"read and write via call", "if flag{println(*p);write(r)}else{*r++}"},
		{"grandchild", "s:=r;if flag{println(*p,*s)}else{*s=1};*s=2"},
		{"store on next iteration", "for i:=range 2{if i==0{*r=2}else{println(*p,*r)}}"},
		{"sibling", "if flag{println(*p);*r++}else{*q++}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+copyHelpers+"func run(flag bool){p:=cell(21);q:=p;r:=q;"+tc.body+"}\nfunc main(){run(true);run(false)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			rejectProfiles(t, dir)
		})
	}
}

// A helper can write through a copy when every read of the owner that
// overlaps the loan is on another path. Execute both paths, including
// the case where the reader is itself a call through the same copy.
func TestBorrowCallPaths(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy", "q:=p;r:=q;if flag{return read(p)+read(r)};inc(r);return *p"},
		{"import", "q:=p;if flag{return leaf.Both(p,q)};leaf.Set(q);return *p+1"},
		{"transitive", "q:=p;r:=q;s:=r;if flag{return leaf.Get(p)+read(s)};relay(s);return *p"},
		{"generic", "q:=p;r:=q;if flag{return read(q)+read(r)};step(r);return *p+20"},
		{"field", "b:=pairOf(21);q:=b;r:=&q.a;if flag{return b.a+read(r)};inc(r);return b.a"},
		{"method", "b:=new(leaf.Box);b.N=21;q:=b;if flag{return b.Read()+q.Read()};return q.Change()+20"},
		{"join", "q:=p;r:=q;n:=0;if flag{n=read(r)+*p}else{inc(r);n=*r};return n"},
		{"switch", "q:=p;switch{case flag:return read(p)+read(q);default:inc(q)};return *p"},
		{"fresh loan", "n:=0;for i:=range 2{q:=p;r:=q;if i==0{n=read(p)+read(r)}else{step(r)}};if *p!=22{return 0};return n"},
		{"conditional writer", "q:=p;if flag{return read(p)+read(q)};if read(q)==21{inc(q)};return *p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedReadLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+copyHelpers+`
func inc(p *int){*p+=21}
func relay(p *int){leaf.Set(p);*p++}
func run(p *int,flag bool)int{`+tc.body+`}
func main(){a:=cell(21);b:=cell(21);println(run(a,true),run(b,false))}
`)
			checkProfiles(t, dir, "42 42\n")
		})
	}
}

func TestBorrowCallPathsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"before split", "write(r);if flag{println(*p,*r)}"},
		{"after join", "if flag{println(*p,*r)};write(r)"},
		{"loop", "for range 2{if flag{println(*p,*r)}else{write(r)};flag=!flag}"},
		{"outer loan", "for range 2{s:=r;if flag{println(*p,*s)}else{step(s)};flag=!flag}"},
		{"fallthrough", "switch{case flag:println(*p,*r);fallthrough;default:write(r)}"},
		{"short circuit", "if flag&&read(p)+read(r)==42{return};write(r)"},
		{"second argument", "if flag{println(*p);leaf.Second(r,r)}else{write(r)}"},
		{"same expression", "if flag{println(read(p)+leaf.Set(r))}else{step(r)}"},
		{"transitive", "if flag{println(*p);relay(r)}else{step(r)}"},
		{"source call", "if flag{leaf.Set(p);println(*r)}else{step(r)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedReadLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+copyHelpers+`
func relay(p *int){leaf.Set(p)}
func run(p *int,flag bool){q:=p;r:=q;`+tc.body+`}
func main(){a:=cell(21);run(a,true);run(a,false)}
`)
			rejectProfilesWith(t, dir, "overlapping exclusive borrows in call")
		})
	}
}
