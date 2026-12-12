// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Keep the reference implementation independent of the generated program.
// The digest distinguishes a present zero from a missing key after every operation.
func TestIntegerMapHistories(t *testing.T) {
	dir := setup(t)
	m := make(map[uint64]uint16)
	var state uint32 = 1
	var sum uint64
	for i := range 12000 {
		state = state*1664525 + 1013904223
		k := uint64(state>>20)<<52 | uint64(state>>23)
		switch state >> 16 & 7 {
		case 0:
			delete(m, k)
		case 1:
			m[k] = 0
		case 2:
			m[k]--
		case 3:
			m[k] += uint16(i)
		case 4:
			m[k] ^= uint16(state)
		default:
			m[k] = uint16(state >> 8)
		}
		v, ok := m[k]
		sum = sum*31 + uint64(len(m)) + uint64(v)
		if ok {
			sum++
		}
		if i%511 == 510 {
			clear(m)
		}
	}
	write(t, dir, "main.go", fmt.Sprintf(`package main
type K uint64
type V uint16
func main(){
	m:=make(map[K]V)
	var state uint32=1
	var sum uint64
	for i:=range 12000{
		state=state*1664525+1013904223
		k:=K(uint64(state>>20)<<52|uint64(state>>23))
		op:=state>>16&7
		if op==0{delete(m,k)}else if op==1{m[k]=0}else if op==2{m[k]--}else if op==3{m[k]+=V(i)}else if op==4{m[k]^=V(state)}else{m[k]=V(state>>8)}
		v,ok:=m[k]
		sum=sum*31+uint64(len(m))+uint64(v)
		if ok{sum++}
		if i%%511==510{clear(m)}
	}
	if sum==%d{println("ok")}
}`, sum))
	compareOutputs(t, dir, "ok\n")
}

func TestIntegerMapOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type K int8
type V uint16
type Present bool
//go:noinline
func change(k *K) V {*k=-128;return 5}
func main(){
	m:=make(map[K]V)
	k:=K(127)
	m[k]=change(&k)
	if m[127]!=0 || m[-128]!=5 || len(m)!=1{return}
	k=127;m[k]+=change(&k)
	if m[127]!=0 || m[-128]!=10 || len(m)!=1{return}
	k=127;m[k+0]+=change(&k)
	if m[127]!=5 || m[-128]!=10 || len(m)!=2{return}
	b:=make(map[uint64]Present)
	b[1<<63]=false
	v,ok:=b[1<<63];if bool(v) || !ok{return}
	b[1<<63+1]=true
	if !bool(b[1<<63+1]) || bool(b[1]) || len(b)!=2{return}
	delete(b,1<<63);if _,ok=b[1<<63];ok{return}
	clear(m);m[0]--;if m[0]!=65535{return}
	for i:=range 256{m[K(i)]=V(i*i)}
	for i:=range 256{v,ok:=m[K(i)];if !ok || v!=V(i*i){return}}
	if len(m)==256{println("ok")}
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

func TestIntegerMapRejections(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"nil map", "func main(){var m map[int]int;m[3]=1}"},
		{"copied header", "func main(){m:=make(map[int]int);n:=m;n[1]=2}"},
		{"returned header", "func makeMap()map[int]int{m:=make(map[int]int);return m};func main(){_=makeMap()}"},
		{"borrowed header", "func put(m map[int]int){m[3]=1};func main(){m:=make(map[int]int);put(m)}"},
		{"captured header", "func main(){m:=make(map[int]int);func(){m[1]=2}()}"},
		{"pointer values", "func main(){m:=make(map[int]*int);m[3]=new(int)}"},
		{"iteration", "func main(){m:=make(map[int]int);for k:=range m{_=k}}"},
		{"moved key", "func main(){p:=new(int);q:=p;m:=make(map[int]int);m[*p]=*q}"},
		{"send", "func main(){m:=make(map[int]int);c:=make(chan map[int]int,1);c<-m}"},
		{"made map compared with nil", "func main(){m:=make(map[int]int);if m==nil{return}}"},
		{"for initializer", "func main(){for m:=make(map[int]int);m[0]<3;m[0]++{continue}}"},
		{"multiple assignment replacement", "func main(){m:=make(map[int]int);m[0]=1;m,k:=make(map[int]int),1;m[k]=2}"},
		{"type parameter key", "func get[T ~int8|~uint8](k T)int{m:=make(map[T]int);m[k]=7;return m[k]};func main(){_=get(int8(-1));_=get(uint8(255))}"},
		{"replacement", "func main(){m:=make(map[int]int);m[1]=1;m=make(map[int]int)}"},
		{"swap", "func main(){m:=make(map[int]int);n:=make(map[int]int);m,n=n,m}"},
		{"address", "func main(){m:=make(map[int]int);p:=&m;(*p)[3]=1}"},
		{"aggregate", "func main(){m:=make(map[int]int);var a [1]map[int]int;a[0]=m}"},
		{"interface", "func main(){m:=make(map[int]int);var x any=m;_=x}"},
		{"hidden receive", "func main(){m:=make(map[int]int);c:=make(chan int,1);c<-5;m[1]=<-c}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("ownership: %v %s", err, out)
			}
		})
	}
}

// Results and deferred scalar arguments must be loaded while the map is live.
func TestIntegerMapScopes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(v int){if v==31{println("defer")}}
func choose(n int) int {
	m:=make(map[int]int);m[4]=31;defer check(m[4])
	if n==0{return m[4]}
	if m:=make(map[int]int);len(m)==0 {
		m[4]=12
		if n==1{return m[4]}
	}
	for i:=range 6{
		tmp:=make(map[int]int);tmp[i]=i
		if i==1{continue}
		if i==3{break}
		m[i]+=tmp[i]
	}
	m[4]++
	return m[4]+m[2]
}
func fromLoop(n int) int {
	for i:=range 3{m:=make(map[int]int);m[i]=i+7;if i==n{return m[i]}}
	return 0
}
func main(){if choose(0)+choose(1)+choose(2)==77 && fromLoop(1)+fromLoop(2)==17{println("ok")}}
`)
	compareOutputs(t, dir, "defer\ndefer\ndefer\nok\n")
}

// The ordinary order pass can read a variable key after a call in the RHS
// while saving a computed key before that call. Exercise its key-width paths.
func TestIntegerMapKeyEvaluation(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString("package main\n")
	types := []string{"int8", "uint8", "int16", "uint16", "int32", "uint32", "int64", "uint64", "int", "uintptr"}
	for _, typ := range types {
		fmt.Fprintf(&src, `
//go:noinline
func change%[1]s(k *%[1]s,c *uint64)uint16{*k=9;*c++;return 4}
//go:noinline
func key%[1]s(k *%[1]s,c *uint64)%[1]s{*c++;return *k}
func test%[1]s()uint64{
	m:=make(map[%[1]s]uint16)
	var calls,h uint64
	var k %[1]s
`, typ)
		for _, op := range []string{"=", "+="} {
			for _, key := range []string{"k", "k+0", "key" + typ + "(&k,&calls)"} {
				fmt.Fprintf(&src, `clear(m);k=3;m[%s]%schange%s(&k,&calls);h=h*31+uint64(m[3])+7*uint64(m[9])+17*uint64(len(m))
`, key, op, typ)
			}
		}
		src.WriteString("return h+calls\n}\n")
	}
	src.WriteString("func main(){var h uint64\n")
	for _, typ := range types {
		fmt.Fprintf(&src, "h=h*131+test%s()\n", typ)
	}
	src.WriteString(`for i:=range 64{if h&(1<<uint(i))!=0{print("1")}else{print("0")}};println("")}`)
	write(t, dir, "main.go", src.String())
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		var want string
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("%v %v: %v %s", mode, flags, err, out)
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || len(out) != 65 {
				t.Fatalf("trace %v %v: %v %q", mode, flags, err, out)
			}
			if len(mode) == 0 {
				want = string(out)
			} else if string(out) != want {
				t.Fatalf("%v: %q, ordinary %q", flags, out, want)
			}
		}
	}
}

func TestIntegerMapArithmetic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Key int8
type Table map[Key]int8
//go:noinline
func narrow(x int64) Key { return Key(x) }
func check[T ~int](n T) int {
	m:=make(Table)
	k:=Key(-1)
	m[k]=-7
	m[narrow(int64(n))]/=2
	if len(m)!=1 || m[k]!=-3{return 0}
	m[k]=-7;m[k]%=3;if m[k]!=-1{return 0}
	m[k]=-7;m[k]>>=1;if m[k]!=-4{return 0}
	m[k]=-128;m[k]/=-1;if m[k]!=-128{return 0}
	m[k]%=-1;if m[k]!=0{return 0}
	m[2]+=0;m[3]|=0;m[4]=m[4]
	_,p:=m[2];_,q:=m[3];_,r:=m[4]
	if !p||!q||!r||len(m)!=4{return 0}
	u:=make(map[uint64]uint8)
	u[1<<63]=255;u[1<<63]<<=4;u[1<<63]>>=4
	if u[1<<63]!=15{return 0}
	u[0]=255;u[0]>>=uint8(255)
	return int(u[0])+len(m)
}
func main(){if check(-1)==4{println("ok")}}`)
	compareOutputs(t, dir, "ok\n")
}
