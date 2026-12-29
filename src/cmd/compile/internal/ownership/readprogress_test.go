// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestImportedReadProgress(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"pointer", `s:=new(leaf.Cursor);s.N=2;n,e:=io.ReadFull(s,b);if n!=2||e!=io.ErrUnexpectedEOF||b[0]!=2||b[1]!=1{return}`},
		{"value", `n,e:=io.ReadFull(leaf.Source(42),b);if n!=3||e!=nil||b[2]!=42{return}`},
		{"slot", `var r io.Reader=leaf.Source(0);n,e:=io.ReadAtLeast(r,b,1);if n!=0||e!=io.EOF{return}`},
		{"copy", `n,e:=io.ReadAtLeast(leaf.Bytes(0),b,3);if n!=3||e!=nil||b[0]!='a'||b[1]!='b'||b[2]!='a'{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/read.go", "package leaf\n"+readerMethods+`
type Bytes int
func(Bytes)Read(p []byte)(int,error){return copy(p,"ab"),nil}`)
			write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){b:=make([]byte,3);`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectImportedReadProgress(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "return -1,nil"},
		{"unknown", "return int(r),nil"},
		{"only upper", "n:=int(r);if n>len(p){return 0,nil};return n,nil"},
		{"only lower", "n:=int(r);if n<0{return 0,nil};return n,nil"},
		{"capacity guard", "n:=int(r);if n<0||n>cap(p){return 0,nil};return n,nil"},
		{"reassigned", "n:=int(r);if n<0||n>len(p){return 0,nil};n++;return n,nil"},
		{"bad exit", "n:=int(r);if n<0||n>len(p){return n,nil};return 0,nil"},
		{"other count", "n:=int(r);m:=n+1;if n<0||m>len(p){return 0,nil};return n,nil"},
		{"branch", "n:=int(r);if len(p)>2{if n<0||n>len(p){return 0,nil}};return n,nil"},
		{"assigned", "k:=copy(p,\"a\");k=-1;return k,nil"},
		{"capacity", "return cap(p),nil"},
		{"other return", "if len(p)==1{return 1,nil};return -1,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/read.go", `package leaf
type R int
func(r R) Read(p []byte)(int,error){`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){b:=make([]byte,3);io.ReadFull(leaf.R(-1),b)}`)
			rejectProfiles(t, dir)
		})
	}
}

// These calls share the source declarations of io.ReadFull and
// io.ReadAtLeast. Both copies must use the right method and receiver,
// including the call that passes through both library functions.
func TestReadTemplateInstances(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/read.go", "package leaf\n"+readerMethods)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
type stamp int
func(s stamp)Read(p []byte)(int,error){return copy(p,"xy"),nil}
func main(){
	c:=new(leaf.Cursor);c.N=3
	var r io.Reader=c
	b:=make([]byte,3)
	for i:=range 3{
		n,e:=io.ReadFull(leaf.Source(42),b)
		if e!=nil||n!=3||b[2]!=42{return}
		n,e=io.ReadFull(r,b[:1])
		if e!=nil||n!=1||int(b[0])!=3-i{return}
		n,e=io.ReadFull(stamp(i),b)
		if n!=3||e!=nil||b[0]!='x'||b[1]!='y'||b[2]!='x'{return}
		n,e=io.ReadAtLeast(leaf.Other(1),b,1)
		if n!=0||e!=io.EOF{return}
	}
	n,e:=io.ReadFull(c,b)
	if e==io.EOF&&n==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectMixedReadInstances(t *testing.T) {
	for _, bad := range []string{
		`io.ReadFull(Bad(1),b)`,
		`var x io.Reader=Good(1);x=Bad(1);io.ReadFull(x,b)`,
		`var x io.Reader=Bad(1);x=Good(1);io.ReadFull(x,b)`,
		`f:=io.ReadFull;fp:=&f;(*fp)(Good(1),b)`,
	} {
		t.Run(bad, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type Good int
type Bad int
func(Good)Read(p []byte)(int,error){return 1,nil}
func(Bad)Read(p []byte)(int,error){return -1,nil}
func main(){b:=make([]byte,3);io.ReadFull(Good(1),b);`+bad+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// The callee may return early, report an error after delivering data,
// or fill a shorter slice. Only the count proves how far we can index.
func TestReadCountGuard(t *testing.T) {
	const source = `package main
import "io"
type stream int
func(stream)Read(p []byte)(int,error){return copy(p,"abcd"),io.EOF}
func fill(p []byte)(int,error){return io.ReadFull(stream(0),p)}
func check(p []byte)bool{`
	for _, tc := range []struct{ name, body string }{
		{"after early exit", `n,e:=fill(p);if e!=nil||n!=4{return false};return p[3]=='d'`},
		{"reversed", `n,e:=fill(p);if 4>n||e!=nil{return false};return p[3]=='d'`},
		{"reversed equality", `n,e:=fill(p);return e==nil&&4==n&&p[3]=='d'`},
		{"true edge", `n,e:=fill(p);if n>3 && e==nil{return p[3]=='d'};return false`},
		{"initializer", `if n,e:=fill(p);e==nil&&n>=4{return p[3]=='d'};return false`},
		{"short circuit", `n,e:=fill(p);return e==nil&&n==4&&p[3]=='d'`},
		{"second count", `n,e:=fill(p);if n<4{return false};n,e=io.ReadAtLeast(stream(0),p,5);return n==0&&e==io.ErrShortBuffer&&p[3]=='d'`},
		{"minimum", `n,e:=io.ReadAtLeast(stream(0),p,4);if n<=3||e!=nil{return false};return p[3]=='d'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", source+tc.body+`}
func main(){
	p:=make([]byte,4)
	if check(p[:0])||check(p[:3])||!check(p){return}
	println("ok")
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectReadCountGuard(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overwritten", `n,e:=fill(p);n=4;if n!=4||e!=nil{return false}`},
		{"initializer", `n,e:=fill(p);if n=4;n!=4||e!=nil{return false}`},
		{"wrong reversed edge", `n,e:=fill(p);if 4<=n||e!=nil{return false}`},
		{"wrong edge", `n,e:=fill(p);if n==4||e!=nil{return false}`},
		{"too small", `n,e:=fill(p);if n<3||e!=nil{return false}`},
		{"disjunction", `n,e:=fill(p);if n!=4&&e!=nil{return false}`},
		{"other header", `n,e:=fill(q);if n!=4||e!=nil{return false}`},
		{"changed header", `n,e:=fill(p);if n!=4||e!=nil{return false};p=p[:0]`},
		{"substituted count", `n,e:=other(p);if n!=4||e!=nil{return false}`},
		{"direct read", `n,e:=stream(0).Read(p);if n==0||e!=nil{return false};if p[0]==0{return false};if len(p)<4{return false}`},
		{"untaken guard", `if len(q)>1 {n,e:=fill(p);if n!=4||e!=nil{return false}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type stream int
func(stream)Read(p []byte)(int,error){return 1,nil}
func fill(p []byte)(int,error){return io.ReadFull(stream(0),p)}
func other(p []byte)(int,error){_,e:=fill(p);return 4,e}
func check(p,q []byte)bool{`+tc.body+`;return p[3]=='d'}
func main(){p:=make([]byte,0);q:=make([]byte,4);println(check(p,q))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A safe projection in the read loop does not imply that its caller
// receives the loop's actual count. Exercise both explicit exits.
func TestReadCountReturns(t *testing.T) {
	for _, tc := range []struct {
		name, early, late string
		valid             bool
	}{
		{"verified", "0", "n", true},
		{"forged early", "4", "n", false},
		{"forged late", "0", "4", false},
		{"capacity", "cap(p)", "n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type stream int
func(stream)Read(p []byte)(int,error){return 1,nil}
func read(r stream,p []byte,min int)(n int,e error){
	if len(p)<min{return `+tc.early+`,nil}
	for n<min && e==nil{
		var k int
		k,e=r.Read(p[n:])
		n+=k
	}
	return `+tc.late+`,e
}
func test(p []byte,min int)bool{
	n,e:=read(0,p,min)
	if e!=nil||n!=4{return false}
	return p[3]==0
}
func main(){p:=make([]byte,4);if !test(p[:0],4)&&!test(p[:1],1)&&test(p,4){println("ok")}}`)
			if tc.valid {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

// A result covers only the original nonempty argument and only until
// the next write to either binding. A count of one is invalid for an
// empty slice, even though it is safe in a ReadAtLeast loop.
func TestReadPrefixes(t *testing.T) {
	const pre = `package main
type stream int
func (stream) Read(b []byte)(int,error){return len(b),nil}
func (stream) One(b []byte)(int,error){return 1,nil}
func use(b []byte)int{return len(b)}
func bump(p *int){*p++}
`
	for _, tc := range []struct{ name, body string }{
		{"changed count", "n,_:=r.Read(b);n++;println(use(b[:n]))"},
		{"addressed count", "n,_:=r.Read(b);bump(&n);println(use(b[:n]))"},
		{"replaced count", "n,_:=r.Read(b);c:=make([]byte,33);n,_=r.Read(c);println(use(b[:n]))"},
		{"exchanged headers", "c:=make([]byte,3);n,_:=r.Read(b);b,c=c,b;println(use(b[:n]))"},
		{"other header", "c:=make([]byte,3);n,_:=r.Read(b);println(use(c[:n]))"},
		{"empty", "c:=make([]byte,0);n,_:=r.One(c);println(use(c[:n]))"},
		{"different lower", "n,_:=r.One(b);println(use(b[2:n]))"},
		{"limited cap", "n,_:=r.Read(b);println(use(b[:n:2]))"},
		{"range overwrite", "n,_:=r.Read(b);for n=range 7{};println(use(b[:n]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pre+"func main(){r:=stream(0);b:=make([]byte,4);_=b;"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
	dir := setup(t)
	write(t, dir, "main.go", pre+`func main(){
	r:=stream(1)
	b:=make([]byte,4)
	n,e:=r.Read(b)
	m,f:=r.One(b)
	println(use(b[:n]),e==nil,use(b[0:m]),f==nil)
}`)
	checkProfiles(t, dir, "4 true 1 true\n")
}

func TestReadCountRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
type R int
func(r R)Read(p []byte)(int,error){
 n:=int(r)
 if n<0||n>len(p){return 0,io.EOF}
 return n,nil
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){
 b:=make([]byte,3)
 n,e:=io.ReadFull(leaf.R(-1),b)
 if n!=0||e!=io.EOF{return}
 n,e=io.ReadFull(leaf.R(2),b)
 if n!=2||e!=io.ErrUnexpectedEOF{return}
 n,e=io.ReadFull(leaf.R(3),b)
 if n==3&&e==nil{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Reaching definitions may disagree on the actual count. They must
// agree on the buffer, and every edge must prove the required bounds.
func TestCountFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy", "n,_:=size(p);k:=n;n=-1;if k>=3{return int(p[2])};return len(p[:k])"},
		{"join", "n,_:=size(p);if odd{n,_=fill(p)};if n>=3{return int(p[2])};return len(p[:n])"},
		{"loop", "n,_:=size(p);for i:=0;i<3;i++{k:=n;if odd{k,_=fill(p)};n=k};if n>=3{return int(p[2])};return len(p[:n])"},
		{"suffix", "n,_:=size(p);k:=n;if odd{k,_=fill(p)};return len(p)-len(p[k:])"},
		{"short circuit", "n,_:=size(p);k:=n;if odd && k!=0 && p[0]==1{return k};return len(p[:k])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size(p []byte)(int,error){return len(p),nil}
func fill(p []byte)(int,error){return copy(p,"\x01\x02\x03"),nil}
func check(p []byte,odd bool)int{`+tc.body+`}
func main(){
	p:=make([]byte,3);p[0]=1;p[2]=3
	for i:=range 4{
		if check(p[:i],true)!=i || check(p[:i],false)!=i{return}
	}
	println("ok")
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectCountFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"mixed join", "n,_:=size(p);if odd{n,_=size(q)};if n!=0{return int(p[0])}"},
		{"copied join", "n,_:=size(p);k:=n;if odd{k,_=size(q)};return len(p[:k])"},
		{"hidden overwrite", "n,_:=size(p);k:=n;if odd{k++};if k>=1{return int(p[0])}"},
		{"loop exit", "n,_:=size(p);for i:=0;i<2;i++{if odd{n,_=size(q)}};return len(p[n:])"},
		{"loop entry", "n,_:=size(q);for i:=0;i<2;i++{if n>0{return int(p[0])};n,_=size(p)}"},
		{"range", "n,_:=size(p);for n=range 4{};return len(p[:n])"},
		{"address", "n,_:=size(p);k:=n;inc(&k);return len(p[:k])"},
		{"header change", "n,_:=size(p);k:=n;p=p[:0];if k>0{return int(p[0])}"},
		{"new generation", "n,_:=size(q);for i:=0;i<2;i++{b:=make([]byte,2-i);if i==0{n,_=size(b);continue};if n>=2{return int(b[1])}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size(p []byte)(int,error){return len(p),nil}
func inc(n *int){*n++}
func check(p,q []byte,odd bool)int{`+tc.body+`;return 0}
func main(){p:=make([]byte,0);q:=make([]byte,3);println(check(p,q,true))}`)
			rejectProfiles(t, dir)
		})
	}
}

// The two inequalities need not come from the same test or appear
// in the same order on different paths. Export the result to a caller
// that uses the prefix even on error.
func TestGuardedCountJoin(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/read.go", `package leaf
import "io"
func Limit(p []byte, m int, early bool)(int,error) {
 n:=m+1
 if early {
  if n>len(p){return 0,io.ErrShortBuffer}
  if n<0{return 0,io.ErrUnexpectedEOF}
 }else if n<0||n>len(p){return 0,io.ErrShortBuffer}
 return n,io.EOF
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func check(p []byte,m int,early bool)bool{
 n,e:=leaf.Limit(p,m,early)
 part:=p[:n]
 if m< -1||m>=len(p){return e!=nil&&len(part)==0}
 return e==io.EOF&&len(part)==m+1
}
func main(){
 p:=make([]byte,8)
 for i:= -2;i<=9;i++ {if !check(p,i,false)||!check(p,i,true){return}}
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}
