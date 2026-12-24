// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

const textUpdateLibrary = `package leaf

func Next(s string) (int, string, error) {
 if len(s)==0{return 0,"",nil}
 return int(s[0]),s[1:],nil
}

func Sum(s string) int {
 n:=0
 for len(s)>0{
  c,tail,err:=Next(s)
  if err!=nil{return -1}
  n+=c
  s=tail
 }
 return n
}

func Format(s string,n int) string {
 for range n{s=s+"!"}
 return s
}

func Tokens(s string,n int)(string,string,error) {
 if len(s)==0{return "","",nil}
 original:=s
 s=s[1:]
 for range n{
  if len(s)==0{break}
  _,remaining,err:=Next(s)
  if err!=nil{return original,"",err}
  s=remaining
 }
 return original,s,nil
}`

func TestTextUpdate(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", textUpdateLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 source:="abcdef"
 println(leaf.Sum(source),leaf.Format(source,3),source)
 a,b,e:=leaf.Tokens(source,2)
 println(a,b,e==nil)
 c,d,f:=leaf.Tokens(source,10)
 println(c,len(d),f==nil)
 var text string
 for range 3{text=text+"!"}
 println(text)
 local:="go"
 saved:=local
 for range 2{local=local+"?"}
 println(local,saved)
 buf:=make([]byte,2)
 buf[0]=97
 buf[1]=98
 t:=string(buf)
 for range 3{t=t+"!"}
 println(t)
}`)
	checkProfiles(t, dir, "597 abcdef!!! abcdef\nabcdef def true\nabcdef 0 true\n!!!\ngo?? go\nab!!!\n")
}

func TestTextUpdateLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
func run(s string,n int)int{
 old:=s[:]
 for i:=range n{
  if i%%2!=0{continue}
  s=s+"!"
  if i==30{return len(old)+len(s)}
 }
 return len(old)+len(s)
}
func main(){
 for range 32 {
  if run(%q,64)!=262162{return}
  if run("x",0)!=2{return}
 }
 println("done")
}`, strings.Repeat("x", 131073)))
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != stats.released || stats.acquired < 32*16 || stats.peakObjects > 4 {
			return fmt.Errorf("unexpected string lifetimes: %+v", stats)
		}
		t.Logf("string replacements: %+v", stats)
		return nil
	})
}

// A source declared outside a loop may be needed by the next iteration.
// A source declared inside acquires a new generation on every back edge.
func TestTextUpdateSources(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func joined(x string)string{
 s:=x+x
 _=len(s)
 var t string
 t=s
 v:=t[:]
 if len(x)!=0{t=x}
 println(v)
 return t
}
func appendText(x string)string{s:=x+x;_=len(s);s+=x;return s}
func overwrite(x string)string{s:=x+x;_=len(s);s=x;return x}
func repeat(x string,n int){
 candidate:=x+"!"
 var out string
 for range n {
  out=candidate
  println(out)
 }
}
func readAfter(x string,read bool){
 candidate:=x+"?"
 var out string
 out=candidate
 if read{println(candidate)}
 println(out)
}
func main(){
 s:="a"
 s+="b"
 println(s)
 println(appendText("a"),overwrite("b"))
 println(joined("x"))
 repeat("a",3)
 readAfter("b",true)
 readAfter("c",false)
}`)
	checkProfiles(t, dir, "ab\naaa b\nxx\nx\na!\na!\na!\nb?\nb?\nc?\n")
}

// Both the result and the source of a projection can have a shorter
// lifetime than the caller's next read. Check all releases, including
// results with empty payloads and stores into an existing owner.
func TestTextUpdateReturns(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", callbackStringLibrary+`
func Join(a,b string)string{return a+b}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func yes()bool{return true}
func no()bool{return false}
func f(x string)string{s:=x+x;return leaf.Trim(s,yes)}
func g(x string)string{s:=x+x;return leaf.Trim(s,no)}
func makeText(s string)string{return leaf.Join(s,s)}
func main(){
 for range 128{
  var s string
  s=makeText("a")
  if s!="aa"{return}
  t:=makeText("a")
  t="b"
  if t!="b"{return}
  u:=f("a")
  v:=leaf.Local("a",yes)
  w:=g("a")
  z:=leaf.Local("a",no)
  if u!=""||v!=""||w!="aa"||z!="a"{return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired < 128*4 || stats.acquired != stats.released || stats.peakObjects > 8 {
			return fmt.Errorf("unexpected return lifetimes: %+v", stats)
		}
		t.Logf("return lifetimes: %+v", stats)
		return nil
	})
}

func TestTextUpdateDecoder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strconv"

func count(s string) int {
	n := 0
	for len(s) > 0 {
		_, _, tail, err := strconv.UnquoteChar(s, '"')
		if err != nil {
			return -1
		}
		s = tail
		n++
	}
	return n
}
func main(){
 println(count(""),count("aπ\\u2665"),count("\\x41z"),count("unfinished\\"))
}`)
	checkProfiles(t, dir, "0 3 2 -1\n")
}

// No suffix may be allocated. The original concatenation must remain
// live until both the parser and the caller have finished reading it.
func TestTextViewDecoderLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "strconv"
func parse(s string) int {
	n:=0
	for len(s)>0 {
		_,_,rest,err:=strconv.UnquoteChar(s,'"')
		if err!=nil{return -1}
		s=rest
		n++
	}
	return n
}
func main(){
	x:=%q
	for range 16{
		s:=x+x
		if parse(s)!=8192 || len(s)!=16384{return}
	}
	println("done")
}`, strings.Repeat("aπz\\x41", 1024)))
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 16 || stats.released != 16 || stats.peakObjects != 1 || stats.peakBytes != 16384 {
			return fmt.Errorf("unexpected parser allocations: %+v", stats)
		}
		t.Logf("parser allocations: %+v", stats)
		return nil
	})
}

// A parser can return a view of caller storage while retiring its
// scratch allocation. Its caller may in turn own a buffer while calling
// the parser. Exercise the same frame with both borrowed and fresh text.
func TestTextFrame(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import (
	"strconv"
	"unicode/utf8"
)

func Cut(s string, n int) (string, int, string, error) {
	if n < 0 || n > 1<<20 { return "", 0, "", strconv.ErrSyntax }
	b := make([]byte, n)
	if len(s) == 0 { return "", len(b), s, nil }
	count := copy(b, s)
	return s[:1], count, s[1:], nil
}

func Decode(s string, n int) (string, error) {
	if n < 0 || n > 1<<20 { return "", strconv.ErrSyntax }
	b := make([]byte, 0, n)
	for len(s) > 0 {
		r, multi, rest, err := strconv.UnquoteChar(s, '"')
		if err != nil { return "", err }
		if r < utf8.RuneSelf || !multi {
			b = append(b, byte(r))
		} else {
			b = utf8.AppendRune(b, r)
		}
		s = rest
	}
	return string(b), nil
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func check(input string, n int) bool {
	if n < 0 || n > 1<<20 { return false }
	b := make([]byte, n)
	first, copied, tail, err := leaf.Cut(input, n)
	if err != nil || first != "!" || copied != min(n, len(input)) { return false }
	text, parseErr := leaf.Decode(tail, n)
	if parseErr != nil || text != "GO!î世界" { return false }
	count := copy(b, text)
	return count == min(len(text), n) && len(first) == 1
}

func main() {
	x := "!"
	for i := range 32 {
		input := x + "GO\\x21\\u00ee世界"
		if !check(input, i) { return }
		s, err := leaf.Decode("unfinished\\", i)
		if len(s)!=0 || err==nil { return }
	}
	if !check("!GO\\x21\\u00ee世界", 131073) { return }
	println("done")
}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 6 || stats.peakBytes < 2*131073 {
			return fmt.Errorf("unexpected frame lifetimes: %+v", stats)
		}
		t.Logf("frame lifetimes: %+v", stats)
		return nil
	})
}
