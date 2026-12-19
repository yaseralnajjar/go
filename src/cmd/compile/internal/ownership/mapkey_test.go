// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBorrowedMapKey(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"identity", `m:=map[*T]int{p:12}
 m[q]+=2
 println(m[p],m[q],len(m))
 delete(m,q)
 println(m[p])`, "12 2 2\n12\n14 14 1\n0\n"},
		{"set", `m:=make(map[*T]struct{})
 m[p]=struct{}{}
 m[q]=struct{}{}
 println(len(m))
 delete(m,p)
 println(len(m))`, "2\n1\n1\n0\n"},
		{"nil", `m:=make(map[*T]int)
 m[p]=1
 m[nil]=2
 println(m[p],m[nil])
 delete(m,nil)
 println(len(m))`, "1 2\n1\n1 2\n1\n"},
		{"present", `m:=map[*T]bool{p:false}
 if v,ok:=m[p];ok{println(v)}
 if _,ok:=m[q];ok{println(4)}`, "false\nfalse\n4\n"},
		{"values", `m:=map[*T]int{p:7,q:11}
 sum:=0
 for _,v:=range m{sum+=v}
 println(sum)
 clear(m)
 println(len(m))`, "18\n0\n11\n0\n"},
		{"clear loop", `m:=map[*T]int{p:7,q:11}
 for k:=range m{delete(m,k)}
 println(len(m))`, "0\n0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type T int
func fresh()*T{return new(T)}
func apply(p,q *T){`+tc.body+`}
func main(){a:=fresh();b:=fresh();apply(a,b);apply(a,a)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestBorrowedMapKeyReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"local", `a:=fresh();m:=map[*T]int{a:1};println(len(m))`},
		{"replace", `m:=map[*T]int{p:1};p=q;println(m[p])`},
		{"factory", `m:=make(map[*T]int);m[fresh()]=1;println(len(m))`},
		{"temporary", `m:=make(map[*T]int);m[new(T)]=1;println(len(m))`},
		{"delete", `m:=map[*T]int{p:1};delete(m,fresh())`},
		{"lookup", `m:=map[*T]int{p:1};println(m[fresh()])`},
		{"materialize key", `m:=map[*T]int{p:1};for k:=range m{println(*k)}`},
		{"stored pointer", `m:=map[*T]*T{p:q};println(len(m))`},
		{"mutating helper", `m:=map[*T]int{p:1};consume(m,q)`},
		{"zero size", `m:=make(map[*struct{}]int);m[nil]=1;println(len(m))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			helper := ""
			if tc.name == "mutating helper" {
				helper = "func consume(m map[*T]int,k *T){m[k]=2}"
			}
			write(t, dir, "main.go", `package main
type T int
func fresh()*T{return new(T)}
`+helper+`
func apply(p,q *T){`+tc.body+`}
func main(){a:=fresh();b:=fresh();apply(a,b)}`)
			rejectProfiles(t, dir)
		})
	}
}

// The ninth distinct key switches the index from packed entries to a
// directory. Read both sides of that boundary from a separate package.
func TestBorrowedMapKeyGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "index/index.go", `package index
func Sum(a,b,c,d,e,f,g,h,i,j *int) int {
 m:=map[*int]int{a:1,b:2,c:3,d:4,e:5,f:6,g:7,h:8,i:9,j:10}
 delete(m,b)
 m[j]+=2
 return len(m)+m[a]+m[b]+m[h]+m[i]+m[j]
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/index"
func fresh()*int{return new(int)}
func main(){
 a:=fresh();b:=fresh();c:=fresh();d:=fresh();e:=fresh()
 f:=fresh();g:=fresh();h:=fresh();i:=fresh();j:=fresh()
 println(index.Sum(a,b,c,d,e,f,g,h,i,j))
 println(index.Sum(a,b,c,d,e,f,g,h,i,b))
}`)
	checkProfiles(t, dir, "39\n31\n")
}

// The table is local to use. Both Read and Lookup borrow it. The
// query need not be one of the stored keys, or even a distinct pointer.
func TestBorrowedMapKeyCalls(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
type Key struct{N int}
func Lookup(m map[*Key]int,k *Key) int {
 if m==nil{return -1}
 v,ok:=m[k]
 if !ok{return -2}
 return v
}
func Sum(m map[*Key]int)int{
 n:=0
 for _,v:=range m{n+=v}
 return n
}
`)
	write(t, d, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Read(m map[*leaf.Key]int,k *leaf.Key)int {
 a:=m
 return leaf.Lookup(a,k)
}
func Both(m,n map[*leaf.Key]int) int {return leaf.Sum(m)+leaf.Sum(n)}
`)
	write(t, d, "main.go", `package main
import "example.org/check/leaf"
import "example.org/check/relay"
func fresh()*leaf.Key{return new(leaf.Key)}
func use(p,q,r *leaf.Key){
 m:=map[*leaf.Key]int{p:21,q:12,nil:9}
 println(relay.Read(m,p),relay.Read(m,q),relay.Read(m,r),relay.Both(m,m))
 n:=0
 for range m{n+=relay.Read(m,p)}
 delete(m,p)
 println(n,relay.Read(m,p),relay.Read(nil,p))
}
func main(){
 p:=fresh();q:=fresh();r:=fresh()
 use(p,q,r)
 use(p,p,q)
}`)
	checkProfiles(t, d, "21 12 -2 84\n63 -2 -1\n12 12 -2 42\n24 -2 -1\n")
}

func TestBorrowedMapKeyCallReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"write", "m[p]=2"},
		{"update", "m[p]++"},
		{"nil key", "m[nil]=1"},
		{"alias", "a:=m;a[p]+=1"},
		{"delete", "delete(m,p)"},
		{"clear", "clear(m)"},
		{"clear loop", "for k:=range m{delete(m,k)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", `package leaf
func Write(m map[*int]int,p *int){`+tc.body+`}
func Forward(m map[*int]int,p *int){Write(m,p)}
`)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func fresh()*int{return new(int)}
func main(){p:=fresh();m:=make(map[*int]int);leaf.Forward(m,p)}
`)
			rejectProfilesWith(t, d, "borrowed pointer-key map is read-only")
		})
	}
}
