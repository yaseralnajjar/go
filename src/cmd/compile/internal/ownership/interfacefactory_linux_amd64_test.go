// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"io"
	"testing"
)

// Each read must leave the unread suffix on the original stream. Exercise
// the constructor both as an argument and through a single-use binding.
func TestLimitedStream(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("io";"strings")
func take(max int64, left, right string) bool {
 r:=strings.NewReader("abcdefgh")
 limited:=io.LimitReader(r,max)
 b,e:=io.ReadAll(limited)
 c,f:=io.ReadAll(io.LimitReader(r,1<<62))
 return string(b)==left && string(c)==right && b!=nil && c!=nil && e==nil && f==nil
}
func main(){
 const all="abcdefgh"
 if take(-1,"",all) && take(0,"",all) && take(5,"abcde","fgh") && take(8,all,"") && take(1<<62,all,""){println("pass")}
}`)
	const want = "pass\n"
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, want, func(generation, uint64) {})
		if err == nil && (stats.acquired == 0 || stats.acquired != stats.released) {
			t.Errorf("stream lifetimes: %+v", stats)
		}
		return err
	})
}

func TestLimitedReads(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("io";"strings")
func run(max int64){
 r:=strings.NewReader("abcdefgh")
 p:=io.LimitReader(r,max)
 b:=make([]byte,3)
 for range 4{n,e:=p.Read(b);println(n,e==io.EOF)}
 println(r.Len())
}
func main(){run(4)}`)
	checkProfiles(t, dir, "3 false\n1 false\n0 true\n0 true\n4\n")
}

func TestInterfaceFactory(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/meter.go", `package leaf
import "io"
type Meter struct { In io.Reader; Bytes int }
func New(r io.Reader, n int) io.Reader { return &Meter{r,n} }
func (r *Meter) Read(b []byte)(int,error){ n,e:=r.In.Read(b);r.Bytes+=n;return n,e }`)
	write(t, dir, "main.go", `package main
import("strings";"example.org/check/leaf")
func main(){
 r:=strings.NewReader("hello")
 rd:=leaf.New(r,42)
 buf:=make([]byte,3)
 n,e:=rd.Read(buf)
 println(n,e==nil,buf[0])
 n,e=rd.Read(buf)
 println(n,e==nil,buf[0])
}`)
	checkProfiles(t, dir, "3 true 104\n2 true 108\n")
}

func TestInterfaceFactoryReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"rebind", "p=r;p.Read(b)"},
		{"capture", "f:=func(){p.Read(b)};f()"},
		{"asynchronous", "go p.Read(b)"},
		{"deferred", "defer p.Read(b)"},
		{"mixed uses", "io.ReadAll(p);p.Read(b)"},
		{"publication", "publish(p)"},
		{"identity", "println(p==r)"},
		{"promoted", "q:=wrap(r);q.Read(b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			decl, bind := "", "p:=io.LimitReader(r,3)"
			if tc.name == "publication" {
				decl = "var sink io.Reader;func publish(r io.Reader){sink=r}"
			}
			if tc.name == "promoted" {
				bind = ""
				decl = `type embedded struct{io.Reader}
func wrap(r io.Reader)io.Reader{return &embedded{r}}`
			}
			write(t, dir, "main.go", `package main
import("io";"strings")
`+decl+`
func main(){
 b:=make([]byte,2)
 _=b
 r:=strings.NewReader("test")
 `+bind+`
 `+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

// The result fits the clipped slice. It can advance the original cursor
// only if the saved suffix still denotes the current buffer and offset.
func TestCountWindowSource(t *testing.T) {
	for _, tc := range []struct {
		name, alter string
		safe        bool
	}{
		{"unchanged", "", true},
		{"shorter", "if int64(len(p))>limit {p=p[:limit]}", true},
		{"repeat", "if int64(len(p))>limit {p=p[:limit]};if int64(len(p))>limit {p=p[0:limit]}", true},
		{"stale sign", "limit=-1;if int64(len(p))>limit {p=p[:limit]}", false},
		{"shortened source", "if int64(len(p))>limit {p=p[:limit]};buf=buf[:0]", false},
		{"offset", "used=len(buf)", false},
		{"header", "buf=buf[:0]", false},
		{"different window", "p=other", false},
		{"missing sign", "if int64(len(p))>limit {p=p[:limit]}", false},
		{"reassigned high", "if int64(len(p))>limit {limit=1000;p=p[:limit]}", false},
		{"narrowed length", "if int8(len(p))>int8(limit) {p=p[:limit]}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			guard := "if limit<0{return 0}"
			if tc.name == "missing sign" {
				guard = ""
			}
			write(t, dir, "main.go", `package main
import "io"
type stream int
func(stream)Read(p []byte)(int,error){return len(p),io.EOF}
func read(buf,other []byte,limit int64)int{
 `+guard+`
 used:=0
 for{
 p:=buf[used:]
 `+tc.alter+`
 n,e:=stream(0).Read(p)
 used+=n
 if e!=nil{return len(buf[:used])}
 }
}
func main(){buf:=make([]byte,4);other:=make([]byte,8);println(read(buf,other,4))}`)
			if tc.safe {
				checkProfiles(t, dir, "4\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}
