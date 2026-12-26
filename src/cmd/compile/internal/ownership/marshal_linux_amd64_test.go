// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestMarshalValues(t *testing.T) {
	dir := setup(t)
	write(t, dir, "wire/wire.go", `package wire
import "encoding/json"
func Encode(v any)([]byte,error){return json.Marshal(v)}`)
	var main, want strings.Builder
	main.WriteString(`package main
import "example.org/check/wire"
func main(){
`)
	for i, tc := range []struct {
		expr  string
		value any
	}{
		{"false", false}, {"true", true},
		{"int(-1)", -1}, {"int8(-128)", int8(-128)}, {"int16(-32768)", int16(-32768)},
		{"int32(-1<<31)", int32(-1 << 31)}, {"int64(-1<<63)", int64(-1 << 63)},
		{"uint(0)", uint(0)}, {"uint8(255)", uint8(255)}, {"uint16(65535)", uint16(65535)},
		{"uint32(1<<32-1)", uint32(1<<32 - 1)}, {"uint64(1<<64-1)", uint64(1<<64 - 1)},
		{"uintptr(42)", uintptr(42)},
		{`""`, ""},
	} {
		fmt.Fprintf(&main, "b%d,e%d:=wire.Encode(%s);if e%d!=nil{return};println(string(b%d))\n", i, i, tc.expr, i, i)
		b, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&want, string(b))
	}
	main.WriteString("}")
	write(t, dir, "main.go", main.String())
	checkProfiles(t, dir, want.String())
}

func TestMarshalBuffers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "encoding/json"
func encode(s string,p []byte) {
 b,e:=json.Marshal(s)
 if e!=nil{return}
 c,e:=json.Marshal(p)
 if e!=nil{return}
 if len(p)>0{p[0]++}
 println(string(b),string(c))
}
func main(){
 var empty []byte
 encode("",empty)
 for n:=range 257 {
  p:=make([]byte,0,256)
  for i:=range n{p=append(p,byte(i))}
  s:=string(p)
  encode(s,p)
 }
 encode("π\ufffd\xff\u2028\u2029\U00010000\U0010ffff\xed\xa0\x80\xc0\x80",empty)
}`)
	var want strings.Builder
	add := func(s string, p []byte) {
		text, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&want, "%s %s\n", text, data)
	}
	add("", nil)
	for n := 0; n <= 256; n++ {
		p := make([]byte, n)
		for i := range p {
			p[i] = byte(i)
		}
		add(string(p), p)
	}
	add("π\ufffd\xff\u2028\u2029\U00010000\U0010ffff\xed\xa0\x80\xc0\x80", nil)
	checkProfiles(t, dir, want.String())
}

func TestMarshalRetirement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "encoding/json"
func main(){
 for i:=0;i<512;i++{
  b,e:=json.Marshal(i)
  if e!=nil||!json.Valid(b){return}
  c,e:=json.Marshal(b)
  if e!=nil||!json.Valid(c){return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired == 0 || stats.acquired != stats.released {
			return fmt.Errorf("unbalanced marshal results: %+v", stats)
		}
		t.Logf("marshal results: %+v", stats)
		return nil
	})
}

func TestMarshalUnsupported(t *testing.T) {
	for _, tc := range []struct{ name, decl, arg string }{
		{"method", `type T int
func (T)MarshalJSON()([]byte,error){return []byte("0"),nil}`, "T(7)"},
		{"text", `type T string
func (T)MarshalText()([]byte,error){return []byte("text"),nil}`, `T("other")`},
		{"named", "type T int", "T(42)"},
		{"record method", `type T struct{ N int }
func(T)MarshalJSON()([]byte,error){return []byte("0"),nil}`, "T{42}"},
		{"field method", `type X int
func(X)MarshalText()([]byte,error){return []byte("text"),nil}
type T struct{ N X }`, "T{42}"},
		{"embedded", "type X int;type T struct{ X }", "T{7}"},
		{"ambiguous", `type T struct{ A int; B int "json:\"A\"" }`, "T{1,2}"},
		{"unknown option", `type T struct{ A int "json:\",format:foo\"" }`, "T{1}"},
		{"escape", `type T struct{ A int "json:\"x&y\"" }`, "T{1}"},
		{"float", "type T struct{ A float64 }", "T{1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"encoding/json\"\n"+tc.decl+"\nfunc main(){b,e:=json.Marshal("+tc.arg+");if e==nil{println(string(b))}}")
			rejectProfilesWith(t, dir, "json field lookup")
		})
	}
}

func TestMarshalRecords(t *testing.T) {
	dir := setup(t)
	write(t, dir, "wire/wire.go", `package wire
import "encoding/json"
func Encode(v any)([]byte,error){return json.Marshal(v)}
type Count int16
type Event struct {
 ID uint64 "json:\"id,string\""
 Count Count "json:\"count,omitempty\""
 Ready bool "json:\",string\""
 Delta int64 "json:\"Δ-value,omitzero,string\""
 secret uint32
 Skip bool "json:\"-\""
}
func New(ready bool)Event{return Event{1<<64-1,-32768,ready,-1<<63,19,true}}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/wire"
type Snapshot struct{
 Value int64 "json:\"value\""
 Waiting int "json:\"waiting\""
}
func main(){
 v:=Snapshot{42,3}
 b,e:=wire.Encode(v)
 if e!=nil{return}
 v.Value=99
 c,e:=wire.Encode(v)
 if e!=nil{return}
 println(string(b),string(c))
 x:=wire.New(true)
 d,e:=wire.Encode(x)
 if e!=nil{return}
 println(string(d))
 x.Count=0
 x.Delta=0
 x.Ready=false
 f,e:=wire.Encode(x)
 if e!=nil{return}
 println(string(f))
 g,e:=wire.Encode(struct{ A int "json:\"-\""; b bool }{3,true})
 if e!=nil{return}
 println(string(g))
}`)
	checkProfiles(t, dir, `{"value":42,"waiting":3} {"value":99,"waiting":3}
{"id":"18446744073709551615","count":-32768,"Ready":"true","Δ-value":"-9223372036854775808"}
{"id":"18446744073709551615","Ready":"false"}
{}
`)
}

// Type identity includes field tags even when every offset agrees.
func TestMarshalRecordIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "encoding/json"
func main(){
 for i:=range 256{
  x:=struct{A int "json:\"a,string\""}{i}
  y:=struct{A int "json:\"b,omitempty\""}{i}
  a,e:=json.Marshal(x)
  if e!=nil{return}
  b,e:=json.Marshal(y)
  if e!=nil{return}
  if i==0&&(string(a)!="{\"a\":\"0\"}"||string(b)!="{}"){return}
  if i==255&&(string(a)!="{\"a\":\"255\"}"||string(b)!="{\"b\":255}"){return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 3 {
			return fmt.Errorf("unexpected record lifetime: %+v", stats)
		}
		t.Logf("record results: %+v", stats)
		return nil
	})
}

func TestJSONEncoder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("encoding/json";"io")
type snapshot struct {
	Value int64 "json:\"value\""
	Waiting int "json:\"waiting\""
}
type output int
func (w output) Write(b []byte)(int,error){
	print("written ",string(b))
	return len(b),nil
}
type broken bool
func (w broken) Write(b []byte)(int,error){
	print("failed ",string(b))
	return 0,io.ErrClosedPipe
}
func state(n int) snapshot {println("state",n);return snapshot{42,n}}
func main(){
	if err:=json.NewEncoder(output(0)).Encode(snapshot{41,1});err!=nil{return}
	w:=json.NewEncoder(output(1))
	if err:=w.Encode(snapshot{42,2});err!=nil{return}
	if err:=w.Encode("next");err!=nil{return}
	p:=[]byte("data")
	if err:=w.Encode(p);err!=nil{return}
	if err:=w.Encode(false);err!=nil{return}
	bad:=json.NewEncoder(broken(true))
	if err:=bad.Encode(state(3));err!=io.ErrClosedPipe{return}
	if err:=bad.Encode(state(4));err!=io.ErrClosedPipe{return}
	if err:=w.Encode(state(5));err!=nil{return}
	println("ok")
}`)
	checkProfiles(t, dir, `written {"value":41,"waiting":1}
written {"value":42,"waiting":2}
written "next"
written "ZGF0YQ=="
written false
state 3
failed {"value":42,"waiting":3}
state 4
state 5
written {"value":42,"waiting":5}
ok
`)
}

func TestJSONEncoderRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("encoding/json";"io")
type sink bool
func (s sink) Write(b []byte)(int,error){
	if !s{return 0,io.ErrShortWrite}
	return len(b),nil
}
type message struct{ Sequence int }
func main(){
	good:=json.NewEncoder(sink(true))
	for i:=range 512{
		v:=message{i}
		if err:=good.Encode(v);err!=nil{return}
		if err:=json.NewEncoder(sink(false)).Encode(v);err!=io.ErrShortWrite{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 3 {
			return fmt.Errorf("unexpected encoder lifetime: %+v", stats)
		}
		t.Logf("encoder buffers: %+v", stats)
		return nil
	})
}

func TestJSONEncoderReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"unresolved", "", "e:=json.NewEncoder(io.Discard);e.Encode(make(chan int))"},
		{"deferred", "", "defer json.NewEncoder(io.Discard).Encode(1)"},
		{"method value", "", "e:=json.NewEncoder(io.Discard);f:=e.Encode;f(1)"},
		{"retained buffer", `var saved []byte
type sink int
func(sink)Write(b []byte)(int,error){if len(b)==0{return 0,io.ErrShortWrite};saved=b;return len(b),nil}`, "json.NewEncoder(sink(0)).Encode(1);println(len(saved))"},
		{"escaped payload", `type payload struct{ P *int }`, "p:=new(int);json.NewEncoder(io.Discard).Encode(payload{p})"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport (\"encoding/json\";\"io\")\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestJSONEncoderBuffer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"encoding/json")
type packet struct{Count int; Flag bool}
func main(){
 var b bytes.Buffer
 enc:=json.NewEncoder(&b)
 for i:=range 512{
  b.Reset()
  if err:=enc.Encode(packet{i,i==0});err!=nil{return}
  if err:=enc.Encode(false);err!=nil{return}
 }
 if b.String()=="{\"Count\":511,\"Flag\":false}\nfalse\n"{println("ok")}
}`)
	const want = "ok\n"
	checkProfiles(t, dir, want)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, want, func(generation, uint64) {})
		if err != nil {
			return err
		}
		t.Logf("buffered stream: %+v", stats)
		if stats.acquired < 1024 || stats.acquired != stats.released || stats.peakObjects > 3 || stats.peakBytes > 128 {
			return fmt.Errorf("unexpected stream lifetime: %+v", stats)
		}
		return nil
	})
}
