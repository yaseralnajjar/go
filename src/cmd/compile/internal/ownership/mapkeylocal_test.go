// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLocalIdentityMap(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"new", `p:=new(int);m:=map[*int]int{p:1};println(len(m))`, "1\n"},
		{"literal", `p:=fresh();m:=map[*int]int{p:1};println(len(m))`, "1\n"},
		{"address identity", `p:=fresh();q:=fresh();m:=map[*int]int{p:40,q:2}
 *p=1;*q=1;m[p]+=m[q];delete(m,q);v,ok:=m[p];println(v,ok,len(m))`, "42 true 1\n"},
		{"clear and reuse", `p:=fresh();m:=map[*int]int{p:42}
 clear(m);m[p]++;if v,ok:=m[p];ok{println(v)}`, "1\n"},
		{"nested tables", `p:=fresh();m:=map[*int]int{p:10}
 for i:=0;i<5;i++{
 q:=fresh();n:=map[*int]int{q:1,p:7}
 if i==0{continue}
 if i==4{break}
 m[p]+=n[p]+n[q]
 }
 println(m[p])`, "34\n"},
		{"early return", `p:=fresh();m:=map[*int]int{p:7}
 if m[p]!=0{println(m[p]);return}
 println(0)`, "7\n"},
		{"growth", `a:=fresh();b:=fresh();c:=fresh();d:=fresh();e:=fresh()
 f:=fresh();g:=fresh();h:=fresh();i:=fresh()
 m:=map[*int]int{a:1,b:2,c:3,d:4,e:5,f:6,g:7,h:8,i:9}
 delete(m,f);println(len(m),m[i],m[a],m[f])`, "8 9 1 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func fresh()*int{return new(int)}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestLocalIdentityForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Store(m map[*int]int,p *int){m[p]+=42}
func Forward(m map[*int]int,p *int){Store(m,p)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func fresh()*int{return new(int)}
func main(){p:=fresh();m:=make(map[*int]int);leaf.Forward(m,p);println(m[p])}`)
	checkProfiles(t, dir, "42\n")
}

func TestLocalIdentityReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short new", `m:=make(map[*int]int);p:=new(int);m[p]=1;println(len(m))`},
		{"query then store", `m:=make(map[*int]int);p:=new(int);if m[p]==0{m[p]++}`},
		{"query then helper", `m:=make(map[*int]int);p:=fresh();delete(m,p);save(m,p)`},
		{"borrowed query then store", `p:=new(int);if outer[p]==0{outer[p]=1}`},
		{"short block", `m:=make(map[*int]int);{p:=fresh();m[p]=1};println(len(m))`},
		{"short loop", `m:=make(map[*int]int);for i:=0;i<3;i++{p:=fresh();save(m,p)};println(len(m))`},
		{"rebind", `p:=fresh();m:=map[*int]int{p:1};p=fresh();println(m[p])`},
		{"transfer", `p:=fresh();m:=map[*int]int{p:1};n:=make(map[int]*int);n[0]=p;delete(n,0);println(len(m))`},
		{"conditional transfer", `p:=fresh();m:=map[*int]int{p:1};if *p==0{n:=make(map[int]*int);n[0]=p;delete(n,0)};println(len(m))`},
		{"caller table", `p:=fresh();save(outer,p)`},
		{"explicit clear", `m:=make(map[*int]int);p:=fresh();m[p]=1;clear(m);m[p]=2`},
		{"alias", `p:=fresh();m:=map[*int]int{p:1};q:=p;*q=2;println(m[q],*p)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func fresh()*int{return new(int)}
func save(m map[*int]int,p *int){m[p]=1}
func use(outer map[*int]int){`+tc.body+`}
func main(){m:=make(map[*int]int);use(m)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Only the final callee puts the address in a table. The allocation
// site can precede that callee in source order or live in another package.
func TestLocalIdentityStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Save(m map[*int]int,p *int){m[p]=*p}
func Local(p *int){m:=map[*int]int{p:42};println(m[p])}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p:=new(int)
 *p=7
 m:=make(map[*int]int)
 forward(p,m)
 println(len(m))
 q:=new(int)
 indirect(q)
 r:=new(int)
 leaf.Local(r)
}
func forward(p *int,m map[*int]int){leaf.Save(m,p)}
func indirect(p *int){save(p)}
func save(p *int){m:=map[*int]int{p:41};println(m[p])}
`)
	checkProfiles(t, dir, "1\n41\n42\n")
}

// A query or deletion cannot cause the map to retain its operand. Its
// lifetime need only cover that access, even in a helper with a borrowed
// table. An insertion through either path has the longer requirement.
func TestLocalIdentityQuery(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"lookup", `p:=fresh();if _,ok:=m[p];!ok{println("ok")}`},
		{"delete", `p:=new(int);delete(m,p);if len(m)==1{println("ok")}`},
		{"nested", `for i:=0;i<12;i++ {p:=new(int);if m[p]!=0{return};delete(m,p)};println("ok")`},
	} {
		for _, borrowed := range []bool{false, true} {
			name := tc.name
			prefix, body := "", tc.body
			if borrowed {
				name += "/borrowed"
				prefix = "func query(m map[*int]int){" + body + "}"
				body = "query(m)"
			}
			t.Run(name, func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "main.go", `package main
func fresh()*int{return new(int)}
`+prefix+`
func main(){q:=new(int);m:=map[*int]int{q:42};`+body+`}`)
				checkProfiles(t, dir, "ok\n")
			})
		}
	}
}
