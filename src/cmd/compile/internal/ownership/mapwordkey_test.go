// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const wordKeySource = `package main
type Code struct{ Offset int8; Number int32 }
type Key struct{ Part [2]int16; Enabled bool; Class int8 }
func key(n int) Key {return Key{[2]int16{-32768,int16(n)},n%2==0,-1}}
func cell(n int)*int{return new(n)}
`

func TestMapWordKey(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"literal", `m:=map[Code]int{{-128,-1}:4,{-128,0}:7,{-127,0}:9};m[Code{-128,0}]++;if len(m)!=3||m[Code{-128,-1}]!=4||m[Code{-128,0}]!=8||m[Code{-127,0}]!=9{return}`},
		{"padding", `var a Code;a.Offset=-1;a.Number=42;m:=make(map[Code]bool);m[a]=true;b:=Code{-1,42};if !m[b]{return};m[b]=false;if len(m)!=1||m[a]{return};delete(m,Code{-1,42});if len(m)!=0{return}`},
		{"array", `m:=map[[4]int16]bool{{-1,2,-3,4}:true};k:=[4]int16{-1,2,-3,4};if !m[k]{return};k[3]=-4;if m[k]{return}`},
		{"all bits", `type T [1]uint64;m:=make(map[T]int);m[T{}]=1;m[T{1<<63}]=2;m[T{1<<64-1}]=3;if len(m)!=3||m[T{}]!=1||m[T{1<<63}]!=2||m[T{1<<64-1}]!=3{return}`},
		{"nested", `k:=key(6);m:=make(map[Key]Code);m[k]=Code{10,-8};k.Enabled=false;if m[k]!=(Code{})||m[key(6)].Number!= -8{return};m[k]=Code{1,2};if len(m)!=2{return};clear(m);if len(m)!=0{return}`},
		{"set", `m:=map[Key]struct{}{key(1):{},key(2):{}};delete(m,key(1));_,ok:=m[key(2)];if !ok||len(m)!=1{return}`},
		{"nil", `var m map[Code]int;delete(m,Code{});v,ok:=m[Code{}];if ok||v!=0||len(m)!=0{return}`},
		{"grow", `m:=make(map[Key]Code);for i:=range 2048{m[key(i)]=Code{-128,int32(i)}};n:=0;for k,v:=range m{if k.Part[0]!= -32768||k.Class!= -1||int32(k.Part[1])!=v.Number||k.Enabled!=(v.Number%2==0)||v.Offset!= -128{return};n++};if n!=2048{return}`},
		{"owner", `m:=make(map[Key]*int);m[key(6)]=cell(7);m[key(6)]=cell(8);if v,ok:=m[key(6)];!ok||*v!=8{return};delete(m,key(6));if len(m)!=0{return}`},
		{"alias", `m:=make(map[Key]int);a:=m;m[key(0)]=4;a[key(0)]+=3;if m[key(0)]!=7{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", wordKeySource+"func main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMapWordKeyEvaluation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", wordKeySource+`
func next(n *int)Key{*n++;return key(42)}
func get(m map[Key]int,n *int)int{return m[next(n)]}
func main(){
 m:=make(map[Key]int)
 i:=0
 m[next(&i)]=7
 m[next(&i)]+=3
 x,ok:=m[next(&i)]
 y:=get(m,&i)
 delete(m,next(&i))
 if i==5&&ok&&x==10&&y==10&&len(m)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapWordKeyGeneric(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "maps"
type Pair[T ~int16|~uint32] struct{A,B T}
func Test[T ~int16|~uint32](x,y T)bool{
 m:=make(map[Pair[T]][2]T)
 m[Pair[T]{x,y}]=[2]T{y,x}
 dst:=make(map[Pair[T]][2]T)
 maps.Copy(dst,m)
 v,ok:=dst[Pair[T]{x,y}]
 return ok&&v[0]==y&&v[1]==x&&maps.Equal(dst,m)
}
func Put[K comparable](m map[K]int,k K,n int){m[k]=n}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 m:=make(map[[2]int16]int)
 leaf.Put(m,[2]int16{-1,-2},42)
 if m[[2]int16{-1,-2}]==42&&leaf.Test(int16(-32768),32767)&&leaf.Test(uint32(1<<32-1),0){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapWordKeyReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"float32", `type K [2]float32`},
		{"float64", `type K struct{A float64}`},
		{"nested", `type K struct{A [1]float32;B byte}`},
		{"pointer", `type K struct{P *int}`},
		{"blank", `type K struct{_ int8;B bool}`},
		{"wide", `type K [3]uint32`},
		{"atomic", `import "sync/atomic";type K [1]atomic.Uint32`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+`
func main(){m:=make(map[K]int);m[K{}]=1;_=m[K{}]}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestMapWordKeyFallibleReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", wordKeySource+`
func fail()*int{p:=cell(1);if *p==1{panic(1)};return p}
func next(i *int)int32{*i++;return int32(*i)}
func main(){
 defer func(){recover()}()
 i:=0
 m:=make(map[Code]*int)
 m[Code{-1,next(&i)}]=fail()
}`)
	rejectProfiles(t, dir)
}
