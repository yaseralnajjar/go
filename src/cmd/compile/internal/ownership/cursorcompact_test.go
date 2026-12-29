// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func fieldSpaceProgram(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile("testdata/bench/fieldspace/main.go")
	if err != nil {
		t.Fatal(err)
	}
	return string(src)
}

// Use a separate text algorithm for expected results. Include empty,
// unchanged and shortened prefixes, interior changes and non-ASCII bytes.
func TestCursorFieldSpace(t *testing.T) {
	src, _, ok := strings.Cut(fieldSpaceProgram(t), "func main()")
	if !ok {
		t.Fatal("missing workload entry")
	}
	var calls, want strings.Builder
	calls.WriteString("package main\nimport \"example.org/check/line\"\nfunc main(){\n")
	for _, left := range []string{"", " ", "\t", " \t ", "\x00\xff ", "π "} {
		for _, mid := range []string{"abc", "a \tb", "\t", "雪", ""} {
			for _, right := range []string{"", " ", " \t ", " end"} {
				input := left + mid + right
				fmt.Fprintf(&calls, "println(line.Fold(%q))\n", input)
				parts := strings.FieldsFunc(input, func(c rune) bool { return c == ' ' || c == '\t' })
				fmt.Fprintln(&want, strings.Join(parts, " "))
			}
		}
	}
	calls.WriteString("}\n")
	dir := setup(t)
	src = strings.Replace(src, "package main", "package line", 1)
	write(t, dir, "line/fold.go", strings.Replace(src, "func fold(", "func Fold(", 1))
	write(t, dir, "main.go", calls.String())
	checkProfiles(t, dir, want.String())
}

const compactSource = `package main
func compact(src []byte) string{
 dst:=make([]byte,len(src))
 n:=0
`

func TestCursorCompaction(t *testing.T) {
	for _, tc := range []struct{ name, loop, want string }{
		{"values", "for _,v:=range src{if v!=0{dst[n]=v;n++}}", "ABC"},
		{"keys", "for i:=range src{if src[i]==0{continue};dst[n]=src[i];n++}", "ABC"},
		{"post", "for i:=0;i<len(src);i++{if src[i]!=0{dst[n]=src[i];n++}}", "ABC"},
		{"prefix", "for i:=range src{if src[i]==0{break};dst[n]=src[i];n++}", "A"},
		{"decrement", "for i:=range len(src){if src[i]!=0{dst[n]=src[i];n++}else if n>0{n--}}", "C"},
		{"before", "for i:=range len(src){if src[i]==0{continue};n++;dst[n-1]=src[i]}", "ABC"},
		{"saved", "size:=len(src);for i:=range size{if src[i]==0{continue};dst[n]=src[i];n++}", "ABC"},
		{"reverse key", "for i:=range len(src){i=len(src)-1-i;dst[n]=src[i];n++}", "C\x00B\x00A"},
		{"reverse source", "for i:=range src{dst[n]=src[len(src)-i-1];n++}", "C\x00B\x00A"},
		{"reverse store", "for i:=range src{dst[len(src)-(i+1)]=src[i];n++}", "C\x00B\x00A"},
		{"key write", "for i:=range src{dst[n]=src[i];n++;i=0}", "A\x00B\x00C"},
		{"no key", "for range src{dst[n]=65;n++}", "AAAAA"},
		{"replacement", "for i:=range src{if src[i]!=0{dst[n]=src[i];n++}};for i:=range n{dst[i]++}", "BCD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", compactSource+tc.loop+`
 return string(dst[:n])
}
func main(){src:=[]byte{65,0,66,0,67};println(compact(src))}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

// A stale relation must never suppress the fault. Do not execute the
// invalid programs. Require both ownership builds to reject them.
func TestCursorCompactionReject(t *testing.T) {
	for _, tc := range []struct{ name, loop string }{
		{"second step", "for i:=range src{dst[n]=src[i];n++;n++}"},
		{"cursor write", "for i:=range src{if i==1{n=len(src)};dst[n]=src[i];n++}"},
		{"key write", "for i:=range src{i=len(src);dst[n]=src[i];n++}"},
		{"reverse past", "for i:=range src{dst[n]=src[len(src)-i];n++}"},
		{"reverse before", "for i:=range src{i=len(src)-2-i;dst[n]=src[i];n++}"},
		{"reverse overwritten", "for i:=range src{i=len(src);i=len(src)-1-i;dst[n]=src[i];n++}"},
		{"reverse shorter", "for i:=range src{j:=len(src)-i-1;dst=dst[:0];dst[j]=src[i];n++}"},
		{"short header", "for i:=range src{if i==1{dst=dst[:0]};dst[n]=src[i];n++}"},
		{"short source", "for i:=range src{if i==1{src=src[:0]};dst[n]=src[i];n++}"},
		{"one past", "for i:=range src{n++;dst[n]=src[i]}"},
		{"stale limit", "limit:=len(src);for i:=range limit{limit=0;dst[limit-1]=src[i];n++}"},
		{"value is not key", "for _,v:=range src{dst[v]=v;n++}"},
		{"existing key", "i:=len(src);for i=range n{};dst[i]=1"},
		{"named limit", "for n=range len(src){dst[n]=src[n]};n+=2"},
		{"zero make", "dst=make([]byte,0);if dst!=nil{dst[0]=1}"},
		{"drop nil", "if len(dst)>0{dst=nil;dst[0]=1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", compactSource+tc.loop+`
 return string(dst[:n])
}
func main(){src:=[]byte{65,0,66,0,67};println(compact(src))}`)
			rejectProfiles(t, dir)
		})
	}
}

// Both the method call and the decrement depend on the left side
// of the loop condition. Neither is valid at the start of the line.
func TestCursorProjectedReads(t *testing.T) {
	src, _, ok := strings.Cut(fieldSpaceProgram(t), "func main()")
	if !ok {
		t.Fatal("missing workload entry")
	}
	dir := setup(t)
	write(t, dir, "main.go", src+`
func(l *line) at(i int) byte {
 if l.buf!=nil{return l.buf[i]}
 return l.input[i]
}
func first(s string) {
 if len(s)>0 {l:=line{input:s};println(l.at(0))}
}
func clean(s string)string{
 l:=line{input:s}
 for i:=range len(s){
 if s[i]=='/'{
 for l.n>0 && l.at(l.n-1)!='.'{l.n--}
 }else{l.put(s[i])}
 }
 return l.text()
}
func main(){first("");first("abc");println(clean("a.bc//d/e"),clean("/p.q//r"),clean("z./foo"),clean("///")=="")}
`)
	checkProfiles(t, dir, "97\na.e p.r z.foo true\n")
}
