// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBuilder(t *testing.T) {
	testBuilder(t, "strings", "strings.Builder")
}

func TestBytesBuffer(t *testing.T) {
	testBuilder(t, "bytes", "bytes.Buffer")
}

func testBuilder(t *testing.T, pkg, typ string) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `p:=&b;p.WriteByte(1);if b.Len()==1{println("ok")}`},
		{"chain", `p:=&b;q:=p;r:=q;q.WriteString("abc");n,e:=r.WriteRune('π');if n==2&&e==nil&&b.Len()==5&&p.String()=="abcπ"{println("ok")}`},
		{"new", `p:=new(accumulator);q:=p;p.WriteString("abc");s:=q.String();q.Reset();p.WriteByte(65);if s=="abc"&&q.String()=="A"&&b.Len()==0{println("ok")}`},
		{"literal", `p:=&accumulator{};p.WriteString("xy");b.WriteString(p.String());if p.Len()==2&&b.String()=="xy"{println("ok")}`},
		{"loop binding", `for i:=range 64{p:=new(accumulator);p.WriteByte(byte(i));if p.Len()!=1{return};b.WriteByte(1)};if b.Len()==64{println("ok")}`},
		{"mixed", `p:=&b;b.WriteByte(65);if n,e:=p.WriteString("xy");n==2&&e==nil&&b.String()=="Axy"{println("ok")}`},
		{"shadow pointer", `p:=&b;{p:=new(accumulator);p.WriteByte(1);if p.Len()!=1{return}};if p.Len()==0{println("ok")}`},
		{"reset", `b.WriteString("abcd");s:=b.String();b.Reset();b.WriteByte(1);t:=b.String();if b.Len()==1&&s=="abcd"&&t=="\x01"{println("ok")}`},
		{"repeated reset", `for i:=range 2048{b.Reset();b.WriteByte(byte(i));b.WriteString("ab")};s:=b.String();if s=="\xffab"{println("ok")}`},
		{"conditional", `if n,e:=b.WriteString("abc"); n==3&&e==nil&&b.Len()==3{println("ok")}`},
		{"prefix", `p:=[]byte{1,2,3};n,e:=b.Write(p[1:]);if n==2&&e==nil&&b.Len()==2{println("ok")}`},
		{"rune", `n,e:=b.WriteRune('🌍');b.WriteRune(-1);b.WriteRune('π');s:=b.String();if n==4&&e==nil&&s=="🌍�π"{println("ok")}`},
		{"rune loop", `for i:=range 128{b.WriteRune(rune(i))};if b.Len()==128{println("ok")}`},
		{"discard", `b.Len();b.String();println("ok")`},
		{"count", `n,e:=b.WriteString("hello");if e==nil&&n==5&&b.Len()==5{println("ok")}`},
		{"bytes", `p:=[]byte{1,2,3};n,e:=b.Write(p);if e==nil&&n==3&&b.Len()==3{println("ok")}`},
		{"blank count", `_,e:=b.WriteString("hello");if e==nil&&b.Len()==5{println("ok")}`},
		{"blank error", `n,_:=b.WriteString("abc");if n==3&&b.Len()==3{println("ok")}`},
		{"byte error", `e:=b.WriteByte('a');if e==nil&&b.Len()==1{println("ok")}`},
		{"parallel snapshots", `p:=&b;b.WriteString("abc");s,e,t:=p.String(),b.WriteByte('d'),p.String();p.Reset();if e==nil&&s=="abc"&&t=="abcd"{println("ok")}`},
		{"parallel pair", `b.WriteByte(65);s,t:=b.String(),b.String();b.Reset();if s=="A"&&t=="A"{println("ok")}`},
		{"parallel mixed snapshot", `var e error;e,s:=b.WriteByte(65),b.String();if e==nil&&s=="A"{println("ok")}`},
		{"parallel offset", `k:=3;b.WriteString("abc");e,s:=b.WriteByte(65),b.String();if e==nil&&len(s)==k+1&&s[k]==65{println("ok")}`},
		{"parallel reversed guard", `k:=2;b.WriteString("ab");e,s:=b.WriteByte(66),b.String();if e!=nil||1+k!=len(s)||s[k]!=66{return};println("ok")`},
		{"parallel shadow", `s:="old";{t,e,s:=b.String(),b.WriteByte(byte(len(s))),b.String();if e!=nil||t!=""||len(s)!=1||s[0]!=3{return}};if s=="old"{println("ok")}`},
		{"parallel discard", `_,_=b.String(),b.WriteByte(1);if b.Len()==1{println("ok")}`},
		{"parallel loop", `for i:=range 256{b.Reset();e,s:=b.WriteByte(byte(i)),b.String();if e!=nil||len(s)!=1||s[0]!=byte(i){return}};println("ok")`},
		{"parallel order", `p:=&b;before,e,mid,f,after:=p.Len(),b.WriteByte('a'),b.Len(),p.WriteByte('b'),p.Len();if before==0&&e==nil&&mid==1&&f==nil&&after==2&&b.String()=="ab"{println("ok")}`},
		{"parallel mixed", `b.WriteByte('a');n:=98;n,e,old:=b.Len(),b.WriteByte(byte(n)),n+1;if e==nil&&n==1&&old==99&&b.String()=="ab"{println("ok")}`},
		{"parallel repeated", `n:=9;n,_,n=b.Len(),b.WriteByte(65),b.Len();if n==1{println("ok")}`},
		{"parallel conditional", `if e,n:=b.WriteByte('a'),b.Len()+b.Len();e==nil&&n==2{println("ok")}`},
		{"parallel buffers", `var a accumulator;_,_,_=a.WriteByte('a'),b.WriteByte(byte(a.Len())),a.WriteByte('b');if b.String()=="\x01"&&a.String()=="ab"{println("ok")}`},
		{"if byte", `if err:=b.WriteByte(5);err==nil{if b.Len()==1{println("ok")}}`},
		{"shadow", `b.WriteByte('x');{var b accumulator;b.WriteString("yy");if b.Len()!=2{return}};if b.Len()==1{println("ok")}`},
		{"branch", `for i:=range 100{if i&1==1{b.Reset()};b.WriteByte('a')};if b.Len()==1{println("ok")}`},
		{"empty", `s:=b.String();if len(s)==0&&b.Len()==0{println("ok")}`},
		{"snapshot", `b.WriteString("hello");old:=b.String();b.WriteByte('!');p:=[]byte{1,2};b.Write(p);p[0]=99;now:=b.String();if b.Len()==8&&old=="hello"&&now=="hello!\x01\x02"{println("ok")}`},
		{"independent", `var a accumulator;b.WriteString("ab");s:=b.String();a.WriteString(s);a.WriteString(s);b.WriteString(s);one:=a.String();two:=b.String();if one==two&&one=="abab"{println("ok")}`},
		{"loop", `for i:=range 10000{b.WriteByte(byte(i))};v:=b.String();if len(v)==10000&&v[9999]==15{println("ok")}`},
		{"nested length", `b.WriteString("abcd");b.WriteByte(byte(b.Len()));s:=b.String();if s=="abcd\x04"{println("ok")}`},
		{"repeated writes", `for range 4096{b.WriteString("abc")};if b.Len()==12288{println("ok")}`},
		{"empty writes", `p:=[]byte{};n,e:=b.Write(p);m,f:=b.WriteString("");if n==0&&m==0&&e==nil&&f==nil&&b.Len()==0{println("ok")}`},
		{"reassign", `n,e:=b.WriteString("ab");if e!=nil||n!=2{return};n,e=b.WriteRune('π');if e==nil&&n==2&&b.Len()==4{println("ok")}`},
		{"declared", `var n int;var e error;n,e=b.WriteRune(-1);if e==nil&&n==3&&b.Len()==3{println("ok")}`},
		{"mixed error", `e:=b.WriteByte('a');if e!=nil{return};n,e:=b.WriteString("bc");if n==2&&e==nil&&b.Len()==3{println("ok")}`},
		{"mixed count", `n:=2;p:=[]byte{1,2,3};n,e:=b.Write(p[1:n]);if e==nil&&n==1&&b.Len()==1{println("ok")}`},
		{"byte reassign", `e:=b.WriteByte('a');if e!=nil{return};e=b.WriteByte('b');if e==nil&&b.Len()==2{println("ok")}`},
		{"discard writes", `_,_=b.WriteRune('π');_=b.WriteByte(1);if b.Len()==3{println("ok")}`},
		{"if reassign", `var e error;for range 8{if _,e=b.WriteString("abc");e!=nil{return}};if b.Len()==24{println("ok")}`},
		{"loop count", `n:=0;for range 8{if n,_=b.WriteString("abc");n!=3{return}};if n==3&&b.Len()==24{println("ok")}`},
		{"copy input", `p:=[]byte{1,2,3};b.Write(p);p[0]=9;v:=b.String();if v=="\x01\x02\x03"{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "`+pkg+`"
type accumulator = `+typ+`
func main(){var b accumulator;`+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestBuilderReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Row(s string,n int) string{
 var b strings.Builder
 for range n{b.WriteString(s);b.WriteByte(',')}
 return b.String()
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){s:=leaf.Row("Ω",4096);if len(s)==12288&&s[0]==206&&s[12287]==','{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBuilderReject(t *testing.T) {
	testBuilderReject(t, "strings", "strings.Builder")
}

func TestBytesBufferReject(t *testing.T) {
	testBuilderReject(t, "bytes", "bytes.Buffer")
}

func testBuilderReject(t *testing.T, pkg, typ string) {
	for _, tc := range []struct{ name, body string }{
		{"copy", `other:=b;other.WriteByte(1)`},
		{"reassign", `p:=&b;var a accumulator;p=&a;p.WriteByte(1)`},
		{"reassign source", `p:=&b;q:=p;p=new(accumulator);p.WriteByte(1);q.WriteByte(2)`},
		{"set nil", `p:=new(accumulator);p=nil;p.WriteByte(1)`},
		{"indirect store", `p:=&b;q:=&p;*q=new(accumulator);p.WriteByte(1)`},
		{"copy through pointer", `p:=&b;v:=*p;v.WriteByte(1)`},
		{"initialized copy", `p:=new(b);p.WriteByte(1)`},
		{"pointer worker", `p:=new(accumulator);go p.WriteByte(1)`},
		{"pointer defer", `p:=&accumulator{};defer p.WriteByte(1)`},
		{"pointer capture", `p:=&b;f:=func(){p.WriteByte(1)};f()`},
		{"pointer identity", `p:=new(accumulator);q:=p;println(p==q)`},
		{"pointer escape", `p:=new(accumulator);_ = any(p)`},
		{"address", `p:=&b;if p==&b{println("same")}`},
		{"capture", `f:=func()int{return b.Len()};println(f())`},
		{"parallel indexed", `var a [8]int;_,a[0]=b.WriteByte(1),b.Len()`},
		{"parallel indirect", `var e error;p:=&e;*p,_=b.WriteByte(1),b.Len()`},
		{"parallel address", `var n int;p:=&n;n,_=b.Len(),b.WriteByte(1);println(*p)`},
		{"parallel owner", `s:=b.String();e,s:=b.WriteByte(1),b.String();if e==nil{println(s)}`},
		{"parallel capture", `s,e:=b.String(),b.WriteByte(1);f:=func(){println(s)};if e==nil{f()}`},
		{"parallel address of snapshot", `s,e:=b.String(),b.WriteByte(1);p:=&s;if e==nil{println(*p)}`},
		{"indexed count", `var a [8]int;a[b.Len()],_=b.WriteRune('a')`},
		{"field count", `var s struct{N int};s.N,_=b.WriteRune('a')`},
		{"indirect count", `n:=0;p:=&n;*p,_=b.WriteRune('a')`},
		{"boxed error", `var v any;v=b.WriteByte(1);println(v==nil)`},
		{"nil pointer", `var p *accumulator;println(p.String())`},
		{"defer", `defer b.WriteByte(1)`},
		{"worker", `go b.WriteString("more")`},
		{"method value", `f:=b.String;s:=f();println(s)`},
		{"interface", `var w interface{ WriteByte(byte)error }=&b;w.WriteByte(1)`},
		{"array", `var a [1]accumulator;a[0]=b;a[0].Reset()`},
		{"escape", `_ = any(&b)`},
		{"late copy", `other:=b;_ = other.Len()`},
		{"reset copy", `b.Reset();v:=b;v.WriteByte(1)`},
		{"go closure", `go func(){b.WriteByte(1)}()`},
		{"deferred closure", `defer func(){b.WriteByte(1)}()`},
		{"aliased method", `x:=&b;f:=x.Len;println(f())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "`+pkg+`"
type accumulator = `+typ+`
func main(){var b accumulator;b.WriteString("hello");`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestBuilderLibraryEncoding(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Encode(r rune)string{
	var b strings.Builder
	b.WriteRune(r)
	return b.String()
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a:=leaf.Encode(-1)
	b:=leaf.Encode(0xd800)
	c:=leaf.Encode(0x10ffff)
	d:=leaf.Encode(0x110000)
	if a=="�"&&b==a&&d==a&&c=="\U0010ffff"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBuilderArgumentEvaluation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func next(p *int)byte{*p++;return byte(*p)}
func main(){
	var b strings.Builder
	n:=0
	err:=b.WriteByte(next(&n))
	s:=b.String()
	if err==nil&&n==1&&s=="\x01"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBytesBufferSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "bytes"
func Row(s string) string {
	var b bytes.Buffer
	b.WriteString(s)
	b.WriteRune(-1)
	v:=b.String()
	b.Reset()
	b.WriteByte(1)
	return v
}`)
	write(t, dir, "main.go", `package main
import ("bytes";"strings";"example.org/check/leaf")
func main(){
	var a strings.Builder
	var b bytes.Buffer
	s:=leaf.Row("row")
	a.WriteString(s)
	b.WriteString(s)
	a.WriteRune('π')
	b.WriteRune('π')
	x:=a.String()
	y:=b.String()
	if x==y&&x=="row�π"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A failing source expression must leave both the receiver and the
// destination count unmodified. The defer observes the old count.
func TestBuilderWriteRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func run(i int) {
	var b bytes.Buffer
	n,err:=b.WriteString("abc")
	if err!=nil || n!=3 {return}
	defer func(){if recover()!=nil && n==3 {println("recovered")}}()
	p:=[]byte{65,66}
	n,err=b.Write(p[:i])
	if err==nil && n==1 && b.Len()==4 {println("ok")}
}
func main(){run(-1);run(1);run(3)}`)
	checkProfiles(t, dir, "recovered\nok\nrecovered\n")
}

// A failing call precedes all stores. Since the defer captures n by
// reference, walk also saves the later slice read before writing n.
// A division on independent scalars can fail after n has changed.
func TestBuilderParallelRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func divide(i int) int { return 16/i }
func run(i int, mode int) {
	var b bytes.Buffer
	b.WriteString("abc")
	n:=17
	var err error
	var m int
	defer func(){if recover()!=nil {println("recovered",n)}}()
	p:=[]byte{65,66}
	if mode==0 {
		n,err,m=b.Len(),b.WriteByte(p[i]),divide(i)
	} else if mode==1 {
		n,err,m=b.Len(),b.WriteByte(65),int(p[i])
	} else {
		n,err,m=b.Len(),b.WriteByte(p[i]),16/i
	}
	if err==nil {println(n,b.Len(),m)}
}
func main(){run(0,0);run(2,1);run(0,2);run(2,2);run(1,0)}`)
	checkProfiles(t, dir, "recovered 17\nrecovered 17\nrecovered 3\nrecovered 17\n3 4 16\n")
}

func TestBytesBufferView(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nil", `b.WriteString("");b.Write(nil);if b.Bytes()==nil{println("ok")}`},
		{"empty", `b.WriteByte(1);b.Reset();p:=b.Bytes();if p!=nil&&len(p)==0{println("ok")}`},
		{"parallel view", `p:=&b;e,v:=p.WriteByte(65),b.Bytes();v[0]=66;if e==nil&&p.String()=="B"{println("ok")}`},
		{"parallel snapshot", `b.WriteString("abc");s,v:=b.String(),b.Bytes();v[0]=65;if s=="abc"&&b.String()=="Abc"{println("ok")}`},
		{"snapshot", `b.WriteString("abc");s:=b.String();p:=b.Bytes();p[0]='A';if s=="abc"&&b.String()=="Abc"{println("ok")}`},
		{"direct", `b.WriteString("abc");b.Bytes()[1]='A';if b.String()=="aAc"{println("ok")}`},
		{"views", `b.WriteString("abc");p:=b.Bytes();q:=b.Bytes();q[1]='A';if p[1]=='A'{println("ok")}`},
		{"range", `b.WriteString("abc");n:=0;for _,c:=range b.Bytes(){n+=int(c)};if n==294{println("ok")}`},
		{"copy", `b.WriteString("abc");copy(b.Bytes(),[]byte{65});p:=make([]byte,3);copy(p,b.Bytes());if string(p)=="Abc"{println("ok")}`},
		{"clear", `b.WriteString("abc");clear(b.Bytes());if b.Bytes()[0]==0{println("ok")}`},
		{"bounded", `b.WriteString("abc");p:=b.Bytes();q:=p[:len(p):len(p)];if cap(q)==3{println("ok")}`},
		{"read", `b.WriteString("abc");if bytes.Equal(b.Bytes(),[]byte{97,98,99}){println("ok")}`},
		{"pointer view", `p:=&b;q:=p;q.WriteString("abc");a:=p.Bytes();a[1]=65;b.WriteByte(68);if q.String()=="aAcD"{println("ok")}`},
		{"end of borrow", `b.WriteString("abc");p:=b.Bytes();p[0]=65;b.WriteByte(68);if b.String()=="AbcD"{println("ok")}`},
		{"overlap", `b.WriteString("abc");n,e:=b.Write(b.Bytes());if n==3&&e==nil&&b.String()=="abcabc"{println("ok")}`},
		{"growth", `b.WriteString("abc");for range 16{b.Write(b.Bytes())};if b.Len()==196608{println("ok")}`},
		{"clone", `b.WriteString("abc");p:=bytes.Clone(b.Bytes());b.Reset();b.WriteByte(1);if string(p)=="abc"{println("ok")}`},
		{"discard", `b.Bytes();println("ok")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "bytes"
func main(){var b bytes.Buffer;`+tc.body+`}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestBytesBufferViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"parallel live view", `v,e:=b.Bytes(),b.WriteByte(1);if e==nil{println(v[0])}`},
		{"parallel capacity", `e,v:=b.WriteByte(1),b.Bytes();if e==nil{println(cap(v))}`},
		{"parallel rebind", `v:=b.Bytes();e,v:=b.WriteByte(1),b.Bytes();if e==nil{println(v[0])}`},
		{"parallel growth", `v:=b.Bytes();e,n:=b.WriteByte(1),b.Len();if e==nil{println(n,v[0])}`},
		{"capacity", `println(cap(b.Bytes()))`},
		{"suffix", `p:=b.Bytes();q:=p[1:];println(cap(q))`},
		{"field", `type record struct{p []byte};r:=record{b.Bytes()};println(cap(r.p))`},
		{"callee", `p:=b.Bytes();println(spare(p))`},
		{"returned header", `p:=b.Bytes();q:=suffix(p);println(cap(q))`},
		{"bounds", `p:=b.Bytes();q:=p[:32];println(q[27])`},
		{"maximum", `p:=b.Bytes();q:=p[:1:32];println(cap(q))`},
		{"growth", `p:=b.Bytes();b.WriteByte(1);p[0]=1;println(b.Bytes()[0])`},
		{"encoded growth", `p:=b.Bytes();b.WriteRune(256);p[0]=1;println(b.Bytes()[0])`},
		{"converted header", `type data []byte;p:=data(b.Bytes());b.WriteString("abcdefgh");println(string(p))`},
		{"field growth", `type record struct{p []byte};r:=record{b.Bytes()};b.WriteString("abcdefgh");println(string(r.p))`},
		{"self snapshot growth", `p:=&b;a:=p.Bytes();b.WriteString(p.String());println(string(a))`},
		{"pointer growth", `p:=&b;a:=p.Bytes();b.WriteByte(1);println(a[0])`},
		{"pointer cap", `p:=&b;println(cap(p.Bytes()))`},
		{"alias", `p:=b.Bytes();q:=p;b.Reset();b.WriteByte(1);println(q[0])`},
		{"address", `p:=&b.Bytes()[0];b.WriteByte(1);*p=1;println(b.Bytes()[0])`},
		{"append", `p:=b.Bytes();p=append(p,1);println(len(p))`},
		{"capture", `p:=b.Bytes();f:=func()int{return cap(p)};println(f())`},
		{"defer", `defer use(b.Bytes());b.WriteString("abcdefgh")`},
		{"nil receiver", `var p *bytes.Buffer;println(p.Bytes()==nil)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "bytes"
func use(p []byte){println(p[0])}
func spare(p []byte)int{return cap(p)}
func suffix(p []byte)[]byte{return p[1:]}
func main(){var b bytes.Buffer;b.WriteString("abc");`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestBytesBufferViewWithClone(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){
	var b bytes.Buffer
	b.WriteString("abc")
	p:=b.Bytes()
	p[0]='A'
	q:=bytes.Clone(b.Bytes())
	b.Reset()
	b.WriteByte('x')
	println(string(q))
}`)
	checkProfiles(t, dir, "Abc\n")
}

// The same rule must apply to a growing local without a method call.
func TestLiveViewWithClone(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){
	var s []byte
	s=append(s,"abcdef"...)
	p:=s[1:]
	q:=bytes.Clone(p)
	s=s[:0]
	s=append(s,"uvwxyz"...)
	if string(q)=="bcdef"&&string(s)=="uvwxyz"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// The same template has independent specializations. A writer without
// WriteString must still use Write and preserve its actual count and error.
func TestBuilderForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "bridge/bridge.go", `package bridge
import "io"
func Write(w io.Writer,s string)(int,error){return io.WriteString(w,s)}
func Bytes(w io.Writer,p []byte)(int,error){return w.Write(p)}`)
	write(t, dir, "main.go", `package main
import (
 "bytes"
 "io"
 "strings"
 "example.org/check/bridge"
)
type short int
func(short) Write(p []byte)(int,error){return 1,io.ErrShortWrite}
func send(w io.Writer,s string)(int,error){return bridge.Write(w,s)}
func input()string{println("once");return "aπ"}
func main(){
 var a bytes.Buffer
 var b strings.Builder
 n,e:=send(&a,input())
 m,f:=send(&b,"b")
 k,g:=send(short(0),"abc")
 p:=[]byte{67,68}
 i,h:=bridge.Bytes(&a,p)
 p[0]=0
 j,z:=io.WriteString(&b,"")
 s:=a.String()
 t:=b.String()
 if e==nil&&f==nil&&g==io.ErrShortWrite&&h==nil&&z==nil&&s=="aπCD"&&t=="b"{println(n,m,k,i,j)}
}`)
	checkProfiles(t, dir, "once\n3 1 1 2 0\n")
}

func TestBuilderForwardUse(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `p:=&b;n,e:=io.WriteString(p,"hi");if n==2&&e==nil&&b.String()=="hi"{println("ok")}`},
		{"fresh", `p:=new(bytes.Buffer);q:=p;n,e:=send(q,"hi");if b.Len()==0&&e==nil&&n==2&&p.String()=="hi"{println("ok")}`},
		{"only call", `n,e:=io.WriteString(&b,"hi");if e==nil&&n==2{println("ok")}`},
		{"conditional", `if n,e:=io.WriteString(&b,"hi");e==nil&&n==2&&b.Len()==2{println("ok")}`},
		{"loop", `for range 64{io.WriteString(&b,"hi")};if b.Len()==128{println("ok")}`},
		{"snapshot", `io.WriteString(&b,"hi");s:=b.String();io.WriteString(&b,s);b.Reset();io.WriteString(&b,"!");if s=="hi"&&b.Len()==1{println("ok")}`},
		{"guard", `n,e:=send(&b,"hi");if e==nil&&n==2&&b.Len()==2{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("io";"bytes")
func send(w io.Writer,s string)(int,error){
 if x,ok:=w.(io.StringWriter);ok{return x.WriteString(s)}
 return 0,io.ErrShortWrite
}
func main(){var b bytes.Buffer;`+tc.body+`}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestBuilderForwardReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, body string }{
		{"unused", "return 0,nil", "send(&b,s)"},
		{"reassigned", "", "p:=&b;p=nil;io.WriteString(p,s)"},
		{"defer", "", "defer io.WriteString(&b,s)"},
		{"worker", "", "go io.WriteString(&b,s)"},
		{"nil", "", "var p *bytes.Buffer;io.WriteString(p,s);println(b.Len())"},
		{"deferred effect", "defer println(s);return io.WriteString(w,s)", "send(&b,s)"},
		{"cycle", "return send(w,s)", "send(&b,s)"},
		{"function value", "return io.WriteString(w,s)", "f:=send;fp:=&f;(*fp)(&b,s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			helper := tc.helper
			if helper != "" {
				helper = "func send(w io.Writer,s string)(int,error){" + helper + "}"
			}
			write(t, dir, "main.go", `package main
import ("io";"bytes")
`+helper+`
func main(){var b bytes.Buffer;s:="abc";`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// A pointer copy does not create another release obligation. The
// last use of the view must precede the write through the other pointer.
func TestBuilderPointer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"io")
func main(){
 p:=new(bytes.Buffer)
 q:=p
 io.WriteString(q,"abc")
 view:=p.Bytes()
 view[0]='A'
 q.WriteByte('!')
 println(p.String())
}`)
	checkProfiles(t, dir, "Abc!\n")
}

// new(expr) evaluates its argument. Even if the result happens to be
// empty, it cannot be replaced by a fresh zero value.
func TestBuilderPointerInitializer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func makeBuffer()bytes.Buffer{println("called");return bytes.Buffer{}}
func main(){p:=new(makeBuffer());p.WriteByte(1);println(p.Len())}`)
	rejectProfiles(t, dir)
}

func TestBuilderFrame(t *testing.T) {
	for _, tc := range []struct{ name, helper, want string }{
		{"stored", "return io.WriteString(w,s)", "abc 3 true false\n"},
		{"twice", "io.WriteString(w,s);return io.WriteString(w,s)", "abcabc 3 true false\n"},
		{"substitution", "return io.WriteString(w,s[1:])", "bc 2 true false\n"},
		{"initializer", "println(s);return io.WriteString(w,s)", "abc\nabc 3 true false\n"},
		{"altered count", "n,e:=io.WriteString(w,s);return n-1,e", "abc 2 true false\n"},
		{"altered error", "n,_:=io.WriteString(w,s);return n,io.EOF", "abc 3 false true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("io";"bytes")
func send(w io.Writer,s string)(int,error){`+tc.helper+`}
func main(){
 var b bytes.Buffer
 var dst io.Writer=&b
 n,e:=send(dst,"abc")
 println(b.String(),n,e==nil,e==io.EOF)
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestBuilderFrameInputs(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("io";"bytes";"strings")
func write(w io.Writer,b []byte)error{
 if len(b)==0{return io.ErrShortWrite}
 _,err:=w.Write(b)
 return err
}
func pair(a,b io.Writer,p []byte) error{
 if err:=write(a,p);err!=nil{return err}
 return write(b,p)
}
func input()[]byte{println("input");p:=[]byte("abc");return p}
func main(){
 var a bytes.Buffer
 var b strings.Builder
 p:=input()
 short:=pair(&a,&b,nil)
 e:=pair(&a,&b,p)
 f:=pair(&a,&a,p)
 if len(p)==0{return}
 p[0]='!'
 println(short==io.ErrShortWrite,e==nil,f==nil,a.String(),b.String(),string(p))
}`)
	checkProfiles(t, dir, "input\ntrue true true abcabcabc abc !bc\n")
}

func TestBuilderFrameReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"live view", "b.WriteString(\"a\");v:=b.Bytes();send(w);println(string(v))"},
		{"retained", "save(w)"},
		{"delayed", "defer send(w)"},
		{"concurrent", "go send(w)"},
		{"changed", "var other bytes.Buffer;w=&other;send(w)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			var decl string
			if tc.name == "retained" {
				decl = "var saved io.Writer\nfunc save(w io.Writer){saved=w}"
			}
			write(t, dir, "main.go", `package main
import ("bytes";"io")
`+decl+`
func send(w io.Writer)error{_,e:=w.Write([]byte("data"));return e}
func main(){var b bytes.Buffer;var w io.Writer=&b;`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
