// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The first two allocations are the old record. A staged field is
// released before those allocations on unwind, and after them on
// success. Clearing a slot creates no obligation of its own.
func TestRecordStoreCleanup(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"commit", "if take{z=Row{leaf.New(3),leaf.New(4)}}", "1 2 3 4 -1 -2 -4 -3 write"},
		{"clear", "if take{z=Row{}}", "1 2 -1 -2 write"},
		{"partial", "if take{z=Row{leaf.New(3),fail()}}", "1 2 3 4 -4 -3 -2 -1 write"},
		{"empty rollback", "z.a,z.b=nil,fail()", "1 2 3 -3 -2 -1 write"},
		{"rebind", "if take{z.a=nil};z.a=leaf.New(3);if z.a[0]+z.b[0]!=5{println(0)}", "1 2 -1 3 -2 -3 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Row struct{a,b *leaf.Page}
func fail()*leaf.Page{
 p:=leaf.New(9)
 if p[0]==9{panic(1)}
 return p
}
func run(take bool){
 z:=Row{leaf.New(1),leaf.New(2)}
 if !take{z.a=fail()}
 `+tc.body+`
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 run(true)
 println("pass")
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestRecordJoinRelease(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"survivors", `for range 3{a,b=b,a}
 if a.data[0]==2 && b.data[0]==1{println("pass")}`, "1 2 write -1 -2"},
		{"move and refill", `if take{a,b=b,Row{checked(3)}}
 if a.data[0]==2 && b.data[0]==3{println("pass")}`, "1 2 3 -1 write -3 -2"},
		{"partial", `if take{a,b=Row{checked(3)},Row{checked(9)}}`, "1 2 3 4 -4 -3 -2 -1 write"},
		{"nested pointers", `type Node struct{ next *Node; page *leaf.Page }
 p,q:=&Node{next:&Node{page:checked(3)}},&Node{next:&Node{page:checked(4)}}
 if take {p,q=q,p}
 if p.next.page[0]==4 && q.next.page[0]==3{println("pass")}`, "1 2 3 4 write -3 -4 -2 -1"},
		{"panic after pointer swap", `type Node struct{ next *Node; page *leaf.Page }
 p,q:=&Node{next:&Node{page:checked(3)}},&Node{next:&Node{page:checked(4)}}
 if take {p.next,q.next=q.next,p.next}
 if p.next.page[0]==4 && q.next.page[0]==3{panic(1)}`, "1 2 3 4 -3 -4 -2 -1 write"},
		{"after rotation", `for i:=range 2{a,b=b,Row{checked(3+6*i)}}`, "1 2 3 -1 4 -4 -3 -2 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Row struct{data *leaf.Page}
func checked(n int)*leaf.Page{
 p:=leaf.New(n)
 if p[0]==9{panic(1)}
 return p
}
func work(take bool){
 a,b:=Row{checked(1)},Row{checked(2)}
 _=a.data[0]+b.data[0]
 `+tc.body+`
}
func main(){defer func(){if recover()!=nil{println("pass")}}();work(true)}`)
			checkProfiles(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}
