// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const projectedLeaf = `package leaf
type Pair struct{ Tag byte; A,B int }
func (p *Pair) Add(v *int){p.A+=*v}
func (p *Pair) Mutate(v *int){*v+=p.B}
func (p *Pair) Both(v *int){p.A+=*v;p.B++}
func (p *Pair) Forward(v *int){Update(p,v)}
func Update(p *Pair,v *int){p.A+=*v}
func Merge(p,q *Pair){p.A+=q.B}
func Sum(p,q *Pair)int{return p.A+q.B}
func Adjust(p *[2]int, v *int){p[1]+=*v}
`

const projectedMain = `package main
import "example.org/check/leaf"
type Row struct{ N int; P [2]leaf.Pair; Q [2]int }
type local struct{ A,B int }
func (p *local) Add(v *int){p.A+=*v}
func main(){
 var row Row
 row.P[1].B=2
 row.P[1].A=40
 row.P[0].B=2
 row.Q[1]=40
`

func TestProjectedReceiver(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"rebind", "p:=&row.P[1];p=&row.P[0];p.A++;println(row.P[0].A+41)"},
		{"direct", "row.P[1].Add(&row.P[1].B);println(row.P[1].A)"},
		{"nested", "p:=&row.P[1];p.Add(&row.P[1].B);println(p.A)"},
		{"repeat", "p:=&row.P[1];p.Mutate(&row.P[1].A);println(p.A)"},
		{"scalar loan", "p:=&row.P[1];q:=&row.P[1].B;p.Add(q);println(p.A)"},
		{"sibling", "p:=&row.P[1];q:=&row.P[0];leaf.Merge(p,q);println(p.A)"},
		{"read", "p:=&row.P[1];q:=&row.P[1];println(leaf.Sum(p,q))"},
		{"replaced", "p:=&row.P[1];row.P[1]=leaf.Pair{A:42};println(p.A)"},
		{"array", "p:=&row.Q;leaf.Adjust(p,&row.P[1].B);println(row.Q[1])"},
		{"local", "var rows [3]local;rows[2].B=42;p:=&rows[2];p.Add(&rows[2].B);println(p.A)"},
		{"loop", "for range 2{p:=&row.P[1];p.A++};println(row.P[1].A)"},
		{"range", "for i:=range 2{p:=&row.P[i];p.A+=p.B};println(row.P[1].A)"},
		{"scalar range", "for i:=range row.Q{p:=&row.Q[i];*p+=2};println(row.Q[1])"},
		{"distinct arrays", "var r [2]leaf.Pair;for i:=range 2{p:=&r[i];q:=&row.P[i];leaf.Merge(p,q)};println(row.P[1].A+r[1].A)"},
		{"adjacent", "row.N=2;for i:=range 2{p:=&row.P[i];leaf.Update(p,&row.N)};println(row.P[1].A)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", projectedLeaf)
			write(t, dir, "main.go", projectedMain+tc.body+"}")
			checkProfiles(t, dir, "42\n")
		})
	}
}

func TestProjectedReceiverReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", "row.P[1].Add(&row.P[1].A)"},
		{"same", "p:=&row.P[1];p.Add(&row.P[1].A)"},
		{"masked", "p:=&row.P[1];p.Mutate(&row.P[1].B)"},
		{"both", "p:=&row.P[1];p.Both(&row.P[1].B)"},
		{"same local", "var rows [3]local;p:=&rows[2];p.Add(&rows[2].A)"},
		{"forward", "p:=&row.P[1];p.Forward(&row.P[1].B)"},
		{"aliases", "p:=&row.P[1];q:=&row.P[1];leaf.Merge(p,q)"},
		{"array", "p:=&row.Q;leaf.Adjust(p,&row.Q[0])"},
		{"dynamic", "for i:=range 2{i++;p:=&row.P[i];p.A++}"},
		{"unchecked", "for i:=range 3{p:=&row.P[i];p.A++}"},
		{"two indices", "for i:=range 2{for j:=range 2{p:=&row.P[i];q:=&row.P[j];leaf.Merge(p,q)}}"},
		{"variable receiver", "for i:=range 2{p:=&row.P[i];p.Add(&row.P[1].A)}"},
		{"unknown base", "for i:=range 2{row.P[i].Add(&row.P[1].A)}"},
		{"capture", "p:=&row.P[1];f:=func(){p.A++};f()"},
		{"defer", "p:=&row.P[1];defer p.Add(&row.N)"},
		{"send", "p:=&row.P[1];c:=make(chan *leaf.Pair,1);c<-p"},
		{"rebind", "p:=&row.P[1];p=&row.P[0];row.P[0].A++;p.A++"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", projectedLeaf)
			write(t, dir, "main.go", projectedMain+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestProjectedOwner(t *testing.T) {
	const start = `package main
import "example.org/check/leaf"
type row struct { Prefix int; P [2]leaf.Pair; Tail int }
//go:noinline
func newRow()*row{return new(row)}
func use(choose bool)int{
 r:=newRow()
 r.P[0].B=42
 r.P[1].B=42
 `
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"sibling", "p:=&r.P[1];r.P[0].B++;p.A=p.B;return p.A", false},
		{"last use", "p:=&r.P[1];p.A=p.B;r.P[1].A++;return r.P[1].A-1", false},
		{"owner replaced", "p:=&r.P[0];n:=p.B;r=newRow();return n+r.Tail", false},
		{"two loans", "p:=&r.P[0];q:=&r.P[1];leaf.Merge(p,q);return p.A", false},
		{"branch", "var p *leaf.Pair;if choose{p=&r.P[0]}else{p=&r.P[1]};r.Tail++;return p.B", false},
		{"branch end", "var p *leaf.Pair;if choose{p=&r.P[0]}else{p=&r.P[1]};n:=p.B;r.P[0].B++;return n", false},
		{"joined write", "var p *leaf.Pair;if choose{p=&r.P[0]}else{p=&r.P[1]};r.P[0].B++;return p.B", true},
		{"whole store", "p:=&r.P[1];*r=row{};return p.B", true},
		{"overlap", "p:=&r.P[1];r.P[1].B++;return p.B", true},
		{"after replacement", "p:=&r.P[1];r=newRow();return p.B+r.Tail", true},
		{"call overlap", "p:=&r.P[1];leaf.Update(p,&r.P[1].B);return p.A", true},
		{"send", "p:=&r.P[0];c:=make(chan *leaf.Pair,1);c<-p;return 42", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", projectedLeaf)
			write(t, dir, "main.go", start+tc.body+`}
func main(){println(use(true),use(false))}`)
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "42 42\n")
			}
		})
	}
}

func TestJoinedStackRegion(t *testing.T) {
	const start = `package main
import "example.org/check/leaf"
type block struct{ A,B leaf.Pair; Tail [2]int }
//go:noinline
func get(flag bool) int {
 var r block
 r.A.A=40
 r.B.A=41
 r.Tail[0]=1
 r.Tail[1]=2
`
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"field", "var p *leaf.Pair;if flag{p=&r.A}else{p=&r.B};r.Tail[0]++;p.A++;return p.A", false},
		{"array", "var p *int;if flag{p=&r.Tail[0]}else{p=&r.Tail[1]};r.A.B++;*p+=40;return *p", false},
		{"whole", "a:=r.A;b:=r.B;var p *leaf.Pair;if flag{p=&a}else{p=&b};p.A++;return p.A", false},
		{"inner", "var p *int;if flag{p=&r.A.A}else{p=&r.B.A};r.A.B++;*p++;return *p", false},
		{"end", "p:=&r.A;if !flag{p=&r.B};n:=p.A;r=block{};return n+1", false},
		{"selection", "p:=&r.A;for i:=range 2{if !flag{p=&r.B};if i==0{continue};p.A++};return p.A", false},
		{"before", "r.A.Add(&r.Tail[0]);leaf.Update(&r.B,&r.Tail[0]);p:=&r.A;if !flag{p=&r.B};return p.A", false},
		{"after", "p:=&r.A;if !flag{p=&r.B};n:=p.A;r.A.Add(&r.Tail[0]);return n+1", false},
		{"prior loan", "q:=&r.A;q.A++;p:=&r.B;if flag{p=&r.A};if !flag{p.A++};return p.A", false},
		{"later loan", "p:=&r.A;if !flag{p=&r.B};n:=p.A;q:=&r.A;q.A++;return n+1", false},
		{"live sibling", "q:=&r.Tail[0];p:=&r.A;if !flag{p=&r.B};*q++;return p.A+*q-1", false},
		{"loop loan", "for i:=range r.Tail{q:=&r.Tail[i];*q++};p:=&r.Tail[0];if !flag{p=&r.Tail[1]};return *p+39", false},
		{"old alias", "q:=&r.A;p:=&r.B;if flag{p=&r.A};p.A++;return q.A", true},
		{"loop overlap", "q:=&r.Tail[1];for i:=range r.Tail{p:=&r.Tail[0];if flag{p=&r.Tail[i]};*p++};return *q", true},
		{"variable", "p:=&r.A.A;for i:=range r.Tail{if flag{p=&r.Tail[i]}else{p=&r.B.A};r.A.B++};if flag{return *p+39};return *p+1", false},
		{"range", "sum:=0;for i:=range r.Tail{var p *int;if flag{p=&r.Tail[i]}else{p=&r.Tail[1]};sum+=*p};return sum+38", false},
		{"variable conflict", "p:=&r.A.A;for i:=range r.Tail{p=&r.Tail[i];r.Tail[0]++;*p++};return *p", true},
		{"variable out of bounds", "p:=&r.A.A;for i:=range 3{p=&r.Tail[i]};return *p", true},
		{"unstable", "p:=&r.A.A;for i:=range r.Tail{i++;p=&r.Tail[i]};return *p", true},
		{"possible overlap", "p:=&r.A.A;if !flag{p=&r.B.A};leaf.Update(&r.B,&r.Tail[0]);return *p+1", true},
		{"arguments overlap", "p:=&r.A;if !flag{p=&r.B};leaf.Adjust(&r.Tail,&r.Tail[0]);return p.A+1", true},
		{"same call", "p:=&r.A;if flag{p=&r.B};r.B.Add(&r.Tail[1]);return p.A", true},
		{"scope", "var p *leaf.Pair;if flag{a:=r.A;p=&a}else{p=&r.B};return p.A", true},
		{"same", "var p *leaf.Pair;if flag{p=&r.A}else{p=&r.B};r.A.B++;return p.A", true},
		{"root", "p:=&r.A;if flag{p=&r.B};r=block{};return p.A", true},
		{"index", "p:=&r.Tail[0];if flag{p=&r.Tail[1]};r.Tail[0]++;return *p", true},
		{"alias", "p:=&r.A;if flag{p=&r.B};q:=&r.A;q.A++;return p.A", true},
		{"reassigned alias", "p:=&r.A;if flag{p=&r.B};q:=&r.A;if !flag{q=&r.B};leaf.Merge(p,q);return p.A", true},
		{"hidden", "p:=&r.A;if flag{p=&r.B};f:=func(){r.A.A++};f();return p.A", true},
		{"missing", "var p *leaf.Pair;if flag{p=&r.A}else if r.B.A==0{p=&r.B};return p.A", true},
		{"defer", "p:=&r.A;if flag{p=&r.B};defer leaf.Update(p,&r.Tail[0]);return p.A", true},
		{"escape", "p:=&r.A;if flag{p=&r.B};c:=make(chan *leaf.Pair,1);c<-p;return 0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", projectedLeaf)
			write(t, dir, "main.go", start+tc.body+`}
func main(){println(get(true),get(false))}`)
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "41 42\n")
			}
		})
	}
}
