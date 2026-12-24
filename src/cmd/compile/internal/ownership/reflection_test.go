// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestReflectionDeclarations(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "reflect")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated declarations: %v %s", err, out)
	}
}

func TestReflectionArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	args := []string{"tool", "compile", "-std", "-complete", "-ownership", "-p", "reflect", "-o", "decl.a", "decl.go"}
	const header = "package reflect\nimport \"unsafe\"\ntype Value struct{ptr unsafe.Pointer}\n"
	write(t, dir, "decl.go", header)
	must(goTool, args...)
	for _, body := range []string{
		"var v Value",
		"func init() {}",
		"func read() Value {return Value{}}",
		"//go:noescape\nfunc read() Value",
		"//go:linkname read other.read\nfunc read() Value",
	} {
		write(t, dir, "decl.go", header+body)
		out, err := run(goTool, args...)
		if err == nil || !strings.Contains(out, "ownership: static reflection") || strings.Contains(out, "internal compiler error") {
			t.Errorf("accepted or misdiagnosed %q: %v %s", body, err, out)
		}
	}
}

func TestReflectionQueries(t *testing.T) {
	dir := setup(t)
	write(t, dir, "schema/schema.go", `package schema
import "reflect"
func Field(x any) string {
 t:=reflect.TypeOf(x)
 f:=t.Field(0)
 return f.Tag.Get("json")
}
func Kind(x any) string {return reflect.TypeOf(x).Kind().String()}
func Width(x any) uintptr {return reflect.TypeOf(x).Size()}
func First(x any) int64 {return reflect.ValueOf(x).Field(0).Int()}`)
	write(t, dir, "main.go", `package main
import ("reflect";"example.org/check/schema")
type Row struct{ X int64 `+"`json:\"x,omitempty\"`"+`; Y bool }
func main() {
 r:=Row{42,true}
 v:=reflect.ValueOf(r)
 t:=v.Type()
 r.X=33
 println(t.String(),t.Name(),t.PkgPath(),t.NumField(),t.Field(1).Offset,t.Field(0).Type.Bits())
 println(t==reflect.TypeOf((*Row)(nil)).Elem(),t.Comparable(),v.Field(0).Int(),v.Field(1).Bool())
 println(schema.Field(r),schema.Kind(r),schema.Kind(byte(2)),schema.Width(r),schema.First(r))
 println(reflect.TypeOf(rune(3)).Name(),reflect.ValueOf("hello").String(),reflect.ValueOf("go").Len())
}`)
	checkProfiles(t, dir, "main.Row Row main 2 8 64\ntrue true 42 true\nx,omitempty struct uint8 16 33\nint32 hello 2\n")
}

func TestReflectionOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "reflect"
func step(n int)int {println(n);return n}
func main(){
 t:=reflect.TypeOf(step(1))
 println(t.Size(),t.Size())
 if step(2)==0 && reflect.TypeOf(step(3)).Kind()==reflect.Int {println("wrong")}
 println(reflect.TypeOf(step(4))==reflect.TypeOf(step(5)))
 reflect.TypeOf(step(6)).Name()
 reflect.ValueOf(step(7)).Int()
}`)
	checkProfiles(t, dir, "1\n8 8\n2\n4\n5\ntrue\n6\n7\n")
}

func TestReflectionFields(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "reflect"
type Count uint16
type Row struct{ A uint8 `+"`key:\"a\" label:\"1\"`"+`; B Count `+"`key:\"b\" label:\"2\"`"+`; C uint32 }
func main() {
 r:=Row{255,777,99999}
 t:=reflect.TypeOf(r)
 v:=reflect.ValueOf(r)
 r.A=0
 for i:=0;i<t.NumField();i++{
  println(t.Field(i).Name,t.Field(i).Offset,t.Field(i).Type.Kind().String(),t.Field(i).Tag.Get("key"),t.Field(i).Tag.Get("label"))
 }
 for i:=range v.NumField() {println(v.Field(i).Uint(),v.Field(i).Kind().String(),t.Field(i).IsExported())}
}`)
	checkProfiles(t, dir, "A 0 uint8 a 1\nB 2 uint16 b 2\nC 4 uint32  \n255 uint8 true\n777 uint16 true\n99999 uint32 true\n")
}

func TestReflectionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"captured", "t:=reflect.TypeOf(4);f:=func(){println(t.Name())};f()"},
		{"escaping", "r:=reflect.ValueOf(3);println(r.Interface())"},
		{"invalidKind", "println(reflect.ValueOf(3).Bool())"},
		{"nilType", "println(reflect.TypeOf(nil).Name())"},
		{"element", "println(reflect.TypeOf(3).Elem().Name())"},
		{"staticBounds", "println(reflect.ValueOf(Row{}).Field(2).Int())"},
		{"mixed", "r:=reflect.ValueOf(Row{});for i:=range 2{println(r.Field(i).Int())}"},
		{"long", "t:=reflect.TypeOf(Row{});for i:=range 3{println(t.Field(i).Name)}"},
		{"assigned", "t:=reflect.TypeOf(Row{});for i:=0;i<2;i++{i=2;println(t.Field(i).Name)}"},
		{"parallel", "t:=reflect.TypeOf(Row{});for i:=range 2{i,_=2,i;println(t.Field(i).Name)}"},
		{"address", "t:=reflect.TypeOf(Row{});for i:=range 2{p:=&i;*p=2;println(t.Field(i).Name)}"},
		{"mutable", "t:=reflect.TypeOf(Row{});t=reflect.TypeOf(1);println(t.NumField())"},
		{"defer", "t:=reflect.TypeOf(Row{});defer t.Name()"},
		{"borrow", "p:=new(int);q:=p;*q=2;println(reflect.ValueOf(p).Elem().Int())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"reflect\"\ntype Row struct{X int;Y bool}\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordDecoderPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "packet/read.go", `package packet
import "encoding/binary"
type Pair struct{X,Y uint32}
func Read(b []byte) Pair {
 return Pair{binary.BigEndian.Uint32(b),binary.BigEndian.Uint32(b[4:])}
}`)
	const header = `package main
import "example.org/check/packet"
func main(){
 b:=make([]byte,8)
 b[3]=19
 b[7]=33
`
	write(t, dir, "main.go", header+`p:=packet.Read(b);println(p.X,p.Y)}`)
	checkProfiles(t, dir, "19 33\n")
	for _, arg := range []string{"b[:7]", "b[1:]", "b[:0:8]"} {
		write(t, dir, "main.go", header+"_=packet.Read("+arg+")}")
		rejectProfilesWith(t, dir, "cannot prove required slice length")
	}
}
