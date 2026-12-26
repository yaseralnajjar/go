// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A new iteration can reuse an earlier address. The next lookup must
// never observe an entry from that earlier generation.
func TestShortMapKey(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"delete", "m[p]=1;delete(m,p)"},
		{"clear", "m[p]=2;clear(m)"},
		{"branch", "if flag{m[p]=1;delete(m,p)}"},
		{"join", "m[p]=1;if flag{delete(m,p)}else{clear(m)}"},
		{"imported writer", "leaf.Save(m,p);delete(m,p)"},
		{"reinsert", "m[p]++;clear(m);m[p]++;delete(m,p)"},
		{"nested", "n:=make(map[*int]int);n[p]=42;m[p]=n[p];delete(m,p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Save(m map[*int]int,p *int){m[p]=42}
func New()*int{return new(int)}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func use(flag bool){
 m:=make(map[*int]int)
 for i:=0;i<128;i++{
  p:=leaf.New()
  if m[p]!=0{println("stale");return}
  `+tc.body+`
  if len(m)!=0{println("wrong");return}
 }
 println("ok")
}
func main(){use(true);use(false)}`)
			checkProfiles(t, dir, "ok\nok\n")
		})
	}
}

func TestShortMapKeyReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"conditional", "m[p]=42;if flag{delete(m,p)}"},
		{"early return", "m[p]=1;if flag{return};clear(m)"},
		{"backedge", "m[p]++;if flag{continue};delete(m,p)"},
		{"break", "m[p]+=1;if flag{break};clear(m)"},
		{"wrong key", "m[p]=1;delete(m,q)"},
		{"wrong table", "m[p]=1;delete(n,p)"},
		{"wrong clear", "m[p]=1;clear(n)"},
		{"before", "delete(m,p);m[p]=1"},
		{"reinsert", "m[p]=1;delete(m,p);m[p]=2"},
		{"helper", "clear(m);save(m,p)"},
		{"other map", "m[p]=1;n[p]=2;delete(m,p)"},
		{"new generation", "if flag{clear(m)};save(m,p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func save(m map[*int]int,p *int){m[p]++}
func use(flag bool){
 q:=new(int)
 m:=make(map[*int]int)
 n:=map[*int]int{q:42}
 for i:=0;i<2;i++{
  p:=new(int)
  `+tc.body+`
 }
 println(len(m)+len(n))
}
func main(){use(true);use(false)}`)
			rejectProfilesWith(t, dir, "must outlive its map")
		})
	}
}
