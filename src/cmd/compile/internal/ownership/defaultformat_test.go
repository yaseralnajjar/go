// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestDefaultFormatSource(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "fmt")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated fmt package: %v %s", err, out)
	}
}

func TestDefaultFormat(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"widths", `func main(){
 println(fmt.Sprint(int8(-128),int16(32767),int32(-42),int64(-1<<63)))
 println(fmt.Sprint(uint8(255),uint16(65535),uint32(1<<31),uint64(1<<64-1),uintptr(37)))
 }`, "-128 32767 -42 -9223372036854775808\n255 65535 2147483648 18446744073709551615 37\n"},
		{"spacing", `func main(){
 println(fmt.Sprint()=="",fmt.Sprintln()=="\n")
 print(fmt.Sprintln(true,0,"",false))
 println(fmt.Sprint("a",1,2,"b",true,true,"c","d"))
 println(fmt.Sprint("x\x00","\xff","π")=="x\x00\xffπ")
 }`, "true true\ntrue 0  false\na1 2btrue truecd\ntrue\n"},
		{"stdout", `func main(){
 fmt.Print("a",1,false)
 fmt.Println(1,true,"hello",uint64(42))
 fmt.Println()
 }`, "a1 false1 true hello 42\n\n"},
		{"bytes", `func main(){
 p:=[]byte("Hi")
 fmt.Println(p)
 p[0]=0
 fmt.Println("next",p,1)
 }`, "[72 105]\nnext [0 105] 1\n"},
		{"append", `func main(){
 b:=make([]byte,0,2)
 b=append(b,'>')
 b=fmt.Append(b)
 b=fmt.Append(b,"same"," ",2)
 b=fmt.Appendln(b,"str",1)
 print(string(b))
 }`, ">same 2str 1\n"},
		{"writer", `import "io"
type sink int
func (s sink)Write(p []byte)(int,error){print(string(p));return 1,io.ErrShortWrite}
func main(){
 n,e:=fmt.Fprintln(sink(1),"hello",true,7)
 println(n,e==io.ErrShortWrite)
 n,e=fmt.Fprint(io.Discard,"π",3,true)
 println(n,e==nil)
 }`, "hello true 7\n1 true\n8 true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"fmt\"\n"+tc.code)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestDefaultFormatReject(t *testing.T) {
	for _, tc := range []struct{ name, expr string }{
		{"defined", "label(5)"},
		{"float", "1.5"},
		{"struct", "struct{X int}{42}"},
		{"late", "1,true,label(7)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "fmt"
type label int
func(x label)String()string{return "named"}
func main(){fmt.Println(`+tc.expr+`)}`)
			rejectProfilesWith(t, dir, "fmt requires a supported concrete operand")
		})
	}
}
