// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestArrayIndexFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"correlated tuple", "i,j:=0,1;if n<0{i,j=1,0};x[i+j]=42;return x[1]"},
		{"arithmetic guard", "if n<0||n>=4{return 42};p:=&x[(n*2)>>2];*p=42;return x[0]+x[1]"},
		{"guarded parameter", "if n<0||len(x)<=n{return 42};p:=&x[n];*p=42;return x[n]"},
		{"split guard", "if n<0{return 42};i:=n;if i>=len(x){return 42};p:=&x[i];*p=42;return x[i]"},
		{"unsigned guard", "i:=uint(n);if i>=2{return 42};p:=&x[i];*p=42;return x[i]"},
		{"reflected load", "i:=n&1;x[i]=40;x[1-i]=2;return x[0]+x[1]"},
		{"reflected copy", "i:=n&1;j:=1-i;i=2;x[j]=40;return x[0]+x[1]+i"},
		{"reflected tuple", "i,j:=n&1,(n>>1)&1;k,l:=1-i,1-j;x[k]+=40;x[l]+=2;return x[0]+x[1]"},
		{"reflected unsigned", "var y [256]int;i:=uint8(n&255);y[255-i]=42;return y[255-i]"},
		{"later write", "i:=n&1;p:=&x[i];i=2;*p=40;return x[n&1]+i"},
		{"nested field", "var rows [2]pair;i:=n&1;p:=&rows[i];q:=&p.b;i=1-i;*q=42;return rows[n&1].b+rows[i].a"},
		{"reflect", "i:=n&1;p:=&x[i];i=1-i;*p=40;x[i]=2;return x[0]+x[1]"},
		{"copy before mutation", "i:=n&1;j:=i;i=2;x[j]=40;return x[n&1]+i"},
		{"branch", "i:=n;if n<0{i=0}else{i=1};x[i]=42;return x[0]+x[1]"},
		{"return", "i:=n&1;if n<0{i=2;return 40+i};x[i]=42;return x[n&1]"},
		{"switch", "i:=2;switch n{case 0:i=0;case 1:i=1;default:i=n&1};x[i]=42;return x[0]+x[1]"},
		{"overwrite", "i:=n;i=1;x[i]=42;return x[1]"},
		{"backedge", "i:=n&1;for range 42{x[i]++;i=1-i};return x[0]+x[1]"},
		{"reset", "i:=n;for range 42{i=n&1;x[i]++;i=2};return x[n&1]"},
		{"break", "i:=n&1;for range 42{if n<0{i=2;break};x[i]++};if n<0{return i+40};return x[n&1]"},
		{"swap", "i,j:=0,1;for range 42{x[i]++;i,j=j,i};return x[0]+x[1]"},
		{"read before store", "i:=n&1;x[i]=40;i,v:=2,x[i];return i+v"},
		{"width", "type cell uint8;i:=cell(n&1);x[i]=40;i=2;return x[n&1]+int(i)"},
		{"pointer", "var a [2][2]int;r:=&a[1];i:=n&1;p:=&r[i];q:=p;i=1-i;*q=40;r[i]=2;return a[1][0]+a[1][1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{a,b int}
func run(n int)int{var x [2]int;_=x;`+tc.body+`}
func main(){if run(-1)==42&&run(0)==42&&run(1)==42&&run(2)==42{println("ok")}}
`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestArrayIndexFlowReject(t *testing.T) {
	const bounds = "local pointer borrow requires a stable field or array element"
	for _, tc := range []struct{ name, body, want string }{
		{"diverging tuple", "i,j:=0,1;if n<0{i,j=1,1};p:=&x[i+j];println(*p)", bounds},
		{"signed wrap", "i:=int8(n&1);if n<0{i+=127};i++;p:=&x[i];println(*p)", bounds},
		{"unsigned wrap", "i:=uint8(n&1);if n<0{i-=1};p:=&x[i];println(*p)", bounds},
		{"stale guard", "if n<0||n>=2{return};n++;p:=&x[n];println(*p)", bounds},
		{"reflected guard", "if n<0{return};j:=1-n;if j>=2{return};p:=&x[j];println(*p)", bounds},
		{"guard alias", "if n<0||n>=2{return};p:=&x[n];q:=&x[n];update(p,q)", "overlapping exclusive borrows"},
		{"prior write", "i:=n&1;i=2;p:=&x[i];println(*p)", bounds},
		{"branch", "i:=n&1;if n==0{i=-1};p:=&x[i];println(*p)", bounds},
		{"initial", "i:=n;for range 3{p:=&x[i];println(*p);i=0}", bounds},
		{"backedge", "i:=0;for range 2{p:=&x[i];println(*p);i=2}", bounds},
		{"continue", "i:=0;for range 3{p:=&x[i];println(*p);i=2;if n<0{continue};i=1}", bounds},
		{"break", "i:=0;for range 3{if n<0{i=2;break};i=1};p:=&x[i];println(*p)", bounds},
		{"zero trips", "i:=2;for range n{i=0};p:=&x[i];println(*p)", bounds},
		{"swap", "i,j:=0,2;for range 2{p:=&x[i];println(*p);i,j=j,i}", bounds},
		{"signed", "i:=n&1;i=n%2;p:=&x[i];println(*p)", bounds},
		{"unknown reflection", "i:=n;i=1-i;p:=&x[i];println(*p)", bounds},
		{"reflected branch", "i:=n&1;if n==0{i=2};j:=1-i;p:=&x[j];println(*p)", bounds},
		{"reflected unsigned overflow", "i:=uint8(n&3);j:=1-i;p:=&x[j];println(*p)", bounds},
		{"reflected signed overflow", "var y [128]byte;i:=int8(n&255);j:=127-i;p:=&y[j];println(*p)", bounds},
		{"reflected wrong pivot", "i:=n&1;j:=2-i;p:=&x[j];println(*p)", bounds},
		{"reflected midpoint", "var y [3]int;i:=n&1;j:=2-i;p:=&y[i];q:=&y[j];update(p,q)", "overlapping exclusive borrows"},
		{"wrong pivot", "i:=n&1;i=2-i;p:=&x[i];println(*p)", bounds},
		{"increment", "i:=n&1;i++;p:=&x[i];println(*p)", bounds},
		{"copy after write", "i:=n&1;i=2;j:=i;p:=&x[j];println(*p)", bounds},
		{"length", "var a [3]int;i:=2;a[i]=1;p:=&x[i];i=1;println(*p,a[i])", bounds},
		{"escape", "i:=n&1;reset(&i);p:=&x[i];println(*p)", "expected a live owner or borrowed parameter"},
		{"capture", "i:=n&1;f:=func(){i=2};f();p:=&x[i];println(*p)", bounds},
		{"alias", "i:=n&1;p:=&x[i];i=1-i;q:=&x[i];update(p,q)", "overlapping exclusive borrows"},
		{"same index", "i:=n&1;p:=&x[i];q:=p;i=0;update(q,&x[i])", "overlapping exclusive borrows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func reset(i *int){*i=2}
func update(p,q *int){*p+=*q}
func run(n int){var x [2]int;_=x;`+tc.body+`}
func main(){run(-1)}
`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

func TestSliceEndpointFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"before store", "hi:=2;v:=p[1:hi];hi=3;return len(v)==1&&v[0]==2&&hi==3"},
		{"all endpoints", "lo,hi,limit:=1,2,3;v:=p[lo:hi:limit];lo,hi,limit=0,0,0;return len(v)==1&&v[0]==2&&cap(v)==2"},
		{"equal paths", "hi:=2;if n>0{hi=2};v:=p[:hi];hi=1;return len(v)==2&&hi==1"},
		{"different paths", "hi:=2;if n>0{hi=1};return len(p[:hi])==hi"},
		{"swap", "i,j:=1,2;i,j=j,i;return len(p[:i])==2&&len(p[:j])==1"},
		{"backedge", "hi:=1;sum:=0;for range 4{sum+=len(p[:hi]);hi=3-hi};return sum==6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(n int)bool{
	defer func(){recover()}()
	p:=[]byte{1,2,3}
	`+tc.body+`
}
func main(){if run(-1)&&run(1){println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// No call returns a count here. Each reaching value has to fit the
// header at the access, including when the branches give different sizes.
func TestLocalCountFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(short bool) {
	p:=[]byte{1,2,3,4}
	n:=4
	if short {n=2; p[1]=7}
	k:=n
	n=0
	println(len(p[1:k:k]),len(p[k:]),p[k-1],n)
	i:=1
	if !short {i=3}
	println(p[i],len(p[1:i+1]))
}
func main(){check(true); check(false)}`)
	checkProfiles(t, dir, "1 2 7 0\n7 1\n3 0 4 0\n4 3\n")
}

// The fault is observable. Proving the access safe on just the first
// path would change the result of recover on the second path.
func TestLocalCountFault(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short header", "p:=[]byte{1,2};if bad{p=p[:1]};n:=0;if bad{n=1};return int(p[n])"},
		{"negative", "p:=[]byte{1};n:=1;if bad{n=-1};return len(p[n:])+1"},
		{"past end", "p:=[]byte{1,2};n:=0;if bad{n=2};return int(p[n])"},
		{"low", "p:=[]byte{1,2};n:=2;if bad{n=0};return len(p[1:n:n])"},
		{"narrow sum", "p:=make([]byte,256);n:=uint8(1);if bad{n=255};return len(p[1:n+1])"},
		{"backedge", "p:=[]byte{1,2};n:=1;for range 2{k:=len(p[:n]);if bad{n=3};if k!=1{return 0}};return 1"},
		{"alias", "p:=[]byte{1};n:=1;if bad{inc(&n)};return len(p[:n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(p *int){*p++}
func run(bad bool)(r int){
	defer func(){if recover()!=nil{r=-1}}()
	`+tc.body+`
}
func main(){println(run(false),run(true))}`)
			checkProfiles(t, dir, "1 -1\n")
		})
	}
}

// An independent counter controls the fill loop. Every byte input
// reaches the reverse traversal, including zero trips and the last slot.
func TestArrayIndexCounters(t *testing.T) {
	for _, size := range []string{"63", "62"} {
		t.Run(size, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func main(){
 for k:=0;k<256;k++ {
  n:=uint8(k)
  var terms [`+size+`]uint8
  i:=0
  for n>=4 {
   terms[i]=n
   i++
   n-=4
  }
  for i>0 {
   i--
   n+=4
   if terms[i]!=n {return}
  }
  if int(n)!=k{return}
 }
 println("ok")
}`)
			if size == "63" {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

// The first invalid access is beyond the path budget. A proof over
// the enumerated prefix alone would incorrectly remove the check.
func TestArrayIndexWiden(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func count(n uint8) int {
 var a [129]byte
 i:=0
 for n>0 {
  a[i]=n
  n--
  i++
 }
 return int(a[0])
}
func main(){println(count(130))}
`)
	rejectProfiles(t, dir)
}
