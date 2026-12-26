// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestReaderCursor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("strings";"io")
func main(){
 r:=strings.NewReader("abcde")
 println(r.Len(),r.Size())
 p:=make([]byte,3)
 n,e:=r.Read(p[:0])
 println(n,e==nil,r.Len())
 a,b:=r.ReadByte()
 println(a,b==nil,r.Len())
 c:=r.UnreadByte()
 d:=r.UnreadByte()
 println(c==nil,d!=nil,r.Len())
 k,f:=r.ReadAt(p,4)
 println(k,f==io.EOF,p[0],r.Len())
 k,f=r.ReadAt(p,-1)
 println(k,f!=nil,r.Len())
 pos,g:=r.Seek(-2,io.SeekEnd)
 println(pos,g==nil,r.Len())
 n,e=io.ReadFull(r,p)
 println(n,e==io.ErrUnexpectedEOF,p[0],p[1],r.Len())
 n,e=r.Read(p)
 println(n,e==io.EOF,r.Len())
 pos,g=r.Seek(2,io.SeekStart)
 println(pos,g==nil)
 m,h:=io.Copy(io.Discard,r)
 println(m,h==nil,r.Len())
 m,h=io.Copy(io.Discard,r)
 println(m,h==nil)
}`)
	checkProfiles(t, dir, "5 5\n0 true 5\n97 true 4\ntrue true 5\n1 true 101 5\n0 true 5\n3 true 2\n2 true 100 101 0\n0 true 0\n2 true\n3 true 0\n0 true\n")
}

func TestReaderWriteCount(t *testing.T) {
	for _, tc := range []struct{ name, write, extra, want string }{
		{"full", "return len(p),nil", "", "3 false false 0"},
		{"short", "return 0,nil", "", "0 true false 3"},
		{"failure", "return 0,io.ErrClosedPipe", "", "0 false true 3"},
		{"string", "return 0,nil", "func(sinkZero)WriteString(s string)(int,error){return len(s),io.ErrClosedPipe}", "3 false true 0"},
		{"copy", "b:=make([]byte,1);return copy(b,p),nil", "", "1 true false 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "sink/sink.go", `package sink
import "io"
var Output io.Writer=sinkZero{}
type sinkZero struct{}
func(sinkZero) Write(p []byte)(int,error){`+tc.write+`}
`+tc.extra)
			write(t, dir, "main.go", `package main
import("io";"strings";"example.org/check/sink")
func main(){
 r:=strings.NewReader("abc")
 n,e:=io.Copy(sink.Output,r)
 println(n,e==io.ErrShortWrite,e==io.ErrClosedPipe,r.Len())
}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestReaderWriteCountReject(t *testing.T) {
	for _, tc := range []struct{ name, method string }{
		{"large", "return len(s)+1,nil"},
		{"negative", "return -1,io.ErrShortWrite"},
		{"nonempty only", "return 1,nil"},
		{"mixed", "if len(s)>2{return len(s),nil};return -1,nil"},
		{"replacement", "s=\"long replacement\";return len(s),nil"},
		{"increment", "n:=len(s);n++;return n,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "sink/sink.go", `package sink
import "io"
type Output int
func(Output) Write(p []byte)(int,error){return 0,io.ErrShortWrite}
func(Output) WriteString(s string)(int,error){`+tc.method+`}`)
			write(t, dir, "main.go", `package main
import("io";"strings";"example.org/check/sink")
func main(){
 r:=strings.NewReader("abc")
 n,e:=io.Copy(sink.Output(0),r)
 println(n,e==nil)
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestTextRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "cursor/cursor.go", `package cursor
type Cursor struct{s string; i int}
func New(s string)*Cursor{return &Cursor{s:s,i:1}}
func(p *Cursor) Advance()int{p.i++;return len(p.s)-p.i}`)
	write(t, dir, "main.go", `package main
import "example.org/check/cursor"
var title="four"
func main(){
 a:=cursor.New("three")
 b:=cursor.New(title)
 println(a.Advance(),b.Advance(),a.Advance())
}`)
	checkProfiles(t, dir, "3 2 2\n")
}

func TestTextRecordReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"field store", `p:=newCursor("abc");p.s=text;println(p.Len())`},
		{"rebind", `p:=newCursor("abc");p=newCursor("def");println(p.Len())`},
		{"address", `p:=newCursor("abc");x:=&p.s;println(len(*x))`},
		{"borrow twice", `p:=newCursor("abc");two(p,p)`},
		{"borrow alias", `p:=newCursor("abc");q:=p;two(p,q)`},
		{"capture", `p:=newCursor("abc");f:=func(){println(p.Len())};f()`},
		{"delayed", `p:=newCursor("abc");defer p.Len()`},
		{"indirect", `f:=newCursor;fp:=&f;p:=(*fp)("abc");println(p.Len())`},
		{"returned", `p:=newCursor("abc");q:=escape(p);println(q.Len())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			helper := ""
			if tc.name == "returned" {
				helper = "func escape(p *cursor)*cursor{return p}"
			}
			write(t, dir, "main.go", `package main
type cursor struct{s string;i int}
func newCursor(s string)*cursor{return &cursor{s,0}}
func(p *cursor) Len()int{return len(p.s)}
func two(a,b *cursor){a.i++;b.i++}
`+helper+"\nfunc run(text string){"+tc.body+"}\nfunc main(){run(\"test\")}")
			rejectProfiles(t, dir)
		})
	}
}

func TestReaderBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("strings";"io")
func read(s string){
 r:=strings.NewReader(s)
 b:=make([]byte,2)
 n,e:=io.ReadFull(r,b)
 println(n,e==nil,b[0],r.Len())
}
func main(){
 b:=make([]byte,50000)
 b[0]=65
 b[1]=66
 s:=string(b)
 r:=strings.NewReader(s[1:])
 b[1]=0
 read(s)
 n,e:=r.ReadByte()
 println(n,e==nil,r.Len())
 m,f:=io.Copy(io.Discard,r)
 println(m,f==nil,r.Len())
}`)
	checkProfiles(t, dir, "2 true 65 49998\n66 true 49998\n49998 true 0\n")
}

func TestReaderBorrowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"escape", "return r"},
		{"closure", "f:=func(){println(r.Len())};f()"},
		{"defer", "defer r.Len()"},
		{"deferred alias", "other:=r;defer other.Len()"},
		{"save", "out=r"},
		{"nested field", "h:=&holder{r:r};println(h.r.Len())"},
		{"send", "ch:=make(chan *strings.Reader,1);ch<-r"},
		{"worker", "go r.Len()"},
		{"conditional reset", `if len(s)>0{r.Reset("changed")};println(r.Len())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			head := ""
			tail := ""
			if tc.name == "escape" {
				head = " *strings.Reader"
			}
			if tc.name == "save" {
				tail = "var out *strings.Reader"
			}
			write(t, dir, "main.go", `package main
import "strings"
type holder struct{r *strings.Reader}
`+tail+`
func run(s string)`+head+`{
 text:=s+s
 r:=strings.NewReader(text)
 `+tc.body+`
}
func main(){run("abc")}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestReaderTemporary(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("strings";"io")
func run(s string){
 n,e:=io.Copy(io.Discard,strings.NewReader(s))
 println(n,e==nil)
}
func main(){
 b:=make([]byte,10000)
 b[0]=65
 b[1]=66
 s:=string(b)
 buf:=make([]byte,2)
 n,e:=io.ReadFull(strings.NewReader(s),buf)
 println(n,e==nil,buf[0])
 run(s)
 m,f:=io.Copy(io.Discard,strings.NewReader(s[1:]))
 println(m,f==nil)
 println(strings.NewReader("abc").Len())
}`)
	checkProfiles(t, dir, "2 true 65\n10000 true\n9999 true\n3\n")
}

// Exercise a user-defined record with two independent input roots.
// The method must not retain either header across its return.
func TestTextRecordViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type pair struct{left,right string}
func (p *pair) score()int{
 a:=p.left
 b:=p.right
 return len(a)*2+len(b)
}
func run(s string){
 a:=s+s
 b:=s+s+s
 if len(a)<2||len(b)<3{return}
 p:=&pair{a[1:],b[2:]}
 println(p.score(),p.score())
}
func main(){run("abcd")}`)
	checkProfiles(t, dir, "24 24\n")
}

func TestTextFieldEscapeReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"direct return", "func get(r *cursor)string{return r.s}", "println(get(r))"},
		{"copied return", "func get(r *cursor)string{x:=r.s;y:=x;return y}", "println(get(r))"},
		{"substring return", "func get(r *cursor)string{x:=r.s;return x[1:]}", "println(get(r))"},
		{"header write", "func set(r *cursor){r.s=\"other\"}", "set(r)"},
		{"defer local", "func use(r *cursor){println(len(r.s))}", "defer use(r)"},
		{"defer temporary", "func use(r *cursor){println(len(r.s))}", "use(r);defer use(&cursor{s:text})"},
		{"nested defer", "func use(r *cursor){println(len(r.s))};func pass(r *cursor){defer use(r)}", "pass(r)"},
		{"address", "func use(r *cursor){p:=&r.s;println(len(*p))}", "use(r)"},
		{"capture view", "func use(r *cursor){x:=r.s;f:=func(){println(len(x))};f()}", "use(r)"},
		{"global view", "var name string;func use(r *cursor){x:=r.s;name=x}", "use(r)"},
		{"replace view", "func use(r *cursor){x:=r.s;x=\"x\";println(x)}", "use(r)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type cursor struct{s string}
`+tc.decl+`
func run(s string){
 text:=s+s
 r:=&cursor{s:text}
 `+tc.body+`
}
func main(){run("go")}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestReaderRunes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("strings"; "io")
func next(r *strings.Reader)(rune,int,error){return r.ReadRune()}
func main(){
 r:=strings.NewReader("€\xff𝄞")
 ch,n,e:=next(r)
 println(ch,n,e==nil,r.Len())
 f:=r.UnreadRune()
 g:=r.UnreadRune()
 println(f==nil,g!=nil,r.Len())
 _,_,e=r.ReadRune()
 ch,n,e=r.ReadRune()
 println(ch,n,e==nil,r.Len())
 x,y,z:=r.ReadRune()
 println(x,y,z==nil,r.Len())
 x,y,z=r.ReadRune()
 println(x,y,z==io.EOF,r.Len())
 h:=r.UnreadRune()
 println(h!=nil)
}`)
	checkProfiles(t, dir, "8364 3 true 5\ntrue true 8\n65533 1 true 4\n119070 4 true 0\n0 0 true 0\ntrue\n")
}

func TestReaderTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("strings"; "io")
func transfer(s string) (int64,error){
 r:=strings.NewReader(s)
 return io.Copy(io.Discard,r)
}
func main(){
 n,e:=transfer("check")
 println(n,e==nil)
}`)
	checkProfiles(t, dir, "5 true\n")
}
