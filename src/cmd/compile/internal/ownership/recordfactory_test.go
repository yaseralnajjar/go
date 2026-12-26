// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

const recordFactory = `package leaf
type Item struct{
	ID int
	Data []byte
	Extra []uint16
	Next *Item
}
func New()*Item{return &Item{Data:make([]byte,3,8213)}}
func More()*Item{return &Item{Extra:make([]uint16,2,4097)}}
`

func TestRecordFactory(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", recordFactory)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func local()*leaf.Item{return &leaf.Item{Data:make([]byte,4,17)}}
func main(){
	x:=leaf.New()
	y:=leaf.More()
	z:=local()
	x.Data[2]=7
	y.Extra[1]=33
	z.Data[3]=2
	x.ID=5
	y.Next=x
	p:=y.Next
	if p.ID==5 && y.ID==0 && p.Extra==nil && y.Data==nil && len(p.Data)==3 && cap(p.Data)==8213 && int(p.Data[2])+int(y.Extra[1])+int(z.Data[3])==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordFactoryIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", recordFactory)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
    i:=1
    if leaf.New().Data[i]!=0{return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectRecordFactory(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"discard function value", "_=leaf.New"},
		{"indirect", "f:=leaf.New;fp:=&f;p:=(*fp)();_=len(p.Data)"},
		{"field address", "p:=&leaf.New().Data;_=p"},
		{"field assignment", "leaf.New().Data=nil"},
		{"outside length", "if leaf.New().Data[3]==0{println(1)}"},
		{"dynamic index", "for i:=range 4{if leaf.New().Data[i]==0{println(1)}}"},
		{"changed index", "i:=1;i+=2;if leaf.New().Data[i]==0{println(1)}"},
		{"uninitialized projection", "_=len(leaf.New().Extra)"},
		{"deferred", "defer leaf.New()"},
		{"goroutine", "go leaf.New()"},
		{"escaping conditional", "var p *leaf.Item;if true{p=leaf.New()};_=len(p.Data)"},
		{"moved", "p:=leaf.New();q:=p;_=q.ID;_=p.ID"},
		{"escape", "p:=leaf.New();println(p)"},
		{"capture", "p:=leaf.New();f:=func()int{return p.ID};_=f()"},
		{"identity", "p:=leaf.New();q:=leaf.New();_=p==q"},
		{"wrapped", "p:=leaf.New();_=wrap(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", recordFactory)
			src := `package main
import "example.org/check/leaf"
`
			if tc.name == "wrapped" {
				src += "func wrap(p *leaf.Item)*leaf.Item{return p}\n"
			}
			write(t, dir, "main.go", src+"func main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestRecordFieldChange(t *testing.T) {
	const item = "type Item struct{A,B []byte}\n//go:noinline\nfunc New()*Item{return &Item{"
	const init = ":make([]byte,8,9000)}}"
	checkStaleEffect(t, item+"A"+init, item+"B"+init,
		"p:=leaf.New();p.A[7]=42;if p.A[7]==42", "runtime.panicBounds")
}

func TestRecordGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", recordFactory)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func count(take bool) int {
	p:=leaf.New()
	p.Data[2]=4
	if take {p.Data=append(p.Data,5)}
	p.Data=append(p.Data,6,7)
	for i:=range 9000{p.Data=append(p.Data,byte(i))}
	q:=p
	return int(q.Data[2])+int(q.Data[3])+int(q.Data[4])
}
func main(){
	if count(false)==17 && count(true)==15 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordBounds(t *testing.T) {
	for _, body := range []string{
		"if take{p.Data=append(p.Data,4)};return p.Data[3]",
		"p.Data=append(p.Data,4);return p.Data[4]",
		"p.Data=append(p.Data,p.ExtraBytes...);return p.Data[3]",
	} {
		dir := setup(t)
		write(t, dir, "leaf/item.go", strings.Replace(recordFactory, "Data []byte", "Data,ExtraBytes []byte", 1))
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func read(take bool)byte{p:=leaf.New();`+body+`}
func main(){if read(false)==0{println("zero")}}
`)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "runtime.panicBounds") {
			t.Fatalf("unproved index in %q: %v %s", body, err, out)
		}
	}
}

func TestRecordAppendCapacity(t *testing.T) {
	for _, tc := range []struct{ name, init string }{
		{"returned", "p:=leaf.New()"},
		{"local", "p:=&leaf.Item{Data:make([]byte,0,1)}"},
		{"literal", "p:=&leaf.Item{Data:[]byte{}}"},
		{"zero", "p:=new(leaf.Item)"},
		{"stored", "p:=new(leaf.Item);p.Data=make([]byte,0,1)"},
		{"slice result", "p:=&leaf.Item{Data:leaf.Buffer()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", strings.Replace(recordFactory, "3,8213", "0,1", 1)+`
func Buffer()[]byte{return make([]byte,0,1)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	`+tc.init+`
	p.Data=append(p.Data,1,2,3)
	if cap(p.Data)==8{println("heap")}else{println("stack")}
}`)
			checkProfiles(t, dir, "heap\n")
		})
	}
}

func TestRecordAppendHistory(t *testing.T) {
	dir := setup(t)
	var src, main strings.Builder
	src.WriteString(`package main
type Record struct{Data []byte}
func emit(h uint64) {
	for i:=range 64{
		if h & (1<<uint(i))==0{print("0")}else{print("1")}
	}
	println("")
}
`)
	count := 0
	for _, capacity := range []int{0, 1, 2, 3, 4, 31, 32, 33, 255, 256, 257, 8192} {
		lengths := []int{0}
		if capacity > 0 {
			lengths = append(lengths, capacity)
		}
		for _, length := range lengths {
			count++
			fmt.Fprintf(&src, `func run%d(){
	p:=&Record{Data:make([]byte,%d,%d)}
	var h uint64
	for i:=range 1024 {
		if i%%2==0{p.Data=append(p.Data,byte(i),1,2)}else{p.Data=append(p.Data,3)}
		h=(h^uint64(cap(p.Data)))*16777619+uint64(len(p.Data))
	}
	for _,b:=range p.Data{h=h*31+uint64(b)}
	emit(h)
}
`, count, length, capacity)
			fmt.Fprintf(&main, "run%d()\n", count)
		}
	}
	write(t, dir, "main.go", src.String()+"func main(){\n"+main.String()+"}\n")
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		if out := compareAppendOutput(t, dir, flags...); strings.Count(out, "\n") != count {
			t.Fatalf("unexpected output %q", out)
		}
	}
}
