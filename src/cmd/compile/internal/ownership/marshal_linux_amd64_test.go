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
		{"record", "", "struct{Field int}{7}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"encoding/json\"\n"+tc.decl+"\nfunc main(){b,e:=json.Marshal("+tc.arg+");if e==nil{println(string(b))}}")
			rejectProfilesWith(t, dir, "json.Marshal requires an encoder")
		})
	}
}
