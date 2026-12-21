// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A callee may use a fresh owner as a temporary key. The final lookup
// and the caller's sentinel check different generations of the table.
func TestBorrowedMapTemporaryKey(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
func Store(p *int,m map[*int]int){m[p]+=*p}
func Fresh()*int{return new(int)}
`)
	write(t, d, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Run(m map[*int]int, flag bool)int{
 a:=m
 p:=leaf.Fresh()
 *p=42
 if a[p]!=0{return -1}
 leaf.Store(p,a)
 result:=m[p]
 if flag{delete(a,p);return result}
 clear(m)
 return result
}
func Fill(m map[*int]int){
 for i:=0;i<64;i++{
  p:=new(int)
  m[p]++
  if m[p]!=1{println("stale")}
  delete(m,p)
 }
}
`)
	write(t, d, "main.go", `package main
import "example.org/check/relay"
func main(){
 q:=new(int)
 m:=map[*int]int{q:17}
 relay.Fill(m)
 v:=relay.Run(m,true)
 println(v,len(m),m[q])
 v=relay.Run(m,false)
 println(v,len(m),m[q])
}`)
	checkProfiles(t, d, "42 1 17\n42 0 0\n")
}

func TestBorrowedMapTemporaryKeyReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing", "m[p]++"},
		{"wrong table", "m[p]=1;delete(n,p)"},
		{"wrong key", "m[p]=1;delete(m,nil)"},
		{"early exit", "m[p]=1;if flag{return};clear(m)"},
		{"after removal", "save(m,p);delete(m,p);save(m,p)"},
		{"alias", "a:=m;a[p]=1;if flag{delete(m,p)}"},
		{"deferred store", "defer save(m,p);clear(m)"},
		{"multiple tables", "m[p]=1;n[p]=2;delete(m,p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", `package leaf
func save(m map[*int]int,p *int){m[p]++}
func Run(m,n map[*int]int, flag bool){
 p:=new(int)
 `+tc.body+`
}`)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){m:=make(map[*int]int);n:=make(map[*int]int);leaf.Run(m,n,true);println(len(m),len(n))}`)
			rejectProfilesWith(t, d, "must outlive its map")
		})
	}
}

// The only direct use of p after initialization is the call to Save.
// Its address remains a live identity until the younger map is cleared.
func TestRetainedKeyLastUse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Fresh()*int{return new(int)}
func Save(m map[*int]int,p *int){m[p]=*p}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p:=leaf.Fresh()
 *p=17
 m:=make(map[*int]int)
 leaf.Save(m,p)
 q:=leaf.Fresh()
 if len(m)==1 && m[q]==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
