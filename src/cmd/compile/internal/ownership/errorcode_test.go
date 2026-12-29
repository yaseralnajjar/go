// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"cmd/internal/objabi"
	"encoding/json"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestErrorCodes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "code/code.go", `package code
type Code int
const (A Code=iota; B; C)
func (c Code) Error() string {
	switch c {
	case A: return ""
	case B,C: return "shared"
	}
	return "unknown"
}
func Read(i int)(int,error) {
	switch i {
	case 0: return i,A
	case 1: return i,B
	case 2: return i,C
	case 3: return i,Code(-1)
	}
	return i,nil
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/code";"errors")
type Code int
func (Code) Error()string{return "shared"}
type Flag bool
func (f Flag) Error()string{switch f{case false:return "off";default:return "on"}}
func flag()error{return Flag(false)}
func main(){
	for i:=range 5{
		v,e:=code.Read(i)
		if e==nil{println(v,"ok");continue}
		println(v,e.Error(),e==code.A,code.B==e,errors.Is(e,code.C),e==Code(1))
	}
	e:=flag()
	if e!=nil {println(e.Error(),e==Flag(false))}
}`)
	checkProfiles(t, dir, "0  true false false false\n1 shared false true false false\n2 shared false false true false\n3 unknown false false false false\n4 ok\noff true\n")
}

func TestErrorCodeReject(t *testing.T) {
	for _, tc := range []struct{ name, method string }{
		{"write", `func (c Code) Error()string{n++;return "bad"}`},
		{"init", `func (c Code) Error()string{switch n++;c{case 1:return "bad"};return ""}`},
		{"side effect", `func (c Code) Error()string{switch c{case next():return "bad"};return ""}`},
		{"custom match", `func(Code)Error()string{return "bad"};func(Code)Is(error)bool{return true}`},
		{"cause", `func(Code)Error()string{return "bad"};func(Code)Unwrap()error{return nil}`},
		{"panic", `func(Code)Error()string{panic(1)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Code int
var n int
func next()Code{n++;return 1}
`+tc.method+`
func read()error{return Code(1)}
func main(){e:=read();if e!=nil{println(e.Error(),n)}}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

// Put the caller under cmd so it can import the real internal package.
// Only the caller is virtual. Both the compiler and runtime see all
// upstream source files, including the floating-point implementation.
func TestParserSources(t *testing.T) {
	dir := setup(t)
	root := filepath.Join(testenv.GOROOT(t), "src")
	const path = "cmd/ownershipparser"
	write(t, dir, "main.go", `package main
import "internal/strconv"
func parse(s string,base,bits int){
	n,e:=strconv.ParseInt(s,base,bits)
	if e!=nil{println(n,e.Error(),e==strconv.ErrRange)}else{println(n)}
}
func main(){
	parse("0xff",0,8)
	parse("-128",10,8)
	parse("0x_1f",0,8)
	parse("-12x",10,16)
	parse("",10,32)
	parse("9",1,1)
	parse("2",10,65)
	n,e:=strconv.Atoi("+42")
	if e==nil{println(n)}
	v,err:=strconv.ParseBool("True")
	if err==nil{println(v)}
}`)
	const want = "127 value out of range true\n-128\n31\n0 invalid syntax false\n0 invalid syntax false\n0 invalid base false\n0 invalid bit size false\n42\ntrue\n"
	files := map[string]string{filepath.Join(root, path, "main.go"): filepath.Join(dir, "main.go")}
	overlay := func() string {
		t.Helper()
		spec, err := json.Marshal(map[string]map[string]string{"Replace": files})
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, "overlay.json", string(spec))
		return "-overlay=overlay.json"
	}
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, append(flags, overlay(), path)...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}

	// Force a call from a live runtime function into the private archive.
	// An additional runtime root must never become executable by accident.
	const file = "ownership_mutex_linux_amd64.go"
	printFile := filepath.Join(root, "runtime", file)
	src, err := os.ReadFile(printFile)
	if err != nil {
		t.Fatal(err)
	}
	const start = "func ownershipPrintLock() {"
	if strings.Count(string(src), start) != 1 {
		t.Fatal("cannot locate runtime.ownershipPrintLock")
	}
	mutated := strings.Replace(string(src), "import (", "import (\n\t\"internal/strconv\"", 1)
	write(t, dir, file, strings.Replace(mutated, start, start+` _, _ = strconv.Atoi("17");`, 1))
	files[printFile] = filepath.Join(dir, file)
	if out, err := build(t, dir, "-ownership", overlay(), path); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, objabi.OwnershipBootstrapPrefix+"internal/strconv.") {
		t.Fatalf("reachable bootstrap call: %v\n%s", err, out)
	}
	// A data edge can bypass the call checks, but the private global
	// must not acquire a second identity in the executable.
	write(t, dir, "state.go", "package strconv\nvar SharedWord uint32\n")
	files[filepath.Join(root, "internal", "strconv", "state.go")] = filepath.Join(dir, "state.go")
	write(t, dir, file, strings.Replace(mutated, start, start+` if strconv.SharedWord != 0 { ownershipFatal() };`, 1))
	if out, err := build(t, dir, "-ownership", overlay(), path); err == nil || !strings.Contains(out, "ownership: bootstrap-only symbol "+objabi.OwnershipBootstrapPrefix+"internal/strconv.SharedWord") {
		t.Fatalf("reachable bootstrap state: %v\n%s", err, out)
	}
}
