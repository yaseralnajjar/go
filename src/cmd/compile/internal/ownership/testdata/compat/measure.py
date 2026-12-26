# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Build and run representative dependency APIs with the fork and official Go."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile


# Every program prints "ok" only after checking the value returned by the API.
cases = {
    "bufio.ScanLines CRLF and incomplete input": (
        "bufio",
        r"""func check()bool{
            p:=[]byte("abc\r\ndef")
            n,v,e:=bufio.ScanLines(p,false)
            if e!=nil||n!=5||len(v)!=3||v[2]!='c'{return false}
            q:=p[5:]
            m,w,err:=bufio.ScanLines(q,false)
            if m!=0||len(w)!=0||err!=nil{return false}
            k,t,last:=bufio.ScanLines(q,true)
            return k==3&&len(t)==3&&last==nil&&t[0]=='d'
        }""",
        "check()",
    ),
    "syscall.Read invalid descriptor": (
        "syscall",
        """func check()bool{
            b:=[]byte{1,2,3}
            n,e:=syscall.Read(-1,b)
            return n==-1&&e==syscall.EBADF&&e.Error()=="bad file descriptor"&&b[1]==2
        }""",
        "check()",
    ),
    "syscall.Write zero bytes": (
        "syscall",
        """func check()bool{
            b:=make([]byte,0)
            n,e:=syscall.Write(syscall.Stdout,b)
            return n==0&&e==nil
        }""",
        "check()",
    ),
    "syscall.Errno text": (
        "syscall",
        """func check()bool{
            first:=syscall.EPIPE.Error()
            last:=syscall.Errno(4095).Error()
            return first=="broken pipe"&&last=="errno 4095"
        }""",
        "check()",
    ),
    "strconv.Itoa in scalar value method": (
        "strconv",
        """type number int
        func(n number) String()string{
            if n==0{return "empty"}
            text:=strconv.Itoa(int(n))
            return "n="+text
        }
        func check()bool{
            a:=number(0).String()
            b:=number(-87).String()
            return a=="empty"&&b=="n=-87"
        }""",
        "check()",
    ),
    "sort.Search captured slice": (
        "sort",
        """func check()bool{
            b:=make([]int,128)
            for i:=range b {b[i]=3*i}
            x:=301
            return sort.Search(len(b),func(i int)bool{
                return b[i]>=x
            })==101
        }""",
        "check()",
    ),
    "sort.SearchInts duplicate": (
        "sort",
        "func check()bool{a:=[]int{-3,2,2,4};return sort.SearchInts(a,2)==1}",
        "check()",
    ),
    "sort.SearchFloat64s absent": (
        "sort",
        "func check()bool{a:=[]float64{-3.5,1,2.25};return sort.SearchFloat64s(a,2)==2}",
        "check()",
    ),
    "sort.SearchStrings prefix": (
        "sort",
        'func check()bool{a:=[]string{"a","aa","b","c"};return sort.SearchStrings(a,"ab")==2}',
        "check()",
    ),
    "sort.Find with slice capture": (
        "sort",
        """func check()bool{
            b:=[]int{3,5,7,9}
            i,ok:=sort.Find(len(b),func(i int)int{return 7-b[i]})
            return i==2 && ok
        }""",
        "check()",
    ),
    "sort.Search empty and absent": (
        "sort",
        """func never(int)bool{return false}""",
        "sort.Search(0,never)==0 && sort.Search(1024,never)==1024",
    ),
    "sort.Find hit and miss": (
        "sort",
        """func check()bool{
            hit:=42
            i,ok:=sort.Find(64,func(i int)int{return hit-i})
            j,found:=sort.Find(64,func(i int)int{return 43-2*i})
            return ok && i==42 && !found && j==22
        }""",
        "check()",
    ),
    "strings.IndexFunc multibyte match": (
        "strings",
        """func check()bool{
            target:='π'
            return strings.IndexFunc("🌍π",func(r rune)bool{return r==target})==4
        }""",
        "check()",
    ),
    "strings.LastIndexFunc invalid suffix": (
        "strings",
        "func bad(r rune)bool{return r==65533}",
        r'strings.LastIndexFunc("a\xffπ\xe2\x82",bad)==5',
    ),
    "bytes.IndexFunc malformed input": (
        "bytes",
        r"""func check()bool{
            b:=make([]byte,5)
            copy(b,"π\xffπ")
            return bytes.IndexFunc(b,func(r rune)bool{return r==65533})==2
        }""",
        "check()",
    ),
    "bytes.LastIndexFunc multibyte match": (
        "bytes",
        """func check()bool{
            b:=make([]byte,6)
            copy(b,"ππab")
            return bytes.LastIndexFunc(b,func(r rune)bool{return r=='π'})==2
        }""",
        "check()",
    ),
    "io.ReadFull in two workers using a published configuration": (
        "io",
        """type source int
        func (source) Read(p []byte)(int,error){return copy(p,"Go"),nil}
        var config struct{ first, last byte }
        func init(){config.first='G';config.last='o'}
        func fill(out chan int) {
            buf:=make([]byte,6)
            n,err:=io.ReadFull(source(0),buf)
            if err!=nil || buf[0]!=config.first || buf[5]!=config.last{n=0}
            out<-n
        }
        func check()bool{
            a:=make(chan int)
            b:=make(chan int,1)
            go fill(a)
            go fill(b)
            x:=<-a
            y:=<-b
            return x==6 && y==6
        }""",
        "check()",
    ),
    "io.ReadAtLeast partial input in a worker": (
        "io",
        """type stream struct{left int}
        func (s *stream) Read(p []byte)(int,error){
            if s.left==0{return 0,io.EOF}
            s.left--
            return copy(p,"ab"),nil
        }
        func fill(out chan int){
            var s stream
            s.left=2
            b:=make([]byte,6)
            n,err:=io.ReadAtLeast(&s,b,5)
            if err!=io.ErrUnexpectedEOF || b[3]!='b' || s.left!=0{n=0}
            out<-n
        }
        func check()bool{
            c:=make(chan int)
            go fill(c)
            return <-c==4
        }""",
        "check()",
    ),
    "constraints.Integer parallel subtree replacement": (
        "golang.org/x/exp/constraints",
        """type node[T constraints.Integer] struct{p *T; next *node[T]}
        func check[T constraints.Integer](x T) bool {
            a:=&node[T]{p:new(x),next:&node[T]{p:new(x+1)}}
            b:=&node[T]{p:new(x+2)}
            c:=&node[T]{p:new(x+3)}
            saved:=new(node[T])
            saved,a,a.next=a,b,c
            return *saved.p==x && *saved.next.p==x+3 && *a.p==x+2
        }""",
        "check(int64(39)) && check(uint8(253))",
    ),
    "constraints.Integer conditional recovery across frames": (
        "golang.org/x/exp/constraints",
        """func inner[T constraints.Integer](b bool,v T)(x T){
            x=v
            if b{defer func(){if recover()!=nil{x++}}()}
            panic(1)
        }
        func outer(b bool)(v int) {
            defer func(){if recover()!=nil{v=7}}()
            return inner(b,41)
        }""",
        "outer(false)==7 && outer(true)==42",
    ),
    "bytes.Reader heap storage and last use": (
        "bytes",
        """func check()bool{
            b:=make([]byte,65537)
            b[0]=65
            b[65536]=90
            r:=bytes.NewReader(b)
            c,n,e:=r.ReadRune()
            d:=make([]byte,1)
            m,f:=r.ReadAt(d,65536)
            left:=r.Len()
            b[0]=0
            return c==65 && n==1 && e==nil && m==1 && f==nil && d[0]==90 && left==65536 && b[0]==0
        }""",
        "check()",
    ),
    "bytes.Reader nil input": (
        "bytes",
        """func check()bool{
            r:=bytes.NewReader(nil)
            c,e:=r.ReadByte()
            p,f:=r.Seek(4,0)
            return c==0 && e!=nil && p==4 && f==nil && r.Len()==0 && r.Size()==0
        }""",
        "check()",
    ),
    "strings.Reader multibyte and malformed input": (
        "strings",
        r"""func check()bool{
            r:=strings.NewReader("€\xff")
            c,n,e:=r.ReadRune()
            u:=r.UnreadRune()
            _,_,f:=r.ReadRune()
            d,m,g:=r.ReadRune()
            a,b,h:=r.ReadRune()
            return c==8364 && n==3 && e==nil && u==nil && f==nil &&
                d==65533 && m==1 && g==nil && a==0 && b==0 && h!=nil && r.Len()==0
        }""",
        "check()",
    ),
    "strings.NewReader keeps a caller-owned snapshot live": (
        "strings",
        """func check()bool{
            b:=make([]byte,10000)
            b[1]='q'
            text:=string(b)
            r:=strings.NewReader(text[1:])
            b[1]='p'
            c,e:=r.ReadByte()
            return c=='q' && e==nil && r.Len()==9998
        }""",
        "check()",
    ),
    "strings.NewReader read, unread and seek": (
        "strings",
        """func check()bool{
            r:=strings.NewReader("abc")
            c,e:=r.ReadByte()
            u:=r.UnreadByte()
            i,f:=r.Seek(1,0)
            b:=make([]byte,2)
            n,g:=r.Read(b)
            return c=='a' && e==nil && u==nil && i==1 && f==nil && n==2 && g==nil && b[1]=='c' && r.Len()==0
        }""",
        "check()",
    ),
    "strings.NewReader independent offsets": (
        "strings",
        """func check()bool{
            a:=strings.NewReader("first")
            b:=strings.NewReader("second")
            buf:=make([]byte,3)
            n,e:=a.ReadAt(buf,4)
            c,f:=b.ReadByte()
            return n==1 && e!=nil && buf[0]=='t' && c=='s' && f==nil && a.Len()==5 && b.Len()==5
        }""",
        "check()",
    ),
    "io.Discard writes bytes and strings": (
        "io",
        """func check()bool{
            d:=io.Discard
            p:=make([]byte,4)
            n,err:=d.Write(p)
            m,e:=io.WriteString(d,"aπ")
            return n==4 && err==nil && m==3 && e==nil
        }""",
        "check()",
    ),
    "io.Discard uses ReaderFrom without changing supplied scratch": (
        "io",
        """type stream int
        func(stream) Read(p []byte)(int,error){
            if len(p)!=8192 || cap(p)!=8192{return 0,io.ErrShortBuffer}
            p[0]=1
            return len(p),io.EOF
        }
        func check()bool{
            b:=make([]byte,4)
            n,e:=io.CopyBuffer(io.Discard,stream(0),b)
            return n==8192 && e==nil && b[0]==0
        }""",
        "check()",
    ),
    "io.CopyBuffer writes through the supplied view": (
        "io",
        """type src struct{ calls int }
        type dst struct{ calls int }
        func (r *src) Read(b []byte)(int,error){
            r.calls++
            if len(b)!=3 || cap(b)!=5{return 0,io.ErrShortBuffer}
            b[0]=42
            return 1,io.EOF
        }
        func (w *dst) Write(b []byte)(int,error){
            w.calls++
            if len(b)==1 && cap(b)==5 && b[0]==42{return 1,nil}
            return 0,io.ErrShortWrite
        }
        func check()bool{
            var r src
            var w dst
            b:=make([]byte,6)
            n,e:=io.CopyBuffer(&w,&r,b[1:4])
            return n==1 && e==nil && b[1]==42 && r.calls==1 && w.calls==1
        }""",
        "check()",
    ),
    "io.CopyBuffer nil uses the default buffer": (
        "io",
        """type src int
        type dst int
        func (src) Read(b []byte)(int,error){
            if len(b)!=32768{return 0,io.ErrShortBuffer}
            return len(b),io.EOF
        }
        func (dst) Write(b []byte)(int,error){return len(b),nil}
        func check()bool{n,e:=io.CopyBuffer(dst(1),src(2),nil);return n==32768 && e==nil}""",
        "check()",
    ),
    "io.CopyBuffer prefers WriterTo without touching the buffer": (
        "io",
        """type src int
        type dst int
        func (src) Read(b []byte)(int,error){return 0,io.ErrNoProgress}
        func (src) WriteTo(w io.Writer)(int64,error){return 11,io.ErrClosedPipe}
        func (dst) Write(b []byte)(int,error){return 0,io.ErrShortWrite}
        func (dst) ReadFrom(r io.Reader)(int64,error){return 0,io.ErrNoProgress}
        func check()bool{
            b:=make([]byte,1)
            b[0]=42
            n,e:=io.CopyBuffer(dst(0),src(0),b)
            return n==11 && e==io.ErrClosedPipe && b[0]==42
        }""",
        "check()",
    ),
    "io.Copy first non-EOF error": (
        "io",
        """type src int
        type dst int
        func (src) Read(p []byte)(int,error){
            if len(p)==0{return 0,io.ErrShortBuffer}
            p[0]=42
            return 1,io.ErrClosedPipe
        }
        func (dst) Write(b []byte)(int,error){
            if len(b)==1 && b[0]==42{return 1,nil}
            return 0,io.ErrNoProgress
        }
        func check()bool{n,e:=io.Copy(dst(1),src(2));return n==1 && e==io.ErrClosedPipe}""",
        "check()",
    ),
    "io.Copy prefers WriterTo and dispatches WriteString": (
        "io",
        """type src int
        type dst int
        func (src) Read(p []byte)(int,error){return 0,io.EOF}
        func (src) WriteTo(w io.Writer)(int64,error){
            n,e:=io.WriteString(w,"abc")
            return int64(n),e
        }
        func (dst) ReadFrom(r io.Reader)(int64,error){return 0,io.ErrNoProgress}
        func (dst) Write(b []byte)(int,error){return 0,io.ErrShortWrite}
        func (dst) WriteString(s string)(int,error){return len(s),nil}
        func check()bool{n,e:=io.Copy(dst(0),src(0));return n==3 && e==nil}""",
        "check()",
    ),
    "io.Copy uses ReaderFrom on a pointer receiver": (
        "io",
        """type src int
        type dst struct{reads int}
        func (src) Read(p []byte)(int,error){return 0,io.EOF}
        func (d *dst) Write(b []byte)(int,error){return 0,io.ErrShortWrite}
        func (d *dst) ReadFrom(r io.Reader)(int64,error){
            b:=make([]byte,8)
            d.reads++
            n,e:=r.Read(b)
            if e==io.EOF{return int64(n),nil}
            return int64(n),e
        }
        func check()bool{
            var d dst
            p:=&d
            n,e:=io.Copy(p,src(0))
            return n==0 && e==nil && d.reads==1
        }""",
        "check()",
    ),
    "io.WriteString uses StringWriter on a pointer receiver": (
        "io",
        """type sink struct{ count int }
        func (p *sink) Write(b []byte)(int,error){return 0,io.ErrShortWrite}
        func (p *sink) WriteString(s string)(int,error){p.count++;return len(s),nil}
        func check()bool{
            var s sink
            p:=&s
            n,e:=io.WriteString(p,"hello")
            m,f:=io.WriteString(p,"")
            return n==5 && e==nil && m==0 && f==nil && s.count==2
        }""",
        "check()",
    ),
    "io.WriteString preserves short counts and errors": (
        "io",
        """type sink int
        func (sink) Write(p []byte)(int,error){
            if p==nil{return 0,io.ErrClosedPipe}
            if len(p)>0{return len(p)-1,io.ErrShortWrite}
            return 0,nil
        }
        func check()bool{
            m,f:=io.WriteString(sink(1),"")
            n,e:=io.WriteString(sink(1),"abcdef")
            return n==5 && e==io.ErrShortWrite && m==0 && f==nil
        }""",
        "check()",
    ),
    "bytes.Cut preserves nil on a miss": (
        "bytes",
        """func check() bool {
            x:=make([]byte,0,7)
            sep:=[]byte{0}
            a,b,found:=bytes.Cut(x,sep)
            return !found && a!=nil && cap(a)==7 && b==nil
        }""",
        "check()",
    ),
    "bytes.Cut and CutLast chained mutations": (
        "bytes",
        """func check() bool {
            line:=[]byte{'a',':','b',':','c',':','d'}
            sep:=[]byte{':'}
            first,tail,ok:=bytes.Cut(line,sep)
            middle,last,end:=bytes.CutLast(tail,sep)
            if !ok || !end || len(first)!=1 || len(middle)!=3 || len(last)!=1 {return false}
            first[0]='A'
            middle[2]='C'
            last[0]='D'
            return line[0]=='A' && line[4]=='C' && line[6]=='D'
        }""",
        "check()",
    ),
    "bytes.CutPrefix and CutSuffix capacity": (
        "bytes",
        """func check() bool {
            x:=[]byte{'[','v',']'}
            l,p:=bytes.CutPrefix(x,[]byte{'['})
            s,q:=bytes.CutSuffix(l,[]byte{']'})
            return p && q && len(s)==1 && cap(s)==2 && s[0]=='v'
        }""",
        "check()",
    ),
    "strings.CutLast across a clone": (
        "strings",
        """func check() bool {
            text:=strings.Clone("a::b::c")
            a,b,found:=strings.CutLast(text,"::")
            return found && a=="a::b" && b=="c"
        }""",
        "check()",
    ),
    "constraints.Integer map entry updates": (
        "golang.org/x/exp/constraints",
        """func cell[T constraints.Integer](v T)*T{return new(v)}
        func check()bool{
            m:=make(map[int]*int)
            m[1]=cell(1)
            for i:=range 128 {
                p,ok:=m[1]
                if !ok || *p!=i+1{return false}
                m[*p-i]=cell(*p+1)
            }
            if p:=m[1];p!=nil && *p==129{delete(m,*p-128)}
            return len(m)==0
        }""",
        "check()",
    ),
    "bytes.Clone preserves nil and separates backing storage": (
        "bytes",
        """func check() bool {
            var nilInput []byte
            empty:=make([]byte,0)
            a:=bytes.Clone(nilInput)
            b:=bytes.Clone(empty)
            src:=[]byte{1,2,3}
            dst:=bytes.Clone(src)
            if len(dst)!=3{return false}
            dst[0]=9
            return a==nil && b!=nil && cap(dst)==8 && src[0]==1
        }""",
        "check()",
    ),
    "strings.Clone and Repeat across a forwarding call": (
        "strings",
        """func copies(n int,s string)string{return strings.Repeat(s,n)}
        func check()bool{
            a:=copies(8193,"xy")
            b:=strings.Clone(a)
            empty:=strings.Repeat("",1<<63-1)
            return len(empty)==0 && len(b)==16386 && strings.HasSuffix(b,"yxy")
        }""",
        "check()",
    ),
    "constraints.Integer partially committed slots": (
        "golang.org/x/exp/constraints",
        """var completed int
        func cell[T constraints.Integer](v T)*T{return new(v)}
        func commit(i int){
            var a [2]*int
            defer func(){
                if recover()!=nil && a[0]!=nil && a[1]==nil {completed++}
            }()
            a[0],a[i]=cell(1),cell(2)
        }
        func check()bool{commit(1);commit(-1);commit(2);return completed==2}""",
        "check()",
    ),
    "slices.Equal on a named slice receiver": (
        "slices",
        """type Bytes []byte
        func (b Bytes) Same(v []byte) bool {return slices.Equal(b,v)}
        func check() bool {
            b:=Bytes{4,6,8}
            return b.Same(b) && !b.Same(b[1:])
        }""",
        "check()",
    ),
    "strings.HasPrefix on a named snapshot": (
        "strings",
        """type Line string
        func (s Line) Tagged() bool {return strings.HasPrefix(string(s),"name=")}
        func check() bool {
            b:=[]byte("name=value")
            s:=Line(b)
            b[0]='X'
            return s.Tagged() && !s[1:].Tagged()
        }""",
        "check()",
    ),
    "maps.Copy and Equal with packed keys": (
        "maps",
        """type key struct{ Code int8; ID uint32 }
        func check() bool {
            a:=map[key][2]int16{{-128,3}:{-1,2},{-127,3}:{1,-2}}
            b:=map[key][2]int16{{-127,3}:{0,0}}
            maps.Copy(b,a)
            if !maps.Equal(a,b){return false}
            delete(a,key{-128,3})
            return !maps.Equal(a,b) && b[key{-128,3}][0]== -1
        }""",
        "check()",
    ),
    "exp/maps.Copy and Equal with array keys": (
        "golang.org/x/exp/maps",
        """type key [2]int32
        func check() bool {
            a:=map[key]int{{-1,0}:42,{0,-1}:13}
            b:=make(map[key]int)
            maps.Copy(b,a)
            if !maps.Equal(a,b){return false}
            b[key{-1,0}]++
            return !maps.Equal(a,b) && b[key{-1,0}]==43 && a[key{-1,0}]==42
        }""",
        "check()",
    ),
    "maps.Copy and Equal with packed records": (
        "maps",
        """type row struct{ Tag uint16; Code int8; Ready bool; Value int32 }
        func check() bool {
            a:=map[int]row{1:{7,-1,false,2147483647},2:{42,-128,true,-2147483648}}
            b:=make(map[int]row)
            maps.Copy(b,a)
            if !maps.Equal(a,b){return false}
            b[1]=a[2]
            return !maps.Equal(a,b) && a[1].Tag==7 && b[1].Ready
        }""",
        "check()",
    ),
    "exp/maps.Copy and Equal with packed arrays": (
        "golang.org/x/exp/maps",
        """type pair [2]uint32
        func check() bool {
            a:=map[string]pair{"one":{0,4294967295},"two":{1,2}}
            b:=map[string]pair{"one":{1,2}}
            maps.Copy(b,a)
            if !maps.Equal(a,b){return false}
            delete(a,"one")
            return !maps.Equal(a,b) && b["one"][1]==4294967295
        }""",
        "check()",
    ),
    "constraints.Integer packed channel": (
        "golang.org/x/exp/constraints",
        """type pair[T constraints.Integer] struct{ A,B T }
        func roundTrip[T constraints.Integer](a,b T)bool{
            c:=make(chan pair[T],1)
            c<-pair[T]{a,b}
            x:=<-c
            return x.A==a && x.B==b
        }""",
        "roundTrip(int32(-1),2147483647) && roundTrip(uint16(65535),0)",
    ),
    "constraints.Integer nested link initialization": (
        "golang.org/x/exp/constraints",
        """type link[T constraints.Integer] struct{ item *T; next *link[T] }
        func fold[T constraints.Integer](a,b,c T) T {
            h:=&link[T]{new(a), &link[T]{new(b), &link[T]{new(c),nil}}}
            var s T
            for h!=nil {
                old:=h
                h=old.next
                s=s*10+*old.item
            }
            return s
        }""",
        "fold(uint64(3),1,4)==314 && fold(int8(-1),2,3)==-77",
    ),
    "io.Reader parameter pairs": (
        "io",
        """type a int
        type b int
        func (a) Read(p []byte)(int,error){return copy(p,"ab"),nil}
        func (b) Read(p []byte)(int,error){return copy(p,"xyz"),io.EOF}
        func both(x,y io.Reader,p []byte)bool{
            n,e:=io.ReadFull(x,p)
            if e!=nil||n!=4{return false}
            n,e=io.ReadFull(y,p)
            return e==io.ErrUnexpectedEOF&&n==3&&p[3]=='b'
        }
        func pairs()bool{
            p:=make([]byte,4)
            return both(a(0),b(0),p)&&!both(b(0),a(0),p)&&!both(a(0),a(0),p)
        }""",
        "pairs()",
    ),
    "binary.AppendVarint round trip": (
        "encoding/binary",
        """func check()bool{
            var b []byte
            b=binary.AppendVarint(b,-1<<63)
            b=binary.AppendUvarint(b,300)
            if len(b)!=12{return false}
            x,n:=binary.Varint(b)
            y,m:=binary.Uvarint(b[10:])
            return x== -1<<63&&y==300&&n==10&&m==2
        }""",
        'check()',
    ),
    "binary.PutUvarint and PutVarint": (
        "encoding/binary",
        """func check()bool{
            dst:=make([]byte,binary.MaxVarintLen64)
            n:=binary.PutUvarint(dst,1<<64-1)
            m:=binary.PutVarint(dst,-1)
            return n==10&&m==1&&dst[0]==1&&dst[9]==1
        }""",
        'check()',
    ),
    "strconv.AppendInt signed minimum": (
        "strconv",
        """func check()bool{
            b:=make([]byte,0,8)
            b=strconv.AppendInt(b,-1<<63,10)
            return string(b)=="-9223372036854775808"
        }""",
        'check()',
    ),
    "strconv.AppendUint and AppendBool": (
        "strconv",
        """func check(base int)bool{
            if base<2||base>36{return false}
            var b []byte
            b=strconv.AppendUint(b,1<<64-1,base)
            b=append(b,':')
            b=strconv.AppendBool(b,false)
            return string(b)=="ffffffffffffffff:false"
        }""",
        'check(16)',
    ),
    "strings.Fields nested ranges": (
        "strings",
        """func count(s string)int{
            n:=0
            for _,row:=range strings.Split(s,";"){
                for _,word:=range strings.Fields(row){
                    if word=="stop"{return n}
                    n+=len(word)
                }
            }
            return n
        }""",
        'count("red green;blue stop;ignored")==12',
    ),
    "strings.Join temporary fields": (
        "strings",
        """func pack(s string)string{
            return strings.Join(strings.Fields(strings.TrimSpace(s)),":")
        }""",
        'pack(" red　green blue ")=="red:green:blue"',
    ),
    "constraints.Integer disjoint slice elements": (
        "golang.org/x/exp/constraints",
        """func add[T constraints.Integer](a,b *T){*a++;*b+=2}
        func check()bool{
            s:=make([]int,8)
            for i:=range 256{a:=&s[i&3];b:=&s[4+(i&3)];add(a,b)}
            return s[3]==64&&s[7]==128
        }""",
        'check()',
    ),
    "strings.SplitAfterN retained prefix": (
        "strings",
        """func check(s string)bool{
            parts:=strings.SplitAfterN(s,":",6)
            if len(parts)!=3 || cap(parts)!=6{return false}
            tail:=parts[1:]
            joined:=strings.Join(tail,"/")
            return joined=="two:/three"
        }""",
        'check("one:two:three")',
    ),
    "strings.Fields Unicode spaces": (
        "strings",
        """func check(s string)bool{
            words:=strings.Fields(s)
            row:=strings.Join(words,"+")
            return row=="a+b+c" && cap(words)==3
        }""",
        'check("a　b c")',
    ),
    "strings.Join growing header array": (
        "strings",
        """func check(x string)bool{
            var words []string
            for range 4{words=append(words,x,"y")}
            row:=strings.Join(words,"/")
            return row=="x/y/x/y/x/y/x/y"
        }""",
        'check("x")',
    ),
    "constraints.Integer record rotation": (
        "golang.org/x/exp/constraints",
        """type row[T constraints.Integer] struct{ id int; value *T }
        func rotate[T constraints.Integer](a,b,c T) bool {
            r:=[3]row[T]{{0,new(a)},{1,new(b)},{2,new(c)}}
            r[0],r[1],r[2]=r[2],r[0],r[1]
            v:=r[2]
            return *r[0].value==c && *r[1].value==a && v.id==1 && *v.value==b
        }""",
        "rotate(3,5,7) && rotate(uint64(7),4,2)",
    ),
    "binary.BigEndian pointer batches": (
        "encoding/binary",
        """func read(b []byte) *uint16 {
            if len(b)<2{return new(uint16)}
            return new(binary.BigEndian.Uint16(b))
        }
        func check()bool{
            b:=[]byte{1,2,3,4}
            s:=[]*uint16{1:read(b[2:]),0:read(b)}
            s=append(s,read(b[1:]),read(b[3:]))
            s[0],s[len(s)-1]=s[len(s)-1],s[0]
            return *s[0]==0 && *s[1]==772 && *s[2]==515 && *s[3]==258
        }""",
        "check()",
    ),
    "cmp.Compare pointer swap": (
        "cmp",
        """func order(a,b int)bool {
            s:=[]*int{new(a),new(b)}
            if cmp.Compare(*s[0],*s[1])>0{s[0],s[1]=s[1],s[0]}
            return *s[0]==min(a,b)&&*s[1]==max(a,b)
        }""",
        "order(3,5)&&order(-1,-3)&&order(4,4)",
    ),
    "strings.Join in a parameterized launch": (
        "strings",
        """func send(c chan int, n int) {
            parts:=[]string{"go","lang"}
            s:=strings.Join(parts,"-")
            c<-n+len(s)
        }
        func launch(a,b int)int {
            c:=make(chan int)
            n:=a+b
            go send(c,n)
            return <-c
        }""",
        "launch(16,19)==42",
    ),
    "slices.Reverse using initialized private state": (
        "slices",
        """type indices struct { start, last int }
        var cfg=&indices{start:41}
        func init(){cfg.start++;cfg.last=9}
        func check() bool {
            a:=[]int{cfg.start,1,2,cfg.last}
            slices.Reverse(a)
            return a[0]==9&&a[3]==42
        }""",
        "check()",
    ),
    "cmp.Or using package cells": (
        "cmp",
        """var first=new(int)
        var second=new(42)
        func check() bool {
            *first,*second=*second,*first
            return cmp.Or(*second,*first)==42 && *second==0
        }""",
        "check()",
    ),
    "strings.Join after a helper starts workers": (
        "strings",
        """func leaf(c chan int,i int){
            a:=[]string{"go","lang","compiler"}
            s:=strings.Join(a,"-")
            c<-i+len(s)
        }
        func next(c chan int,i int){go leaf(c,i)}
        func start(c chan int,i int){go next(c,i)}
        func work()int{
            c:=make(chan int)
            go start(c,26)
            return <-c
        }""",
        "work()==42",
    ),
    "slices.Reverse with a default borrow": (
        "slices",
        """func pick[T ~int](a,b []T,right bool){
            s:=a
            if right{s=b}
            slices.Reverse(s)
        }
        func check()bool{
            a:=[]int{1,2,3}
            b:=[]int{4,5}
            pick(a,b,false)
            pick(a,b,true)
            return a[0]==3&&b[0]==5
        }""",
        "check()",
    ),
    "strings.Join through resliced headers": (
        "strings",
        """func join(i int)string{
            a:=[]string{"x","y","z"}
            prefix:=a[:1]
            rest:=prefix[1:3]
            if i<0||i>len(rest){return ""}
            return strings.Join(rest[i:],":")
        }""",
        'join(0)=="y:z" && join(1)=="z" && join(2)==""',
    ),
    "hex.Encode with checked output length": (
        "encoding/hex",
        """func encode(dst,src []byte)int{
            if len(dst)<2*len(src){return -1}
            return hex.Encode(dst,src)
        }
        func check()bool{
            a:=make([]byte,4)
            b:=[]byte{10,255}
            return encode(a[:3],b)==-1 && encode(a,b)==4 && string(a)=="0aff"
        }""",
        "check()",
    ),
    "slices.Reverse through selected borrow": (
        "slices",
        """func reverse(a,b []int,left bool){
            var s []int
            if left{s=a}else{s=b}
            slices.Reverse(s)
        }
        func check()bool{
            a:=[]int{1,2,3}
            b:=[]int{4,5}
            reverse(a,b,true)
            reverse(a,b,false)
            return a[0]==3 && a[2]==1 && b[0]==5 && b[1]==4
        }""",
        "check()",
    ),
    "hex.Encode and EncodeToString": (
        "encoding/hex",
        """func check() bool {
            b:=[]byte{0,15,51,240,255}
            d:=make([]byte,10)
            text:=hex.EncodeToString(b)
            n:=hex.Encode(d,b)
            other:=string(d)
            return text=="000f33f0ff" && other==text && n==hex.EncodedLen(len(b)) && hex.DecodedLen(n)==len(b)
        }""",
        "check()",
    ),
    "constraints.Integer split views": (
        "golang.org/x/exp/constraints",
        """func scale[T constraints.Integer](a,b []T) {
            for i:=range a{a[i]*=2}
            for i:=range b{b[i]*=3}
        }
        func split[T constraints.Integer](s []T) {
            k:=len(s)/2
            scale(s[:k:k],s[k:])
        }
        func check() bool {
            a:=[]int{1,2,3,4,5}
            b:=[]uint8{100,101}
            split(a)
            split(b)
            return a[1]==4&&a[2]==9&&a[4]==15&&b[0]==200&&b[1]==47
        }""",
        "check()",
    ),
    "constraints.Integer linked owners": (
        "golang.org/x/exp/constraints",
        """type link[T constraints.Integer] struct{ item *T; next *link[T] }
        func sum[T constraints.Integer](start T,n int) T {
            var h *link[T]
            for i:=range n{
                p:=new(start+T(i))
                h=&link[T]{p,h}
            }
            for p:=h;p!=nil;p=p.next{*p.item++}
            var s T
            for h!=nil{old:=h;h=old.next;s+=*old.item}
            return s
        }""",
        "sum(uint64(0),1024)==524800 && sum(int8(-3),4)==-2",
    ),
    "binary.BigEndian record factory": (
        "encoding/binary",
        """type header struct{ tag uint32; size uint16 }
        func decode(b []byte)*header {
            return &header{tag:binary.BigEndian.Uint32(b),size:binary.BigEndian.Uint16(b[4:])}
        }
        func check() bool {
            p:=decode([]byte{0,0,0,42,0,3})
            return p.tag==42 && p.size==3
        }""",
        "check()",
    ),
    "slices.Clone record fields": (
        "slices",
        """type item struct{ data []int; next *item }
        func replace() bool {
            a:=[]int{17,19}
            p:=&item{data:slices.Clone(a)}
            p.data[1]=25
            p=&item{data:slices.Clone(p.data)}
            return p.data[0]+p.data[1]==42 && a[1]==19
        }""",
        "replace()",
    ),
    "constraints.Integer record replacement": (
        "golang.org/x/exp/constraints",
        """type node[T constraints.Integer] struct{ data *T; next *node[T] }
        func cell[T constraints.Integer](n T)*T{return new(n)}
        func replace[T constraints.Integer](n T) T {
            p:=&node[T]{data:cell(n)}
            p=&node[T]{next:&node[T]{data:cell(*p.data+1)}}
            p=p.next
            return *p.data
        }""",
        "replace(uint64(41))==42 && replace(int8(-1))==0",
    ),
    "io.ReadFull with multiple readers": (
        "io",
        """type a int
        type b int
        func (a) Read(p []byte)(int,error){return copy(p,"ab"),nil}
        func (b) Read(p []byte)(int,error){return copy(p,"xyz"),io.EOF}
        func pairs()bool{
            var buf [4]byte
            n,e:=io.ReadFull(a(0),buf[:])
            if n!=4||e!=nil||buf[0]!='a'||buf[3]!='b'{return false}
            n,e=io.ReadFull(b(0),buf[:])
            return n==3&&e==io.ErrUnexpectedEOF&&buf[0]=='x'&&buf[2]=='z'&&buf[3]=='b'
        }""",
        "pairs()",
    ),
    "io.ReadFull and io.ReadAtLeast": (
        "io",
        """type source struct { left int }
        func (s *source) Read(b []byte)(int,error) {
            if s.left==0 {return 0,io.EOF}
            if len(b)==0 {return 0,io.ErrShortBuffer}
            s.left--
            b[0]=byte(s.left)
            return 1,nil
        }
        func testReads()bool{
            x:=new(source)
            x.left=5
            var r io.Reader=x
            b:=make([]byte,4)
            n,e:=io.ReadAtLeast(r,b,3)
            if n!=3||e!=nil||b[0]!=4||b[2]!=2{return false}
            n,e=io.ReadFull(r,b)
            if n!=2||e!=io.ErrUnexpectedEOF||b[0]!=1||b[1]!=0{return false}
            n,e=io.ReadFull(r,b)
            return n==0&&e==io.EOF
        }""",
        "testReads()",
    ),
    "io.Reader and EOF": (
        "io",
        """type counter struct{ n int }
        func (r *counter) Read(p []byte) (int,error) {
            if r.n==0 {return 0,io.EOF}
            if len(p)==0 {return 0,io.ErrShortBuffer}
            p[0]=byte(r.n)
            r.n--
            return 1,nil
        }
        func read() bool {
            c:=new(counter)
            c.n=42
            var r io.Reader=c
            p:=make([]byte,1)
            n,e:=r.Read(p)
            if n!=1||e!=nil||p[0]!=42{return false}
            n,e=r.Read(p[:0])
            if n!=0||e!=io.ErrShortBuffer{return false}
            for range 41 {r.Read(p)}
            n,e=r.Read(p)
            return n==0&&e==io.EOF&&e.Error()=="EOF"&&p[0]==1
        }""",
        "read()",
    ),
    "io.ErrClosedPipe and ErrShortWrite": ("io", "", 'io.ErrClosedPipe!=io.ErrShortWrite&&io.ErrShortWrite.Error()=="short write"'),
    "strconv.ErrSyntax and ErrRange": ("strconv", "", 'strconv.ErrSyntax!=strconv.ErrRange&&strconv.ErrSyntax.Error()=="invalid syntax"&&strconv.ErrRange.Error()=="value out of range"'),
    "errors.Is": (
        "errors",
        """var ErrDone=errors.New("done")
        func done(b bool) error {if b{return ErrDone};return nil}
        func check() bool {
            e:=done(true)
            f:=done(false)
            g:=errors.New("done")
            return errors.Is(e,ErrDone)&&e.Error()=="done"&&errors.Is(f,nil)&&!errors.Is(g,ErrDone)
        }""",
        "check()",
    ),
    "errors.ErrUnsupported": ("errors", "", 'errors.ErrUnsupported!=nil&&errors.ErrUnsupported.Error()=="unsupported operation"'),
    "cmp.Or": ("cmp", "", "cmp.Or(0, 4) == 4"),
    "cmp.Compare and Less": ("cmp", "", "cmp.Compare(9, 4) == 1 && cmp.Less(-3, 4)"),
    "slices.Clip": (
        "slices",
        """func clip() bool {
            s:=make([]int,2,8)
            c:=slices.Clip(s)
            if len(c)!=2||cap(c)!=2{return false}
            c[1]=7
            return s[1]==7
        }""",
        "clip()",
    ),
    "slices.IndexFunc with stored predicate": (
        "slices",
        """func check()bool{
            n:=3
            f:=func(x int)bool{return x>n}
            a:=[]int{2,3,5,7}
            return slices.IndexFunc(a,f)==2 && slices.ContainsFunc(a,f)
        }""",
        "check()",
    ),
    "slices.IndexFunc with mutable capture": (
        "slices",
        """func check()bool{
            n:=0
            f:=func(x int)bool{n++;return x>3}
            i:=slices.IndexFunc([]int{2,3,5,7},f)
            return i==2 && n==3
        }""",
        "check()",
    ),
    "slices.BinarySearchFunc duplicates": (
        "slices",
        """func check()bool{
            a:=[]int{1,2,2,2,5}
            i,ok:=slices.BinarySearchFunc(a,2,func(x,y int)int{return x-y})
            return i==1 && ok
        }""",
        "check()",
    ),
    "slices.EqualFunc with different element types": (
        "slices",
        "type left int;type right int",
        "slices.EqualFunc([]left{1,2},[]right{1,2},func(x left,y right)bool{return right(x)==y})",
    ),
    "slices.CompareFunc prefix": (
        "slices",
        "func compare(x,y int)int{return x-y}",
        "slices.CompareFunc([]int{2},[]int{2,3},compare)<0",
    ),
    "slices.IsSortedFunc reverse scan": (
        "slices",
        "func compare(x,y int)int{return x-y}",
        "!slices.IsSortedFunc([]int{1,0,2,3},compare)",
    ),
    "slices.MinFunc and MaxFunc": (
        "slices",
        """func compare(x,y int)int{return x-y}
        func check()bool{
            a:=[]int{2,8,4,1,3}
            f:=compare
            return slices.MinFunc(a,f)==1 && slices.MaxFunc(a,f)==8
        }""",
        "check()",
    ),
    "slices.DeleteFunc with captured value": (
        "slices",
        """func check()bool{
            a:=[]int{1,2,3,2,3}
            x:=2
            b:=slices.DeleteFunc(a,func(v int)bool{return v==x})
            return len(b)==3 && cap(b)==5 && b[1]==3 && a[3]==0 && a[4]==0
        }""",
        "check()",
    ),
    "slices.CompactFunc runs": (
        "slices",
        """func check()bool{
            a:=[]int{1,1,2,2,3}
            eq:=func(x,y int)bool{return x==y}
            b:=slices.CompactFunc(a,eq)
            return len(b)==3 && b[0]==1 && b[1]==2 && b[2]==3 && a[4]==0
        }""",
        "check()",
    ),
    "slices.Compact without a callback": (
        "slices",
        """func check()bool{
            a:=[]int{1,1,2,2,3}
            b:=slices.Compact(a)
            return len(b)==3 && b[1]==2 && a[4]==0
        }""",
        "check()",
    ),
    "slices.Contains": ("slices", "", "slices.Contains([]int{4, 0, 9}, 9)"),
    "bits.OnesCount64": ("math/bits", "", "bits.OnesCount64(0x8000000000000003) == 3"),
    "binary.BigEndian": ("encoding/binary", "", "binary.BigEndian.Uint32([]byte{0, 0, 1, 2}) == 258"),
    "strings.Index": ("strings", "", 'strings.Index("ownership", "ship") == 5'),
    "sync.Mutex": ("sync", "func run() int {var m sync.Mutex; m.Lock(); x:=5; m.Unlock(); return x}", "run() == 5"),
    "list.Len": ("container/list", "", "new(list.List).Len() == 0"),
    "ring.Len": ("container/ring", "func length() int {var r ring.Ring; return r.Len()}", "length() == 1"),
    "color.Gray.RGBA": (
        "image/color",
        """func grayOK() bool {
            r, g, b, a := (color.Gray{Y: 17}).RGBA()
            return r == 0x1111 && g == r && b == r && a == 0xffff
        }""",
        "grayOK()",
    ),
    "binary.PutUint64 through a wrapper": (
        "encoding/binary",
        """
        func put(b []byte, x uint64) { binary.BigEndian.PutUint64(b, x) }
        func test() bool {
            dst := make([]byte, 9)
            put(dst[1:], 0x0102030405060708)
            return dst[0] == 0 && dst[1] == 1 && dst[8] == 8 &&
                binary.BigEndian.String() == "BigEndian" && binary.LittleEndian.GoString() == "binary.LittleEndian"
        }""",
        "test()",
    ),
    "unicode.IsGraphic": (
        "unicode", "",
        "unicode.IsGraphic('\\u2002') && !unicode.IsPrint('\\u2002') && unicode.IsPrint('𝄞') && "
        "unicode.IsPunct('、') && unicode.IsControl('\\u0085') && !unicode.IsGraphic(-1)",
    ),
    "unicode.IsDigit": ("unicode", "", "unicode.IsDigit('7') && unicode.IsDigit('١') && unicode.IsDigit('𝟘') && !unicode.IsDigit('x') && !unicode.IsDigit(-1)"),
    "utf16.IsSurrogate": ("unicode/utf16", "", "utf16.IsSurrogate(0xd801) && !utf16.IsSurrogate(127)"),
    "bytes.Trim, TrimLeft, TrimRight and TrimSpace": (
        "bytes",
        """func trim() bool {
            s:=[]byte{' ',0xcf,0x80,'a',0xcf,0x80,' '}
            p:=bytes.TrimSpace(s)
            l:=bytes.TrimLeft(p,"π")
            r:=bytes.TrimRight(p,"π")
            v:=bytes.Trim(p,"π")
            if len(l)!=3 || len(r)!=3 || len(v)!=1 || v[0]!='a' {return false}
            v[0]='b'
            return s[3]=='b'
        }""",
        "trim()",
    ),
    "bytes.TrimPrefix and TrimSuffix": (
        "bytes",
        """func trim() bool {
            s:=[]byte{'[','a',']'}
            v:=bytes.TrimPrefix(s,[]byte{'['})
            x:=bytes.TrimSuffix(v,[]byte{']'})
            return len(x)==1 && cap(x)==2 && x[0]=='a'
        }""",
        "trim()",
    ),
    "strings.Trim, TrimLeft, TrimRight and TrimSpace": (
        "strings",
        """func trim() bool {
            t:="π"
            s:=t+" abc "+t
            both:=strings.Trim(s,t)
            a:=strings.TrimLeft(s,t)
            b:=strings.TrimRight(s,t)
            return both==" abc " && a==" abc π" && b=="π abc " && strings.TrimSpace(both)=="abc"
        }""",
        "trim()",
    ),
    "strings.Cut, CutPrefix and CutSuffix": (
        "strings",
        """func split() bool {
            x:="head"
            s:=x+"::tail"
            a,b,ok:=strings.Cut(s,"::")
            l,p:=strings.CutPrefix(a,"he")
            r,q:=strings.CutSuffix(b,"il")
            return ok && p && q && l=="ad" && r=="ta"
        }""",
        "split()",
    ),
    "strings.EqualFold": ("strings", "", 'strings.EqualFold("ΣK", "ςk") && !strings.EqualFold("ß", "SS")'),
    "unicode.SimpleFold": ("unicode", "", "unicode.SimpleFold('k') == 'K' && unicode.ToLower('Σ') == 'σ' && unicode.ToTitle('ǆ') == 'ǅ'"),
    "strings.ToLower, ToUpper and ToTitle": (
        "strings",
        """func change() bool {
            a:=strings.ToLower("ΣK")
            b:=strings.ToUpper("ǆς")
            c:=strings.ToTitle("ǆa")
            return a=="σk" && b=="ǄΣ" && c=="ǅA"
        }""",
        "change()",
    ),
    "utf8.AppendRune": (
        "unicode/utf8",
        """func appendChars() bool {
            var b []byte
            b=utf8.AppendRune(b,0x1f553)
            b=utf8.AppendRune(b,0xd800)
            s:=string(b)
            return s=="🕓�"
        }""",
        "appendChars()",
    ),
    "utf8.EncodeRune": (
        "unicode/utf8",
        """func encode() bool {
            var b [5]byte
            p:=b[1:]
            n:=utf8.EncodeRune(p,0x10ffff)
            return n==4 && b[0]==0 && b[1]==0xf4 && b[2]==0x8f && b[4]==0xbf
        }""",
        "encode()",
    ),
    "utf8.DecodeRune": (
        "unicode/utf8",
        """func decode() bool {
            a, n := utf8.DecodeRune([]byte{0xf0,0x9f,0x95,0x93})
            b, k := utf8.DecodeRuneInString("🕓")
            return a == b && a == 0x1f553 && n == 4 && k == 4
        }""",
        "decode()",
    ),
    "encoding/json.Valid": (
        "encoding/json",
        """func valid() bool {
            p := []byte(`{"a":[-2.3e4,true,null,"go"]}`)
            return json.Valid(p) && !json.Valid(p[:len(p)-1]) && !json.Valid([]byte(`[{},]`))
        }""",
        "valid()",
    ),
    "utf8.Valid": (
        "unicode/utf8",
        """func valid() bool {
            p := []byte{0x61,0xf0,0x9f,0x95,0x93}
            return utf8.Valid(p) && !utf8.Valid(p[:4]) && utf8.ValidString("a🕓") && !utf8.FullRune(p[1:4])
        }""",
        "valid()",
    ),
    "utf8.RuneCount": (
        "unicode/utf8",
        """func count() bool {
            p:=[]byte{0x61,0xc2,0xa2,0xff,0xc2}
            return utf8.RuneCount(p)==4 && utf8.RuneCountInString(string(p[1:]))==3
        }""",
        "count()",
    ),
    "bytes.Equal with converted strings": (
        "bytes",
        """func checkBytes(s string) bool {
            b:=[]byte(s)
            prefix:=[]byte("Go")
            target:=[]byte("Go🎈")
            return bytes.HasPrefix(b,prefix) && bytes.Equal(b,target)
        }""",
        'checkBytes("Go🎈")',
    ),
    "bytes.Index": (
        "bytes",
        """func index() bool {
            p:=[]byte{'a','b','a','b','a'}
            sub:=[]byte{'a','b','a'}
            return bytes.Index(p,sub)==0 && bytes.LastIndex(p,sub)==2 &&
                bytes.Count(p,sub)==1 && bytes.HasPrefix(p,sub) && bytes.HasSuffix(p,sub)
        }""",
        "index()",
    ),
    "bytes.EqualFold": (
        "bytes",
        """func fold() bool {
            kelvin:=[]byte{0xe2,0x84,0xaa}
            return !bytes.Equal(kelvin,[]byte{'K'}) && bytes.EqualFold(kelvin,[]byte{'k'}) &&
                bytes.ContainsAny(kelvin,"KK") && bytes.IndexRune(kelvin,'K')==0
        }""",
        "fold()",
    ),
    "utf8.ValidRune": ("unicode/utf8", "", "utf8.ValidRune(0x1f336) && !utf8.ValidRune(0xd800)"),
    "constraints.Integer": (
        "golang.org/x/exp/constraints",
        "func maxValue[T constraints.Integer](a, b T) T {if a>b {return a};return b}",
        "maxValue(uint64(41), uint64(7)) == 41 && maxValue(-3, -8) == -3",
    ),
    "constraints.Integer owners": (
        "golang.org/x/exp/constraints",
        """func cell[T constraints.Integer](v T)*T {return new(v)}
        func sum[T constraints.Integer](a,b *T)T {return *a+*b}
        func shared()bool {
            a,b:=cell(20),cell(22)
            q:=a
            if *a==20 {q=b}
            return sum(a,q)==42
        }""",
        "shared()",
    ),
    "xxhash.Sum64": (
        "github.com/cespare/xxhash/v2",
        """func sums() uint64 {
            var total uint64
            buf := make([]byte, 4104)
            for i := range buf { buf[i] = byte(i*i + 29*i + 17) }
            for off := range 8 {
                for n := range 4097 {
                    total = total*1099511628211 ^ xxhash.Sum64(buf[off:n+off])
                }
            }
            return total
        }""",
        "xxhash.Sum64(nil) == 0xef46db3751d8e999 && sums() == 3092936375507435022",
    ),
    "maps.Equal": (
        "maps",
        """func same() bool {
            var z map[int]int
            m:=make(map[int]int)
            if !maps.Equal(z,m) {return false}
            m[0]=0
            return maps.Equal(m,m) && !maps.Equal(z,m)
        }""",
        "same()",
    ),
    "maps.Copy": (
        "maps",
        """func copyMaps() bool {
            a:=map[string]int{"x":0,"z":3}
            b:=map[string]int{"x":1,"y":2}
            maps.Copy(a,b)
            delete(b,"y")
            return len(a)==3 && a["x"]==1 && a["y"]==2 && a["z"]==3
        }""",
        "copyMaps()",
    ),
    "exp/maps.Equal": (
        "golang.org/x/exp/maps",
        """type Counts map[string]uint16
        func same() bool {
            m:=Counts{"red":34,"blue":0}
            n:=map[string]uint16{"red":34,"green":0}
            if maps.Equal(m,n) {return false}
            delete(n,"green")
            n["blue"]=0
            return maps.Equal(m,n) && maps.Equal(m,m)
        }""",
        "same()",
    ),
    "exp/maps.Copy": (
        "golang.org/x/exp/maps",
        """func copyMaps() bool {
            a:=map[bool]int8{true:4}
            b:=map[bool]int8{true:-128,false:7}
            maps.Copy(a,b)
            return len(a)==2 && a[true]==-128 && a[false]==7
        }""",
        "copyMaps()",
    ),
    "exp/maps.Clear": (
        "golang.org/x/exp/maps",
        """func empty() bool {
            m:=make(map[int]int)
            for i:=range 513 {m[i]=i}
            maps.Clear(m)
            if len(m)!=0 || m==nil {return false}
            m[1]=17
            return m[1]==17 && len(m)==1
        }""",
        "empty()",
    ),
    "errors.New across named results": (
        "errors",
        """func parse(c byte) (digit int, err error) {
            if c<'0' || c>'9' {err=errors.New("digit");return}
            digit=int(c-'0')
            return
        }
        func read(c byte)(int,error){return parse(c)}
        func check() bool {
            n,e:=read('7')
            if n!=7 || e!=nil {return false}
            v,f:=read('A')
            return v==0 && f!=nil && f.Error()=="digit"
        }""",
        "check()",
    ),
    "bytes.Buffer mutable view and independent clone": (
        "bytes",
        """func check() bool {
            var b bytes.Buffer
            b.WriteString("abc")
            b.Bytes()[0]='A'
            p:=bytes.Clone(b.Bytes())
            b.Reset()
            b.WriteByte('x')
            return len(p)==3&&p[0]=='A'&&p[2]=='c'&&b.Len()==1&&b.Bytes()[0]=='x'
        }""",
        "check()",
    ),
    "bytes.Buffer snapshots across writes": (
        "bytes",
        """func check() bool {
            var b bytes.Buffer
            p:=[]byte{'a','b','c'}
            n,err:=b.Write(p[1:])
            p[1]='x'
            b.WriteRune(-1)
            first:=b.String()
            b.Reset()
            b.WriteString("row")
            b.WriteByte('!')
            second:=b.String()
            return n==2&&err==nil&&first=="bc�"&&second=="row!"&&b.Len()==4
        }""",
        "check()",
    ),
    "strings.Builder resets and UTF-8 counts": (
        "strings",
        """func check(s string) bool {
            var b strings.Builder
            n,err:=b.WriteString(s)
            if n!=len(s)||err!=nil{return false}
            b.WriteByte(':')
            b.WriteRune('π')
            v:=b.String()
            b.Reset()
            p:=[]byte{'a','b'}
            b.Write(p)
            p[0]=0
            w:=b.String()
            return v=="name:π"&&w=="ab"&&b.Len()==2
        }""",
        'check("name")',
    ),
    "time.Duration arithmetic and saturation": (
        "time",
        """func check(d,limit time.Duration)bool {
            return d.Hours()==-1.5 && d.Minutes()==-90 && d.Seconds()==-5400 &&
                d.Truncate(time.Hour)==-time.Hour && d.Round(time.Hour)==-2*time.Hour &&
                limit.Abs()==1<<63-1 && limit.Round(10)==limit
        }""",
        "check(-90*time.Minute, -1<<63)",
    ),
    "time.Duration": (
        "time",
        """func check(d time.Duration) bool {
            if d.Nanoseconds()!=-1251789 || d.Microseconds()!=-1251 || d.Milliseconds()!=-1{return false}
            time.Sleep(d)
            time.Sleep(time.Microsecond)
            return time.Hour/time.Minute==60 && 60*time.Second==time.Minute
        }""",
        "check(-1251789*time.Nanosecond)",
    ),
    "cmp.Less in fallible generic factory": (
        "cmp",
        """type Count int
        func cell[T ~int](v T)*T{
            if cmp.Less(v,T(0)){panic(1)}
            return new(v)
        }
        func read(n Count)(r Count){
            defer func(){if recover()!=nil{r=-1}}()
            p:=cell(n)
            return *p
        }""",
        "read(42)==42 && read(-2)==-1",
    ),
    "slices.Index with guarded generic results": (
        "slices",
        """type Count int
        func locate[T ~int](keys []T,v T)(int,T){
            i:=slices.Index(keys,v)
            if i<0{panic(1)}
            return i,v
        }
        func find(v Count)(pos int,found Count){
            defer func(){if recover()!=nil{pos=-1}}()
            keys:=[]Count{7,42,10}
            pos,found=locate(keys,v)
            return
        }
        func check()bool{
            i,x:=find(42)
            j,y:=find(99)
            return i==1&&x==42&&j== -1&&y==0
        }""",
        "check()",
    ),
    "slices.Reverse with successive borrowers": (
        "slices",
        """func reverse(flip bool)bool{
            a:=[]int{1,2,3}
            b:=[]int{5,6}
            p:=a
            if flip{p=b}
            slices.Reverse(p)
            q:=b
            if flip{q=a}
            slices.Reverse(q)
            return a[0]==3&&a[2]==1&&b[0]==6&&b[1]==5
        }""",
        "reverse(true)&&reverse(false)",
    ),
    "xxhash.Sum64 with selected counters": (
        "github.com/cespare/xxhash/v2",
        """type counter struct { count int; digest uint64 }
        type table struct { total int; bins [2]counter }
        func check()bool{
            a:=[]byte{97}
            b:=[]byte{97,98,99}
            var t table
            for i:=range 30{
                var data []byte
                if i%3==0{data=a}else{data=b}
                h:=xxhash.Sum64(data)
                var p *counter
                if h>>63!=0{p=&t.bins[1]}else{p=&t.bins[0]}
                t.total++
                p.count++
                p.digest=h
            }
            return t.total==30 && t.bins[0].count==20 && t.bins[1].count==10 &&
                t.bins[0].digest==0x44bc2cf5ad770999 && t.bins[1].digest==0xd24ec4f1a98c6e5b
        }""",
        "check()",
    ),
    "cmp.Compare with selected array entries": (
        "cmp",
        """type row struct { slots [4]int; high int }
        func greatest()int{
            var r row
            r.slots=[4]int{30,42,34,27}
            for i:=range r.slots{
                var p *int
                if cmp.Compare(r.slots[i],r.high)>0{p=&r.slots[i]}else{p=&r.high}
                n:=*p
                r.high=n
            }
            return r.high
        }""",
        "greatest()==42",
    ),
    "xxhash.Sum64 with a changing header": (
        "github.com/cespare/xxhash/v2",
        """func sum()uint64{
            a:=[]byte{97}
            b:=[]byte{97,98,99}
            var s []byte
            var h uint64
            for i:=range 2{
                if i==0{s=a}else{s=b}
                h^=xxhash.Sum64(s)
            }
            return h
        }""",
        "sum()==0xd24ec4f1a98c6e5b^0x44bc2cf5ad770999",
    ),
    "strings.Join on a package string table": (
        "strings",
        """var parts=[]string{"north",2:"south"}
        func route()bool{
            s:=strings.Join(parts,"/")
            return s=="north//south"
        }""",
        "route()",
    ),
    "strings.EqualFold with static names": (
        "strings",
        """var names=[...]string{"Delta","Σ","K"}
        func lookup(s string)int{
            for i,w:=range names{if strings.EqualFold(w,s){return i}}
            return -1
        }""",
        'lookup("delta")==0&&lookup("ς")==1&&lookup("K")==2&&lookup("no")== -1',
    ),
    "os.Args read in init and in a worker": (
        "os",
        """var count int
        func init(){count=len(os.Args)}
        func read(c chan int){
            n:=0
            for _,arg:=range os.Args{n+=len(arg)}
            c<-n
        }
        func call()bool{
            c:=make(chan int)
            go read(c)
            n:=<-c
            if count!=1||len(os.Args)!=1{return false}
            valid:=n==len(os.Args[0])
            return valid&&n>0
        }""",
        "call()",
    ),
    "strings.Join on a borrowed table suffix": (
        "strings",
        """var parts=[]string{"root","a","b"}
        func route()bool{
            if len(parts)>1{
                path:=parts[1:]
                names:=path[:]
                s:=strings.Join(names,"/")
                return s=="a/b"
            }
            return false
        }""",
        "route()",
    ),
    "uuid.MustParse": (
        "github.com/google/uuid", "",
        'uuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8") == uuid.NameSpaceDNS',
    ),
}


def check(go, source, app, env, ownership=False):
    flags = ["-ownership"] if ownership else []
    result = subprocess.run(
        [go, "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags=-buildid=",
         *flags, "-o", app, source],
        cwd=source.parent, env=env, capture_output=True, text=True,
    )
    if result.returncode:
        diagnostics = sorted({line.split("ownership: ", 1)[1] for line in result.stderr.splitlines()
                              if "ownership: " in line})
        if ownership and diagnostics and "internal compiler error" not in result.stderr:
            return {"status": "rejected", "diagnostics": diagnostics}
        raise RuntimeError(result.stderr)
    run = subprocess.run([app], env=env, capture_output=True, timeout=30, check=True)
    digest = source.with_name("stderr.sha256")
    valid = (hashlib.sha256(run.stderr).hexdigest() == digest.read_text().strip()
             if digest.is_file() else run.stderr == b"ok\n")
    if run.stdout or not valid:
        raise RuntimeError(f"{app.name} produced {run.stdout!r} on stdout and {run.stderr!r} on stderr")
    evidence = {"status": "passed", "sha256": hashlib.sha256(app.read_bytes()).hexdigest()}
    if ownership:
        nm = subprocess.check_output([go, "tool", "nm", app], env=env, text=True)
        symbols = {line.split()[-1] for line in nm.splitlines() if line.split()}
        gc = sorted(sym for sym in symbols if sym.startswith((
            "runtime.gcStart", "runtime.mallocgc", "runtime.gcBgMarkWorker", "runtime.gcWriteBarrier"
        )))
        entry = sorted(sym for sym in symbols if sym.startswith("_rt0_amd64_linux_ownership"))
        if gc or len(entry) != 1:
            raise RuntimeError(f"unexpected runtime symbols in {source}: GC={gc}, entry={entry}")
        probe = "runtime.ownershipCheckCPU" in symbols
        if probe != (env["GOAMD64"] != "v1"):
            raise RuntimeError(f"startup CPU check does not match {env['GOAMD64']} in {source}")
        evidence["startup_symbol"] = entry[0]
        if probe:
            evidence["checked_cpu_level"] = env["GOAMD64"]
    return evidence


def compare(fork, official, source, app, env):
    # Independent caches prevent a matching build ID from reusing the other
    # toolchain's output. Both ordinary programs must print the expected value.
    stock_env = dict(env, GOCACHE=str(app.parent / "stock-cache"))
    fork_env = dict(env, GOCACHE=str(app.parent / "fork-cache"))
    stock = check(official, source, app, stock_env)
    ordinary = check(fork, source, app, fork_env)
    return {"ordinary_matches_official": ordinary == stock,
            "ownership": check(fork, source, app, fork_env, ownership=True)}


def compare_tests(fork, official, root, env):
    """Exercise the same tests through both ordinary drivers and the checked driver."""
    hashes = []
    for go, cache, flags in ((official, "stock-cache", []), (fork, "fork-cache", []),
                             (fork, "fork-cache", ["-ownership"])):
        app = root / "harness.test"
        subprocess.run(
            [go, "test", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags=-buildid=",
             *flags, "-c", "-o", app, "./harness"],
            cwd=Path(__file__).resolve().parent, env=dict(env, GOCACHE=str(root / cache)), check=True,
        )
        result = subprocess.run([app], env=env, capture_output=True, timeout=30, check=True)
        if result.stdout + result.stderr != b"PASS\n":
            raise RuntimeError(f"unexpected test output {result.stdout!r} {result.stderr!r}")
        if not flags:
            hashes.append(hashlib.sha256(app.read_bytes()).digest())
    if hashes[0] != hashes[1]:
        raise SystemExit("ordinary test executable differs from official Go")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fork", type=Path)
    parser.add_argument("official", type=Path)
    parser.add_argument("--benchmarks", action="store_true",
                        help="require every benchmark to pass in both build modes")
    parser.add_argument("--goamd64", choices=("v1", "v2", "v3", "v4"), default="v1",
                        help="choose a microarchitecture level supported by this host")
    args = parser.parse_args()
    fork, official = args.fork.resolve(), args.official.resolve()
    env = dict(os.environ, GOFLAGS="", GOWORK="off", GOOS="linux", GOARCH="amd64", GOAMD64=args.goamd64, CGO_ENABLED="0")
    env.pop("GOROOT", None)
    env["GOTOOLCHAIN"] = "local"
    here = Path(__file__).resolve().parent
    report = {}
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        app = root / "app"
        report["sync.WaitGroup joins with independent ranges and nested workers"] = compare(
            fork, official, here / "mixedworkers.go", app, env)
        if args.benchmarks:
            compare_tests(fork, official, root, env)
            for source in sorted((here.parent / "bench").glob("*/main.go")):
                report[source.parent.name] = compare(fork, official, source, app, env)
            # Compare ordinary code and debug information for APIs outside
            # the checked standard library subsets.
            for name in ("typedatomic.go", "typedsync.go", "joinederrors.go", "byteio.go", "rawfile.go", "timefmt.go"):
                source = here / name
                stock = check(official, source, app, dict(env, GOCACHE=str(root / "stock-cache")))
                ordinary = check(fork, source, app, dict(env, GOCACHE=str(root / "fork-cache")))
                if ordinary != stock:
                    raise SystemExit(f"ordinary {name} executable differs from official Go")
            if not report:
                raise SystemExit("no benchmark programs found")
        else:
            for name in ("go.mod", "go.sum"):
                (root / name).write_bytes((here / name).read_bytes())
            source = root / "main.go"
            for name, (package, declarations, predicate) in cases.items():
                source.write_text(f'package main\nimport "{package}"\n{declarations}\n'
                                  f'func main() {{if {predicate} {{println("ok")}}}}\n')
                report[name] = compare(fork, official, source, app, env)
            report["time.Sleep with forwarded slice"] = compare(
                fork, official, here / "sleep.go", app, env)
            report["io.WriteString with a private buffer and builder"] = compare(
                fork, official, here / "writebuffers.go", app, env)
            report["io.Copy with file descriptors"] = compare(
                fork, official, here / "filecopy.go", app, env)
            report["errors.Is with system and file system errors"] = compare(
                fork, official, here / "fileerrors.go", app, env)
            for name in ("pathvalid", "filemode"):
                report["io/fs " + name] = compare(
                    fork, official, here.parent / "bench" / name / "main.go", app, env)
            report["io.ReadFull and io.Copy with two byte readers"] = compare(
                fork, official, here.parent / "bench" / "readbytes" / "main.go", app, env)
            report["io.ReadFull and io.Copy with two string readers"] = compare(
                fork, official, here.parent / "bench" / "readtext" / "main.go", app, env)
            report["sorted index of JSON event fingerprints"] = compare(
                fork, official, here / "eventindex.go", app, env)
            report["concurrent JSON stream with imported counters and xxhash.Sum64"] = compare(
                fork, official, here / "observed.go", app, env)
            report["concurrent JSON encoding with imported counters and xxhash.Sum64"] = compare(
                fork, official, here / "serialized.go", app, env)
            report["xxhash.Sum64 over forwarded buffers"] = compare(
                fork, official, here / "digest.go", app, env)
            report["xxhash.Sum64 over imported packet pairs"] = compare(
                fork, official, here / "packets.go", app, env)
            report["xxhash.Sum64 with a deferred read across loop replacements"] = compare(
                fork, official, here / "retainedhash.go", app, env)
            report["xxhash.Sum64 over shared package array slices"] = compare(
                fork, official, here / "tablehash.go", app, env)
            report["xxhash.Sum64 with private child arguments and a generic result list"] = compare(
                fork, official, here / "subrangehash.go", app, env)
            report["xxhash.Sum64 with conditional child launches and pointer transfers"] = compare(
                fork, official, here / "dispatchhash.go", app, env)
            report["xxhash.Sum64 with a short-circuit call and a recovery counter"] = compare(
                fork, official, here / "guardhash.go", app, env)
            report["xxhash.Sum64 during recovery with a borrowed slice and map"] = compare(
                fork, official, here / "recoverhash.go", app, env)
            report["xxhash.Sum64 with worker-owned bytes across two blocking selects"] = compare(
                fork, official, here / "selecthash.go", app, env)
            report["xxhash.Sum64 across private byte conversion windows"] = compare(
                fork, official, here / "windowhash.go", app, env)
            report["xxhash.Sum64 with worker-owned snapshots and sized buffers"] = compare(
                fork, official, here / "framehash.go", app, env)
            report["xxhash.Sum64 in a worker after UTF-8 repair, trim and map"] = compare(
                fork, official, here / "maphash.go", app, env)
            report["xxhash.Sum64 with two producer groups and a shared waiter"] = compare(
                fork, official, here / "joinedhash.go", app, env)
            report["xxhash.Sum64 over borrowed record fields"] = compare(
                fork, official, here / "fieldhash.go", app, env)
            report["constraints.Integer updates to imported field borrows"] = compare(
                fork, official, here / "fieldcount.go", app, env)
            report["constraints.Integer preview and update before owner transfer"] = compare(
                fork, official, here / "preview.go", app, env)
            report["constraints.Integer copies of disjoint local field addresses"] = compare(
                fork, official, here / "tally.go", app, env)
            report["constraints.Integer separate fields at variable indices"] = compare(
                fork, official, here / "rowstats.go", app, env)
            report["constraints.Integer loop borrows"] = compare(
                fork, official, here / "split.go", app, env)
            report["constraints.Integer recursive chains"] = compare(
                fork, official, here / "sums.go", app, env)
            report["constraints.Integer worker counters"] = compare(
                fork, official, here / "counter.go", app, env)
            report["bits.RotateLeft64 between channel operations"] = compare(
                fork, official, here / "relay.go", app, env)
            report["strings.Join in a descendant worker"] = compare(
                fork, official, here / "descendant.go", app, env)
            report["sync.WaitGroup producer and consumer joins"] = compare(
                fork, official, here / "joined.go", app, env)
    print(json.dumps(report, indent=2))
    mismatches = [name for name, row in report.items() if not row["ordinary_matches_official"]]
    if args.benchmarks:
        rejected = [name for name, row in report.items() if row["ownership"]["status"] != "passed"]
        if rejected:
            raise SystemExit("ownership rejected benchmarks: " + ", ".join(rejected))
    if mismatches:
        raise SystemExit("ordinary executables differ from official Go for " + ", ".join(mismatches))


if __name__ == "__main__":
    main()
