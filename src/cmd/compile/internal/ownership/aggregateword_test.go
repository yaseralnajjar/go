// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestMapWord(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"integer", `m:=make(map[int]item);v:=value(42);m[1]=v;v.D[1]=0;x:=m[1];if !good(x){return}`},
		{"string", `m:=map[string]item{"k":value(42)};x,ok:=m["k"];if !ok||!good(x){return};delete(m,"k");y,ok:=m["k"];if ok||y!=(item{}){return}`},
		{"boolean", `m:=map[bool]item{true:value(42)};x:=m[true];y:=m[false];if !good(x)||y!=(item{}){return}`},
		{"projection", `m:=map[int]item{1:value(42)};if m[1].A!= -42||m[1].D[1]!=42{return}`},
		{"array", `m:=map[int][4]int16{1:{-1,2,-3,4}};x,ok:=m[1];if !ok||x[2]!= -3||m[1][3]!=4{return}`},
		{"range", `m:=make(map[int]item);for i:=range 512{m[i]=value(i)};n:=0;for k,v:=range m{if v.D[1]!=int16(k){return};n++};if n!=512{return}`},
		{"replace", `m:=map[int]item{1:value(1),2:value(42)};m[1]=m[2];delete(m,2);x:=m[1];if !good(x){return}`},
		{"clear", `m:=map[int]item{1:value(1)};clear(m);x,ok:=m[1];if ok||x!=(item{}){return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordChannel+"func main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMapWordEvaluation(t *testing.T) {
	const src = recordChannel + `
func key(n *int)int{*n++;return 7}
func makeItem(n *int)item{*n++;return value(42)}
func use(m map[int]item,n *int)item{return m[key(n)]}
func main(){
	m:=make(map[int]item)
	i,j:=0,0
	m[key(&i)]=makeItem(&j)
	if i!=1||j!=1{return}
	if m[key(&i)].C!=65535||i!=2{return}
	v:=use(m,&i)
	if !good(v)||i!=3{return}
	m[8]=m[key(&i)]
	delete(m,7)
	a,ok:=m[8]
	if i==4&&j==1&&ok&&good(a){println("ok")}
}`
	dir := setup(t)
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "ok\n")
}

func TestMapWordReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"owned pointer", `type T struct{P *int}`},
		{"pointer array", `type T [1]*int`},
		{"too large", `type T [2]uint64`},
		{"blank", `type T struct{A byte;_ byte}`},
		{"padding", `type T struct{A uint32;B uint8;C uint32}`},
		{"synchronization", `import "sync/atomic";type T [1]atomic.Uint32`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+`
func main(){m:=make(map[string]T);m["a"]=T{};x:=m["a"];_=x}`)
			rejectProfiles(t, dir)
		})
	}
}

const genericWord = `package leaf
type small interface{ ~int8 | ~uint16 | ~int32 | ~float32 }
type Pair[T small] struct { Left,Right T }
func Table[T small](a,b T)bool{
	m:=make(map[int]Pair[T])
	m[1]=Pair[T]{a,b}
	x,ok:=m[1]
	return ok&&x.Left==a&&x.Right==b
}
func Array[T small](a,b T)bool{
	m:=make(map[string][2]T)
	m["ab"]=[2]T{a,b}
	x:=m["ab"]
	return x[0]==a&&x[1]==b
}
func Local[T small](a,b T)bool{
	c:=make(chan Pair[T],1)
	c<-Pair[T]{a,b}
	x:=<-c
	return x.Left==a&&x.Right==b
}
func Send[T small](c chan<- Pair[T],a,b T){c<-Pair[T]{a,b}}
`

func TestGenericWord(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"record", `if !leaf.Table(int8(-128),127)||!leaf.Table(float32(-0.5),0.25){return}`},
		{"array", `if !leaf.Array(int32(-2147483648),2147483647)||!leaf.Array(uint16(65535),3){return}`},
		{"private", `if !leaf.Local(int8(-1),2)||!leaf.Local(uint16(0),65535){return}`},
		{"worker", `c:=make(chan leaf.Pair[int32]);go leaf.Send(c,-1,11);x:=<-c;if x.Left!= -1||x.Right!=11{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericWord)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.code+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectGenericWord(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"wide", `func put[T any](x T){m:=make(map[int][2]T);m[1]=[2]T{x,x}}
func main(){put(int64(7))}`},
		{"pointer", `func put[T any](x T){m:=make(map[int][1]T);m[1]=[1]T{x}}
func main(){put(new(42))}`},
		{"nested pointer", `type R[T any]struct{V T}
func put[T any](x T){c:=make(chan R[T],1);c<-R[T]{x};<-c}
func main(){put(new(42))}`},
		{"erased pointer", `func put[T any](x T){c:=make(chan T,1);c<-x;<-c}
func main(){put([1]*uint32{new(uint32)})}`},
		{"box", `func box[T any]()any{var m map[int][2]T;return m}
func main(){_=box[int32]()==nil}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			rejectProfiles(t, dir)
		})
	}
}

// The equality descriptor for two consecutive floats shares the
// runtime's complex-number equality leaf. Check both widths, signed
// zero, and NaN in either position.
func TestPairEquality(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type pair[T ~float32|~float64] struct{A,B T}
func equal[T ~float32|~float64](a,b pair[T])bool{return a==b}
func verify[T ~float32|~float64](z T)bool{
	x:=pair[T]{z,-z}
	y:=pair[T]{-z,z}
	nan:=z/z
	p:=pair[T]{nan,z}
	q:=pair[T]{z,nan}
	return equal(x,y)&&!equal(p,p)&&!equal(q,q)
}
func main(){if verify(float32(0))&&verify(float64(0)){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestWholeWordShape(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"array", `x:=[2]uint32{1,4294967295};if relay(x)!=x{return}`},
		{"record", `x:=value(42);if relay(x)!=x{return}`},
		{"map", `x:=value(42);if lookup(x)!=x{return}`},
		{"typed map", `x:=value(42);if lookupMap[table](x)!=x{return}`},
		{"worker", `x:=value(42);c:=make(chan item);go copyValue(c);c<-x;y:=<-c;if !good(y){return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordChannel+`
type table map[uint32]item
func relay[T any](x T)T{c:=make(chan T,1);c<-x;v:=<-c;return v}
func lookup[T any](x T)T{m:=make(map[int]T);m[1]=x;return m[1]}
func lookupMap[M ~map[uint32]V,V any](x V)V{m:=make(M);m[1]=x;return m[1]}
func copyValue[T any](c chan T){v:=<-c;c<-v}
func main(){`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMapWordLibrary(t *testing.T) {
	for _, body := range []string{
		`if !maps.Equal(a,b){return}`,
		`clear(b);maps.Copy(b,a);if b[1]!=x||b[2]!=y{return}`,
	} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
import "maps"
type item struct{A int8;B bool;C uint16;D int32}
func main(){
	x:=item{-1,true,65535,-2147483648}
	y:=item{2,false,0,2147483647}
	a:=map[int]item{1:x,2:y}
	b:=map[int]item{2:y,1:x}
	`+body+`;println("ok")
}`)
		checkProfiles(t, dir, "ok\n")
	}
}

// Compare every sequence of naturally aligned integer field widths
// fitting in a word against ordinary Go. Give each field a distinct
// negative value to catch sign extension and adjacent-field corruption.
func TestWordLayouts(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\n")
	count := 0
	var emit func([]int, int)
	emit = func(widths []int, end int) {
		if len(widths) != 0 {
			fmt.Fprintf(&src, "func test%d(){type T struct{", count)
			for i, w := range widths {
				fmt.Fprintf(&src, "F%d int%d;", i, 8*w)
			}
			src.WriteString("};x:=T{")
			for i := range widths {
				fmt.Fprintf(&src, "%d,", -1-i)
			}
			src.WriteString(`}; c:=make(chan T,1); m:=make(map[T]T)
c<-x; m[x]=x; x=T{}; m[x]=x
y:=<-c; z,ok:=m[y]; delete(m,y)
println(ok,len(m)`)
			for i := range widths {
				fmt.Fprintf(&src, ",y.F%d,z.F%d", i, i)
			}
			src.WriteString(")}\n")
			fmt.Fprintf(&main, "test%d()\n", count)
			count++
		}
		for w := 1; w <= 8; w *= 2 {
			off := (end + w - 1) &^ (w - 1)
			if off+w <= 8 {
				emit(append(widths, w), off+w)
			}
		}
	}
	emit(nil, 0)
	if count != 91 {
		t.Fatalf("generated %d layouts, want 91", count)
	}
	dir := setup(t)
	write(t, dir, "main.go", src.String()+"func main(){\n"+main.String()+"}\n")
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		if got := strings.Count(compareAppendOutput(t, dir, flags...), "\n"); got != count {
			t.Fatalf("ran %d layouts, want %d", got, count)
		}
	}
}
