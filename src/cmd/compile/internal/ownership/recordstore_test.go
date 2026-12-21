// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const storeTypes = tree + `
type Row struct{ p *int; n int }
type Batch struct{ rows [12]Row; flag int }
`

func TestRecordStore(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"join", `var z Row
if take{z=Row{cell(1),3}}else{z=Row{cell(4),2}}
return *z.p+z.n`, "4 6\n"},
		{"old values", `z:=Row{cell(4),1}
for i:=range 6 {z=Row{cell(*z.p+1),*z.p+i}}
return *z.p+z.n`, "24 24\n"},
		{"sparse backedge", `z:=Batch{rows:[12]Row{7:{cell(3),0}}}
for i:=range 6 {
 z=Batch{rows:[12]Row{7:{cell(i),i}}}
 if z.flag!=0{return -1}
 z.flag=1
}
return *z.rows[7].p+z.rows[7].n`, "10 10\n"},
		{"indirect", `z:=&Row{cell(1),1}
for i:=range 6{*z=Row{cell(*z.p+1),i}}
return *z.p+z.n`, "12 12\n"},
		{"empty slot", `var p *int
p=cell(4)
if take{p=nil}
if p==nil{return 2}
return *p`, "2 4\n"},
		{"clear and transfer", `p,q:=cell(5),cell(8)
p,q=nil,p
p=cell(1)
return *p+*q`, "6 6\n"},
		{"deferred generation", `p:=cell(3)
defer add(p)
p=nil
p=cell(5)
return *p`, "5 5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", storeTypes+`
func run(take bool)int{`+tc.body+`}
func main(){println(run(true),run(false))}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordStoreReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"omitted owner", "z:=Row{cell(2),1};if take{z=Row{}};add(z.p)"},
		{"aliased element", "z:=Row{cell(2),1};q:=z.p;if take{z=Row{cell(4),2}};add(q);add(z.p)"},
		{"partial subtree", "z:=node{left:&node{data:cell(2)}};if take{z=node{}};add(z.left.data)"},
		{"shared source", "p:=cell(2);if take{p=nil};q:=p;add(q)"},
		{"late capture", "p:=cell(3);defer func(){add(p)}();p=nil"},
		{"lost on continue", "p:=cell(2);for range 3{add(p);if take{p=nil;continue}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", storeTypes+`
func run(take bool){`+tc.body+`}
func main(){run(true)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}
