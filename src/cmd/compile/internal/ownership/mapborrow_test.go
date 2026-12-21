// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const borrowMaps = `package leaf
func Sum(m map[int]int) int {
    x:=0
    for k,v:=range m {
        if v!=m[k]{return -1}
        x+=v
    }
    return x
}
func Forward(m map[int]int)int{return Sum(m)}
func Same[M1,M2 ~map[K]V, K,V comparable](a M1,b M2)bool{
    if len(a)!=len(b){return false}
    for k,v:=range a{
        if w,ok:=b[k];!ok||v!=w{return false}
    }
    return true
}
`

func TestMapBorrow(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"repeated", `
    m:=make(map[int]int)
    for i:=range 4097{
        if leaf.Forward(m)!=i*(i-1)/2{return}
        m[i]=i
    }
    for k:=range m{if k==13&&leaf.Sum(m)!=4097*2048{return}}
    clear(m)
    if leaf.Sum(m)!=0{return}
    m[0]=42
    if leaf.Sum(m)!=42{return}`},
		{"alias", `
    m:=map[int]int{1:1,2:0}
    q:=map[int]int{1:1,3:0}
    if !leaf.Same(m,m)||leaf.Same(m,q){return}
    delete(q,3)
    if leaf.Same(m,q){return}
    q[2]=0
    if !leaf.Same(m,q){return}
    q[1]=2
    if leaf.Same(m,q){return}`},
		{"named", `
    type Index map[string]uint16
    m:=Index{"ab":123}
    q:=map[string]uint16{"ab":123}
    if !leaf.Same(m,q){return}
    delete(m,"ab")
    if leaf.Same(m,q){return}`},
		{"bool", `
    m:=map[bool]int8{true:-128,false:7}
    q:=map[bool]int8{true:-128,false:7}
    if !leaf.Same(m,q)||!leaf.Same(m,m){return}
    delete(q,false)
    if leaf.Same(m,q){return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", borrowMaps)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.code+`
println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMapBorrowReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"store", "m[1]=3"},
		{"compound", "m[1]+=n[1]"},
		{"delete", "delete(n,1)"},
		{"clear", "clear(m)"},
		{"during iteration", "for k:=range m{n[k]++}"},
		{"rebind", "m=n"},
		{"alias", "q:=m;q=n;_=len(q)"},
		{"address", "p:=&m;_=len(*p)"},
		{"capture", "func(){_=m[0]}()"},
		{"deferred", "{x:=make(map[int]int);defer read(x)}"},
		{"repeated defer", "for range 2{defer read(m)}"},
		{"deferred writer", "defer useNil(nil)"},
		{"task", "go read(m)"},
		{"indirect", "f:=read;fp:=&f;(*fp)(m)"},
		{"nil", "useNil(nil)"},
		{"global", "saved=m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			global := ""
			if tc.name == "global" {
				global = "var saved map[int]int\n"
			}
			write(t, dir, "main.go", "package main\n"+global+`
func read(m map[int]int) int{return len(m)}
func useNil(m map[int]int){m[0]=1}
func use(m,n map[int]int){`+tc.code+`}
func main(){m:=make(map[int]int);use(m,m)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// A map type parameter has its own dictionary slot even when its key
// and element types are concrete. Test storage creation and forwarding.
func TestGenericMapStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type index map[int]int
func count[M ~map[int]int](m M)int{return len(m)+m[7]}
func size[M ~map[int]int]()int{
    m:=make(M)
    m[7]=1
    n:=count(m)
    m[7]++
    return len(m)+m[7]+n
}
func main(){if size[map[int]int]()==5&&size[index]()==5{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapEqualDependency(t *testing.T) {
	dir := setup(t)
	const source = `package main
import "maps"
func main(){
    m:=map[int]int{1:0,2:4}
    n:=map[int]int{3:0,2:4}
    if maps.Equal(m,n){return}
    delete(m,1)
    m[3]=0
    if maps.Equal(m,n)&&maps.Equal(m,m){println("ok")}
}`
	write(t, dir, "main.go", source)
	checkProfiles(t, dir, "ok\n")
	// A reachable link to the runtime map representation is still forbidden.
	write(t, dir, "main.go", strings.Replace(source, "if maps.Equal(m,n)", "if maps.Equal(maps.Clone(m),n)", 1))
	rejectProfilesWith(t, dir, "cannot verify function clone linked to maps.clone by //go:linkname")
	write(t, dir, "main.go", source)
	checkProfiles(t, dir, "ok\n")
}

const mapWriters = `package leaf
func Fill(m map[int]int,n int){for i:=range n{m[i]=2*i}}
func Forward(m map[int]int,n int){Fill(m,n)}
func Add(m map[int]int,n int)int{m[n]+=3;return m[n]}
func Remove(m map[int]int,n int){delete(m,n)}
func Reset(m map[int]int){clear(m)}
func Copy(dst,src map[int]int){for k,v:=range src{dst[k]=v}}
func Flags(m map[bool]int8){m[true]++;delete(m,false)}
func Words(m map[string]int,k string){m[k]++;m[k]+=2}
`

func TestMapBorrowWrite(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mapWriters)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "maps"
)
func run()int{
 m:=make(map[int]int)
 n:=make(map[int]int)
 leaf.Forward(m,4097)
 if len(m)!=4097||m[4096]!=8192{return 0}
 leaf.Copy(n,m)
 leaf.Remove(m,4096)
 if n[4096]!=8192||len(m)!=4096{return 0}
 leaf.Reset(m)
 if len(m)!=0{return 0}
 maps.Copy(m,n)
 if !maps.Equal(m,n){return 0}
 return leaf.Add(m,19)
}
func main(){
 flags:=map[bool]int8{true:127,false:17}
 leaf.Flags(flags)
 if flags[true]!=-128||len(flags)!=1{return}
 words:=make(map[string]int)
 leaf.Words(words,"abc")
 leaf.Words(words,"abc")
 if words["abc"]!=6{return}
 if run()==41{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapBorrowWriteReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"imported alias", "leaf.Copy(m,m)"},
		{"forwarded alias", "copyTo(m,m)"},
		{"write in loop", "for range m{leaf.Add(m,2)}"},
		{"grow through helper", "for range m{forward(m)}"},
		{"clear in nested loop", "for range m{for range 2{leaf.Reset(m)}}"},
		{"key call", "for k:=range m{_=m[leaf.Add(m,k)]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", mapWriters)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func forward(m map[int]int){leaf.Forward(m,300)}
func copyTo(a,b map[int]int){leaf.Copy(a,b)}
func main(){m:=map[int]int{1:2};`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want conflict: %v %s", err, out)
			}
		})
	}
}

// An imported function can require an exclusive borrow without changing
// its type. An earlier caller using two shared arguments must not link.
func TestStaleMapBorrow(t *testing.T) {
	const prefix = "//go:noinline\nfunc Read(a,b map[int]int)int{"
	checkStaleEffect(t, prefix+"return len(a)+len(b)}", prefix+"clear(b);return len(a)+len(b)}", "m:=make(map[int]int);if leaf.Read(m,m)==0", "overlapping exclusive")
}

func TestMapBorrowOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func put(m map[int]int,k,v int)int{m[k]=v;return k}
func size(m map[int]int,k int)int{return len(m)+m[k]}
func update(m map[int]int)int{
    x:=size(m,put(m,1,2))
    m[put(m,2,3)]=m[put(m,1,4)]
    m[1]+=put(m,1,5)
    return x*100+m[1]*10+m[2]
}
func main(){m:=make(map[int]int);if update(m)==364{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapBorrowNil(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Nil(m map[int]int)bool{
    if m!=nil||len(m)!=0{return false}
    if v,ok:=m[7];v!=0||ok{return false}
    for range m{return false}
    return nil==m
}
func Forward(m map[int]int)bool{return Nil(m)}
func Absent[M ~map[K]V,K comparable,V any](m M)bool{return m==nil}
func Flag(m map[bool]uint64)bool{return m==nil&&!present(m)}
func present(m map[bool]uint64)bool{_,ok:=m[false];return ok}
`)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "maps"
)
func main(){
    var m map[int]int
    n:=map[int]int(nil)
    q:=make(map[int]int)
    if q==nil||nil==q||m!=nil||nil!=n||m[9]!=0||len(n)!=0{return}
    delete(m,3)
    clear(n)
    if !leaf.Nil(nil)||!leaf.Forward(m)||!leaf.Forward(n)||leaf.Forward(q){return}
    if !leaf.Absent(n)||leaf.Absent(q)||!maps.Equal(m,q){return}
    var b map[bool]uint64
    if !leaf.Flag(b)||!leaf.Flag(nil){return}
    q[1]=1
    if !maps.Equal(m,q){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapBorrowNilReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"literal", "write(nil)"},
		{"local", "var m map[int]int;forward(m)"},
		{"conditional", "var m map[int]int;if m==nil{write(m)}"},
		{"compound", "var m map[int]int;m[1]++"},
		{"generic", "var m map[int]int;set(m)"},
		{"imported", "var m map[int]int;leaf.Fill(m,3)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", mapWriters)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func write(m map[int]int){m[1]=3}
func forward(m map[int]int){write(m)}
func set[M ~map[int]int](m M){m[2]=1}
func main(){a:=make(map[int]int);_ = leaf.Add(a,1);`+tc.code+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestMapRangeClear(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func empty[M ~map[K]V,K comparable,V any](m M){
    for k:=range m{delete(m,k)}
}
func main(){
    m:=make(map[int]int)
    for i:=range 1025{m[i]=1}
    for k:=range m{delete(m,k)}
    if len(m)!=0||m==nil{return}
    m[42]=27
    if len(m)!=1||m[42]!=27{return}
    b:=map[bool]int{true:1,false:2}
    empty(b)
    s:=map[string]bool{"":true,"other":true}
    empty(s)
    if len(s)==0&&len(b)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapAlias(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "maps"
func put(m map[int]int,k int){a:=m;a[k]=k+1}
func read[M ~map[int]int](m M,k int)int{a:=m;return a[k]}
func main(){
    m:=map[int]int{1:2}
    a:=m
    b:=a
    for i:=range 1025{c:=b;put(c,i)}
    if read(a,1024)!=1025||len(m)!=1025||!maps.Equal(a,m){return}
    for k,v:=range m{if b[k]!=v{return}}
    if q:=a;q!=nil{clear(q)}
    if len(b)!=0||m==nil{return}
    d:=map[bool]int{false:3}
    e:=d
    e[false]++
    if d[false]!=4{return}
    z:=map[int]int(nil)
    y:=z
    if y==nil{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapAliasReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"forwarded write", "x:=m;y:=x;copyMap(y,m)"},
		{"active cursor", "x:=m;for k:=range x{delete(m,k+1)}"},
		{"captured", "x:=m;func(){_=len(x)}()"},
		{"header address", "x:=m;p:=&x;_=len(*p)"},
		{"inner table", "var x map[int]int;{q:=make(map[int]int);x=q};_=len(x)"},
		{"nil store", "z:=map[int]int(nil);x:=z;x[1]=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func copyMap(dst,src map[int]int){for k,v:=range src{dst[k]=v}}
func main(){m:=map[int]int{1:2};if len(m)==0{return};`+tc.src+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestMapBorrowDefer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mapWriters)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func save(k int,m map[int]int,result *int){*result+=m[k]}
func result(active,fail bool)(n int){
    defer func(){if recover()!=nil{n+=100}}()
    m:=make(map[int]int)
    k:=4
    defer save(k,m,&n)
    if active{defer leaf.Add(m,k)}
    k=7
    m[k]=1000
    m[4]=8
    if fail{panic("stop")}
    return 1
}
func grow(m map[int]int){defer leaf.Fill(m,513)}
func main(){
    m:=make(map[int]int)
    grow(m)
    if len(m)==513&&m[512]==1024&&result(false,false)==9&&result(true,false)==12&&result(true,true)==111{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
