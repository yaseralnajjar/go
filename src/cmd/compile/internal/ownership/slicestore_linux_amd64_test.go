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

func TestSliceStore(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		count      int
	}{
		{"empty destination", `var out []byte
for i:=range 6{
 b:=make([]byte,9000)
 b[0]=byte(i)
 out=b
 if out[0]!=byte(i){return}
}
if len(out)!=9000{return}`, 6},
		{"clear", `b:=make([]byte,9000)
for range 4{
 b=nil
 if b!=nil{return}
 b=make([]byte,0)
 if b==nil{return}
 b=make([]byte,9000)
 b[0]=5
 if b[0]!=5{return}
}`, 5},
		{"record", `type Row struct{b []byte;n int}
var row Row
for i:=range 6{
 row=Row{make([]byte,9000),i}
 row.b[0]=byte(i)
 if int(row.b[0])!=row.n{return}
}
if len(row.b)!=9000{return}`, 6},
		{"growth", `var out []byte
for i:=range 4{
 b:=make([]byte,9000)
 b[0]=byte(i)
 out=b
 out=append(out,7)
 if out[0]!=byte(i)||out[9000]!=7{return}
}`, 4},
		{"receive", `c:=make(chan []byte,1)
go produce(c)
var out []byte
for range 4{
 b:=<-c
 out=b
 if len(out)!=8998{return}
}
for i,v:=range out{if v!=byte(i+5){return}}`, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			var helper string
			if tc.name == "receive" {
				helper = `func produce(c chan []byte){
 for i:=range 4{
  b:=make([]byte,9000)
  for j:=range b{b[j]=byte(i+j)}
  c<-b[2:]
 }
}`
			}
			write(t, dir, "main.go", "package main\n"+helper+"\nfunc main(){"+tc.body+"\nprintln(\"ok\")}")
			checkProjection(t, dir, 9000, tc.count)
		})
	}
}

func TestSliceStoreReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"source", "var out []byte;for range 3{b:=make([]byte,9);out=b;println(b[0])};println(len(out))"},
		{"old projection", "out:=make([]byte,9);for range 3{v:=out[:];out=make([]byte,3);println(len(v))}"},
		{"element loan", "out:=make([]byte,9);p:=&out[0];out=make([]byte,2);println(*p)"},
		{"deferred use", "out:=make([]byte,9);defer use(out);out=make([]byte,1)"},
		{"range", "out:=make([]byte,9);for range out{out=make([]byte,1)}"},
		{"reuse after branch", "out:=make([]byte,9);if len(out)>0{out=make([]byte,1)};println(out[8])"},
		{"backedge", "out:=make([]byte,9);for range 3{println(out[8]);out=make([]byte,1)}"},
		{"capacity", "out:=make([]byte,9);for range 3{use(out[:8]);out=make([]byte,1)}"},
		{"nested escape", "out:=make([]byte,9);for range 3{v:=out[:];if len(out)>0{out=make([]byte,9)};use(v)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func use(b []byte){println(len(b))}
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestLongestCommand(t *testing.T) {
	dir := streamProgram(t, "longest")
	payload := strings.Repeat("a\x00\xff", 32769)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ in, want string }{
			{"", ""}, {"\n\n", "\n"}, {"a\nb\nc", "a\n"}, {"a\nlonger", "longer\n"},
			{"x\n" + payload + "\n" + strings.Repeat("b", len(payload)), payload + "\n"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.in)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("%v on %d input bytes: got %d bytes, want %d, %v", flags, len(tc.in), len(out), len(tc.want), err)
			}
		}
	}
}
