// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Build the actual vendored upstream package as a separately imported
// module. No network connection or changes to the dependency are needed.
func TestScalarMethodASN1(t *testing.T) {
	dir := setup(t)
	const pkg = "golang.org/x/crypto/cryptobyte/asn1"
	source := filepath.Join(testenv.GOROOT(t), "src", "vendor", pkg)
	files, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, filepath.Join("crypto", "cryptobyte", "asn1", f.Name()), string(data))
	}
	write(t, dir, "crypto/go.mod", "module golang.org/x/crypto\ngo 1.27\n")
	write(t, dir, "go.mod", "module example.org/check\ngo 1.27\nrequire golang.org/x/crypto v0.0.0\nreplace golang.org/x/crypto => ./crypto\n")
	write(t, dir, "main.go", `package main
import tag "golang.org/x/crypto/cryptobyte/asn1"
func main(){
	for i:=range 256{
		v:=tag.Tag(i)
		if byte(v.Constructed())!=byte(i)|32 || byte(v.ContextSpecific())!=byte(i)|128 ||
			byte(v.ContextSpecific().Constructed())!=byte(i)|160 || tag.Tag.Constructed(v)!=v.Constructed() {return}
	}
	println("ok")
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("%v %v: %v %s", mode, flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("%v %v: %v %q", mode, flags, err, out)
			}
		}
	}
}

func TestScalarMethodCopyAndOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int8
type Flag bool
func(n N) Add(x N) N{n+=x;return n}
func(Flag) Yes() bool{return true}
func(_ N) Zero() N{return 0}
func recv(s *int) N { *s=*s*10+1;return 100 }
func arg(s *int) N { *s=*s*10+2;return 40 }
func main(){
	var s int
	if recv(&s).Add(arg(&s)).Add(arg(&s))!=-76 || s!=122{return}
	n:=N(100);if N.Add(n,40)!=-116 || n!=100{return}
	if N.Zero(n)!=0 || !Flag(false).Yes(){return}
	println("ok")
}`)
	compareOutputs(t, dir, "ok\n")
}

func TestScalarMethodInitializer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int
var calls int
func(n N) M()N{calls++;return n}
func f()N{return N(2).M()}
var X=N(1).M()
var Y=f()
func main(){
 if calls==2&&X==1&&Y==2{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestScalarMethodWorkerInitializer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int
func(n N) M()N{return n}
func f()N{return N(42).M()}
var X=f()
func main(){c:=make(chan N);go func(){c<-X}();println(<-c)}`)
	checkProfiles(t, dir, "42\n")
}

func TestScalarMethodStringSibling(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int
func(n N) M()N{return n}
func(n N) String()string{return "s"}
func main(){
	if N(1).M()==1 && N(2).String()=="s"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestScalarMethodRejections(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"receiver returned", "func(n *N) M()*N{return n};func main(){n:=N(0);_=n.M()}"},
		{"overlap", "func(n *N) M(p *N){*n+=*p};func main(){n:=N(0);n.M(&n)}"},
		{"overlap through helper", "func change(n *N){*n=7};func(n *N) M(p *N)N{change(n);return *p};func main(){n:=N(0);_=n.M(&n)}"},
		{"moved receiver", "func(n *N) M(){*n=1};func main(){p:=new(N);q:=p;c:=make(chan *N,1);c<-q;p.M()}"},
		{"uninitialized receiver", "func(n *N) M(){*n=1};func main(){var p *N;p.M()}"},
		{"method pointer value", "func(n *N) M(){*n=1};func main(){n:=N(0);f:=n.M;f()}"},
		{"argument returned", "func(n N) M(p *int)*int{return p};func main(){x:=1;_=N(0).M(&x)}"},
		{"generic receiver", "type G[T ~int] int;func(v G[T]) M()int{return int(v)};func main(){_=G[int](0).M()}"},
		{"method value", "func(n N) M()N{return n};func main(){n:=N(3);f:=n.M;_=f()}"},
		{"stored method expression", "func(n N) M()N{return n};func main(){f:=N.M;_=f(3)}"},
		{"pointer method expression", "func(n N) M()N{return n};func main(){n:=N(3);_=(*N).M(&n)}"},
		{"implicit dereference", "func(n N) M()N{return n};func main(){n:=N(3);p:=&n;_=p.M()}"},
		{"promoted wrapper", "func(n N) M()N{return n};type S struct{N};func main(){var s S;_=S.M(s)}"},
		{"moved receiver operand", "func(n N) M()N{return n};func main(){p:=new(N);q:=p;c:=make(chan *N,1);c<-q;_=(*p).M()}"},
		{"moved argument operand", "func(n N) M(x int)int{return x};func main(){p:=new(int);q:=p;c:=make(chan *int,1);c<-q;_=N(7).M(*p)}"},
		{"method initializer address", "func(n N) M()N{return n};var X=N(1).M();func main(){p:=&X;*p=3}"},
		{"interface method expression", "func(n N) M()N{return n};type I interface{M()N};func main(){_=I.M(N(3))}"},
		{"go method", "func(n N) M(){};func main(){n:=N(3);go n.M()}"},
		{"move in argument", "func(n N) M(x int)int{return x};func main(){p:=new(N);_=(*p).M(func()int{q:=p;return int(*q)}())}"},
		{"embedded pointer", "func(n N) M()N{return n};type S struct{*N};func main(){n:=N(1);s:=S{&n};_=s.M()}"},
		{"alias of generic", "type G[T ~int] int;type A=G[int];func(n G[T]) M()int{return int(n)};func main(){_=A(1).M()}"},
		{"unsupported sibling", "func(n N) M()N{return n};func(n N) Address()*N{return &n};func main(){_=N(1).M()}"},
		{"worker writes global", "func(n N) M()N{return n};func f()N{return N(1).M()};var X=f();func main(){c:=make(chan N);go func(){X++;c<-X}();<-c}"},
		{"suspend in method", "func(n N) M(c chan int)int{c<-int(n);return int(n)};func main(){c:=make(chan int);_=N(1).M(c)}"},
		{"recursive method", "func(n N) M()N{if n==0{return 0};return (n-1).M()};func main(){_=N(32).M()}"},
		{"deferred method", "func(n N) M(){};func main(){n:=N(3);defer n.M()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\ntype N int\n"+tc.body)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("ownership %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestScalarMethodPackageIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "a/a.go", `package a
type T uint8
func(t T) Value()uint8{return uint8(t)+1}
func Value()uint8{return 41}
`)
	write(t, dir, "b/b.go", `package b
type T uint8
func(t T) Value()uint8{return uint8(t)+2}
`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/a"
func Get()a.T{return 8}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/a";"example.org/check/b";"example.org/check/bridge")
func main(){if a.Value()+bridge.Get().Value()+b.T(1).Value()==53{println("ok")}}
`)
	compareOutputs(t, dir, "ok\n")
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){if bridge.Get().Value()==9{println("ok")}}
`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "direct checked value or pointer receiver") {
		t.Fatalf("transitive method: %v %s", err, out)
	}
}

// Ordinary Go can read a variable receiver after evaluating a call in
// another operand. Compare the complete result in each optimization mode.
func TestScalarMethodOperandOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int8
type Alias=N
func(n N) Pick(v int)int{return int(n)*10+v}
func bump(n *N)int{*n=7;return 3}
func(n N) Wide()int64{return int64(n)}
func(n N) Stack(a int8,b uint16,c int32,d int64,e uint,f int8,g uint32,h int,i int8,j int64,k uint16)int64{
	return int64(n)+int64(a)+int64(b)+int64(c)+d+int64(e)+int64(f)+int64(g)+int64(h)+int64(i)+j+int64(k)
}
func main(){n:=N(2);one:=N(1);if (N(127)+one).Wide()!=-128 || Alias(2).Stack(-1,2,-3,4,5,-6,7,8,-9,10,11)!=30{return}
	if n.Pick(bump(&n))==73{println("late")}else{println("early")}}
`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		var want string
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("build %v %v: %v %s", mode, flags, err, out)
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || string(out) != "late\n" && string(out) != "early\n" {
				t.Fatalf("run %v %v: %v %s", mode, flags, err, out)
			}
			if len(mode) == 0 {
				want = string(out)
			} else if string(out) != want {
				t.Fatalf("order %v: %q, ordinary %q", flags, out, want)
			}
		}
	}
}

func TestMethodBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int
type Pair struct{A,B N}
func(n *N) Set(v N){*n=v}
func(n *N) Add(v *N){*n+=*v}
func(n *N) Sum(v *N)N{return *n+*v}
func(n N) Read(v *int)int{return *v+int(n)}
func(p *Pair) Shift(x N)N{p.A+=x;p.B++;return p.A}
func(p *Pair) Fill(s []int){if len(s)>0{s[0]=int(p.A+p.B)}}
func main(){
	var p Pair
	p.A.Set(4)
	p.B.Set(5)
	p.A.Add(&p.B)
	if p.A.Sum(&p.A)!=18{return}
	if (*Pair).Shift(&p,1)!=10{return}
	s:=make([]int,1)
	p.Fill(s)
	if p.A.Read(&s[0])!=26{return}
	q:=new(Pair)
	if q.Shift(9)==9 && q.B==1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestImportedMethodBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type N int
func(n *N) Sum(v *N)N{return *n+*v}
func(n *N) Add(v *N){*n+=*v}
func(n N) Value()int{return int(n)}
func(n *N) Reset(){*n=0}
func(n N) Read(x *int) int{return int(n)+*x}`)
	const header = `package main
import "example.org/check/leaf"
func main(){
	var x,y leaf.N
	x=3;y=4
`
	write(t, dir, "main.go", header+`
	x.Add(&y)
	if x.Sum(&x)!=14 || x.Value()!=7{return}
	y.Reset()
	n:=8
	if y.Read(&n)==8 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", header+"x.Add(&x);_=y}")
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected alias rejection: %v %s", err, out)
	}
}

func TestMethodResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Pixel struct{Y uint8}
func (p Pixel) RGBA()(r,g,b,a uint32){r=uint32(p.Y)*257;p.Y=0;return r,r,r,65535}
func (p *Pixel) Set(v uint8)(uint8,bool){old:=p.Y;p.Y=v;return old,old!=v}
type Vec [2]int
func (v Vec) Swap()(int,int){v[0],v[1]=v[1],v[0];return v[0],v[1]}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func pair(v uint8)(uint8,bool){
	p:=new(leaf.Pixel)
	return p.Set(v)
}
func main(){
	p:=leaf.Pixel{Y:17}
	r,g,b,a:=p.RGBA()
	if p.Y!=17 || r!=0x1111 || g!=r || b!=r || a!=65535{return}
	r,g,b,a=(leaf.Pixel{Y:255}).RGBA()
	if r!=65535 || g!=r || b!=r || a!=r{return}
	v:=leaf.Vec{2,5}
	x,y:=leaf.Vec.Swap(v)
	if x!=5 || y!=2 || v[0]!=2{return}
	n,changed:=p.Set(12)
	if n!=17 || p.Y!=12 || !changed{return}
	n,changed=pair(3)
	if n==0 && changed {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const loanMethods = `package leaf
type N int
func (n *N) Add(p *N) { *n += *p }
func (n N) Put(b []byte) { if len(b)>0 { b[0]=byte(n) } }
func (n N) Merge(a,b []byte) { if len(a)>0&&len(b)>0 { a[0]=b[0]+byte(n) } }
func (n N) Value(p *N)N { return *p+n }
`

func TestMethodView(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained view", `a:=make([]byte,8); a=append(a,1); b:=a[3:]; a=append(a,9); n.Put(b); if a[3]!=7||b[0]!=7{return}`},
		{"moved allocation", `a:=make([]byte,8); a=append(a,1); b:=a[3:]; a=append(a,a...); n.Put(b); if a[3]!=0||b[0]!=7{return}`},
		{"stack view after growth", `a:=make([]byte,8); b:=a[3:]; a=append(a,9); n.Put(b); if a[3]!=0||b[0]!=7{return}`},
		{"array", `var a [8]byte; b:=a[:]; n.Put(b); if a[0]!=7{return}`},
		{"disjoint", `var a [8]byte; x:=a[:4:4]; y:=a[4:]; n.Put(y); n.Merge(x,y); if a[0]!=14{return}`},
		{"slice", `a:=make([]byte,8); b:=a[3:]; n.Put(b); if a[3]!=7{return}`},
		{"pointer", `x:=leaf.N(6); p:=&x; n.Add(p); if n!=13||x!=6{return}`},
		{"read", `p:=new(leaf.N(6)); q:=p; if n.Value(q)!=13||*p!=6{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", loanMethods)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){n:=leaf.N(7);`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}
func TestMethodViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same", `var a [8]byte; b:=a[:]; n.Merge(b,b)`},
		{"overlap", `var a [8]byte; b:=a[:4]; n.Merge(b,a[3:])`},
		{"receiver", `p:=&n; n.Add(p)`},
		{"overlap after append", `a:=make([]byte,8); a=append(a,1); b:=a[3:]; a=append(a,9); n.Merge(b,a[3:])`},
		{"defer", `var a [8]byte; b:=a[:]; defer n.Put(b)`},
		{"go", `var a [8]byte; b:=a[:]; go n.Put(b)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", loanMethods)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){n:=leaf.N(7);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestMarkerMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type tag struct{}
var Default tag
func(tag) Label()string{return "answer"}`)
	write(t, dir, "main.go", `package main
import "encoding/binary"
import "example.org/check/leaf"
type marker struct{}
func (marker) Key() string {return "ok"}
func main(){
 var m marker
 if binary.LittleEndian.String()=="LittleEndian" && binary.BigEndian.GoString()=="binary.BigEndian" &&
 binary.NativeEndian.String()=="NativeEndian" && leaf.Default.Label()=="answer" {println(m.Key())}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMarkerMethodReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"owned", `b:=make([]byte,1);return string(b)`},
		{"call", `return helper()`},
		{"effects", `println(1);return "ok"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
type tag struct{}
var Default tag
func helper()string{return "ok"}
func(tag) Label()string{`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Default.Label())}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "unsupported function declaration") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want method rejection: %v %s", err, out)
			}
		})
	}
}
