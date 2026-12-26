// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"html"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCountWindowStream(t *testing.T) {
	dir := setup(t)
	write(t, dir, "relay/relay.go", `package relay
import "syscall"

func Read(fd int, p []byte) (int, error) {
	if len(p) == 0 { return 0, nil }
	n, err := syscall.Read(fd, p)
	return n, err
}
func Write(p []byte) (int, error) { return syscall.Write(syscall.Stdout, p) }
`)
	write(t, dir, "main.go", `package main

import (
	"syscall"

	"example.org/check/relay"
)

func read(p []byte) (int, error) { return relay.Read(syscall.Stdin, p) }

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := relay.Write(p)
		if err != nil || n == 0 {return false}
		p = p[n:]
	}
	return true
}

func main() {
	buf:=make([]byte,4096)
	for {
		n,err:=read(buf)
		if err!=nil || n==0 {break}
		if !write(buf[:n]) {println("short");return}
	}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, data := range [][]byte{nil, []byte("x"), bytes.Repeat([]byte("a\x00b\xffc"), 16385)} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(data)
			out, err := cmd.CombinedOutput()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatalf("%v: %v, got %d bytes, want %d", flags, err, len(out), len(data))
			}
		}
	}
}

func TestCountWindow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"success", "if e==nil {return len(p[:n])};return -1"},
		{"suffix", "_=e;if n<2{return 0};return len(p[n-2:n])+3"},
		{"clipped suffix", "if e!=nil||n<=1{return 0};return len(p[n-2:n:n])+3"},
		{"count", "_=e;if n<0{return -1};return len(p[:n])"},
		{"alternative", "if e==nil||n>=0{return len(p[:n])};return -1"},
		{"inverted", "if !(e!=nil){return len(p[:n])};return -1"},
		{"joined", "if len(p)>0{if e!=nil{return -1}}else if n<0{return -1};return len(p[:n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size(p []byte)(int,error){return len(p),nil}
func checked(p []byte)int{n,e:=size(p);`+tc.body+`}
func main(){p:=make([]byte,5);if checked(p)==5&&checked(p[:0])==0{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

// copy proves a count for either of its inputs. Consume the caller's
// header a few bytes at a time and check that the original is intact.
func TestCountWindowCursor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "part/part.go", `package part
func Step(p []byte)(int,error){buf:=make([]byte,3);return copy(buf,p),nil}`)
	write(t, dir, "main.go", `package main
import "example.org/check/part"
func parts(p []byte)int{
	total:=0
	for len(p)>0{
		n,e:=part.Step(p)
		if e!=nil||n==0{return -1}
		p=p[n:]
		total++
	}
	return total
}
func main(){p:=make([]byte,17);if parts(p)==6&&len(p)==17&&parts(p[:0])==0{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

// The input may supply a successful count or the caller may replace it.
// The header and status on each incoming path must justify that path's value.
func TestCountWindowJoin(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"partial read", "n,e:=read(p);if e!=nil{n=2};println(len(p[:n]))"},
		{"two calls", "n,e:=read(p);if e!=nil{n,e=read(p);if e!=nil{n=2}};println(len(p[:n]))"},
		{"copied result", "n,e:=read(p);k:=n;if nil!=e{k=2};println(len(p[:k:k]))"},
		{"copied status", "n,e:=read(p);s:=e;e=nil;if s!=nil{n=2};println(len(p[:n]))"},
		{"copied pair", "n,e:=read(p);k,s:=n,e;if recoverCount{k,s=read(p)};if s!=nil{k=2};println(len(p[:k]))"},
		{"inner guard", "n,e:=read(p);_,f:=read(p);s:=e;if f!=nil{f=nil};if s!=nil||f!=nil{n=2};println(len(p[:n]))"},
		{"outer guard", "n,e:=read(p);_,f:=read(p);s:=e;if f!=nil{f=nil};if f!=nil||s!=nil{n=2};println(len(p[:n]))"},
		{"loop copies", "n,e:=read(p);k,s:=n,e;for i:=0;i<3;i++{if recoverCount{k,s=read(p)}};if s!=nil{k=2};println(len(p[:k]))"},
		{"alternative guard", "n,e:=read(p);if recoverCount{if n<0{n=2}}else if e!=nil{n=2};println(len(p[:n]))"},
		{"increment", "n,e:=read(p);if e!=nil{n=1}else if n==len(p){n=1};println(len(p[:n+1]))"},
		{"index", "p[1]=2;n,e:=read(p);if e!=nil{n=1}else if n==len(p){n=1};println(p[n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func read(p []byte)(int,error){return syscall.Read(-1,p)}
func run(recoverCount bool){
 p:=make([]byte,2)
 `+tc.body+`
}
func main(){run(false);run(true)}`)
			checkProfiles(t, dir, "2\n2\n")
		})
	}
}

// Count and status take different paths through the receiver. A stale
// error from a previous call must never authorize a negative count.
func TestCountWindowMethod(t *testing.T) {
	checkCountWindowMethod(t, `func (p *Progress) Record(n int,e error)(int,error) {
	if p.Err!=nil{return 0,p.Err}
	if n>0{
		p.Total+=n
		p.Err=e
		return n,nil
	}
	return n,e
}`)
}

// The count is copied before the test. A positive result can
// suppress an error until the next call, but a negative sentinel
// must still reach its original status check.
func TestCountWindowNamedResults(t *testing.T) {
	checkCountWindowMethod(t, `func (p *Progress) Record(n int,e error)(size int, status error){
	if p.Err!=nil { return 0,p.Err }
	size,status=n,e
	if n>0 { p.Total,p.Err,status=p.Total+n,status,nil }
	return
}`)
}

func checkCountWindowMethod(t *testing.T, method string) {
	t.Helper()
	dir := setup(t)
	write(t, dir, "stream/progress.go", `package stream
type Progress struct { Total int; Err error }
`+method)
	write(t, dir, "main.go", `package main
import ("syscall";"example.org/check/stream")
func main(){
	var state stream.Progress
	b:=make([]byte,32)
	for{
		n,e:=syscall.Read(0,b)
		k,s:=state.Record(n,e)
		if s!=nil{return}
		if k==0{break}
		print(string(b[:k]))
	}
	n,e:=syscall.Read(-1,b)
	k,s:=state.Record(n,e)
	if s==nil{println(len(b[:k]));return}
	if s==syscall.EBADF{println(state.Total)}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		input := strings.Repeat("hello", 21)
		cmd.Stdin = strings.NewReader(input)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != input+"105\n" {
			t.Fatalf("%v: %v, got %q", flags, err, out)
		}
	}
}

func TestCountWindowMinimum(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func run(p []byte)int{
 if len(p)<3{return 0}
 n,e:=syscall.Read(-1,p)
 if e!=nil{n=3}
 return len(p[:n])
}
func main(){
 p:=make([]byte,4)
 println(run(p),run(p[:3]),run(p[:2]))
}`)
	checkProfiles(t, dir, "3 3 0\n")
}

func TestCountWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"weaker guard", "if len(p)<2{return 0};n,e:=read(p);if e!=nil{n=3};return len(p[:n])"},
		{"changed after guard", "if len(p)<2{return 0};p=p[:1];n,e:=read(p);if e!=nil{n=2};return len(p[:n])"},
		{"skipped guard", "n,e:=read(p);if e!=nil{if len(p)>0&&len(p)<3{return 0};n=3};return len(p[:n])"},
		{"wrong guard", "q:=make([]byte,4);if len(q)<2{return 0};n,e:=read(p);if e!=nil{n=2};return len(p[:n])"},
		{"unproved minimum", "n,e:=read(p);if e!=nil{n=1};return len(p[:n])"},
		{"cleared copy", "n,e:=read(p);s:=e;s=nil;if s!=nil{return 0};return len(p[:n])"},
		{"replaced count", "n,e:=read(p);s:=e;n,_=read(p);if s!=nil{return 0};return len(p[:n])"},
		{"mismatched copies", "n,_:=read(p);_,e:=read(p);k,s:=n,e;if s!=nil{return 0};return len(p[:k])"},
		{"unrelated guards", "n,_:=read(p);_,e:=read(p);_,f:=read(p);if e!=nil||f!=nil{return 0};return len(p[:n])"},
		{"mixed pair", "n,e:=read(p);k,s:=n,e;if len(p)>0{_,s=read(p)};if s!=nil{return 0};return len(p[:k])"},
		{"loop copy", "n,e:=read(p);s:=e;for i:=0;i<2;i++{n,_=read(p)};if s!=nil{return 0};return len(p[:n])"},
		{"resliced copy", "n,e:=read(p);k,s:=n,e;p=p[:0];if s!=nil{return 0};return len(p[:k])"},
		{"stale pair", "n,e:=read(p);k:=n;_,e=read(p);if e!=nil{k=0};return len(p[:k])"},
		{"wrong call", "n,e:=read(p);if e!=nil{n,_=read(p)};return len(p[:n])"},
		{"stale header", "n,e:=read(p);if e!=nil{n=0}else{p=p[:0]};return len(p[:n])"},
		{"short branch", "q:=make([]byte,4);n,e:=read(q);if e!=nil{q=q[:1];n=2};return len(q[:n])"},
		{"one past index", "q:=make([]byte,4);n,e:=read(q);if e!=nil{n=4}else if n==len(q){return 0};return int(q[n])"},
		{"overflow", "q:=make([]byte,4);n,e:=read(q);if e!=nil{n=1<<63-1}else if n==len(q){return 0};return len(q[:n+1])"},
		{"replacement below low", "q:=make([]byte,4);n,_:=read(q);if n<2{n=1};return len(q[2:n])"},
		{"unchecked", "n,_:=read(p);return len(p[:n])"},
		{"short suffix", "n,e:=read(p);if e==nil&&n>0{return len(p[n-2:n])};return 0"},
		{"larger low", "n,_:=read(p);if n>=1{return len(p[n-(-1):n])};return 0"},
		{"other count", "n,_:=read(p);m,_:=read(p);if n>=2&&m>=2{return len(p[m-2:n])};return 0"},
		{"reassigned source", "n,_:=read(p);k:=n;n=0;if n>=0{return len(p[:k])};return 0"},
		{"reassigned witness", "n,_:=read(p);k:=n;k,_=read(p);if k>=0{return len(p[:n])};return 0"},
		{"swapped count", "n,_:=read(p);k:=0;n,k=k,n;if n>=0{return len(p[:k])};return 0"},
		{"unrelated copies", "n,_:=read(p);m,_:=read(p);x,y:=n,m;if x>=0{return len(p[:y])};return 0"},
		{"indirect guard", "n,_:=read(p);k:=n;alias:=&k;*alias=1;if k>=0{return len(p[:n])};return 0"},
		{"loop generation", "n,_:=read(p);k:=n;for i:=0;i<len(p);i++{n,_=read(p)};if k>=0{return len(p[:n])};return 0"},
		{"stale count", "n,_:=read(p);if n>=2{n,_=read(p);return len(p[n-2:n])};return 0"},
		{"stale suffix", "n,_:=read(p);if n>=2{p=p[:0];return len(p[n-2:n])};return 0"},
		{"error edge", "n,e:=read(p);if e!=nil{return len(p[:n])};return 0"},
		{"sibling", "n,e:=read(p);if len(p)>1{if e!=nil{return 0}};return len(p[:n])"},
		{"unrelated", "n,_:=read(p);_,e:=read(p);if e!=nil{return 0};return len(p[:n])"},
		{"rebound count", "n,e:=read(p);if e!=nil{return 0};n=-1;return len(p[:n])"},
		{"rebound status", "n,e:=read(p);_,e=read(p);if e!=nil{return 0};return len(p[:n])"},
		{"other header", "q:=make([]byte,16);n,e:=read(q);if e!=nil{return 0};return len(p[:n])"},
		{"advanced", "n,e:=read(p);if e!=nil||len(p)==0{return 0};p=p[1:];return len(p[:n])"},
		{"second advance", "n,e:=read(p);if e!=nil{return 0};p=p[n:];p=p[n:];return len(p)"},
		{"loop", "n,e:=read(p);if e!=nil{return 0};for range 2 {p=p[n:]};return len(p)"},
		{"skip guard", "n,e:=read(p);if e!=nil&&n==0{return 0};return len(p[:n])"},
		{"wrong tuple", "n,e:=mixed(p);if e!=nil{return 0};return len(p[:n])"},
		{"wrong bound", "n,e:=large(p);if e!=nil{return 0};return len(p[:n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func read(p []byte)(int,error){return syscall.Read(syscall.Stdin,p)}
func mixed(p []byte)(int,error){n,_:=read(p);_,e:=read(p);return n,e}
func large(p []byte)(int,error){if len(p)==0{return 1,nil};return read(p)}
func checked(p []byte)int{`+tc.body+`}
func main(){p:=make([]byte,4);println(checked(p))}`)
			rejectProfiles(t, dir)
		})
	}
}

// Use the ordinary library as the oracle. A quoted line, a doubled
// quote, and CRLF may each straddle the command's 4096-byte buffer.
func TestCSVStat(t *testing.T) {
	dir := setup(t)
	for _, f := range []string{"go.mod", "main.go", "csv/csv.go"} {
		data, err := os.ReadFile(filepath.Join("testdata/csvstat", f))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, f, string(data))
	}
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for i, input := range []string{
			"", "\n\r\n", "\r", ",,", "a,b\n1,2", "a,b\n1", "a\x00b,\xff\n",
			"a,b\r\n\"first\nsecond\",\"a\"\"b\"\r\n", "a\"b", "\"abc", "\"a\"b",
			strings.Repeat("a", 4095) + "\r\nb\r",
			"\"" + strings.Repeat("a", 4094) + "\"\"x\",z\n",
			"\"" + strings.Repeat("a", 4094) + "\nend\",\r\n",
			strings.Repeat(",,\"x,y\"\n", 32769),
		} {
			records, err := csv.NewReader(strings.NewReader(input)).ReadAll()
			want, diagnostic := "", "csvstat: invalid CSV\n"
			if err == nil {
				width := 0
				if len(records) > 0 {
					width = len(records[0])
				}
				want, diagnostic = fmt.Sprintf("%d %d\n", len(records), width), ""
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(input)
			var log bytes.Buffer
			cmd.Stderr = &log
			got, err := cmd.Output()
			if err != nil || string(got) != want || log.String() != diagnostic {
				t.Fatalf("%v input %d: got %q, %q, %v, want %q, %q", flags, i, got, &log, err, want, diagnostic)
			}
		}
	}
}

func TestHTMLEscape(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile("testdata/htmlescape/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for i, input := range []string{
			"", "<a title=\"a&b\">'", "\xff\x00&\x80",
			strings.Repeat("&", 4095) + "π\n",
			strings.Repeat("a<'bc>\x00&\xff", 16385),
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(input)
			got, err := cmd.CombinedOutput()
			want := html.EscapeString(input)
			if err != nil || string(got) != want {
				t.Fatalf("%v input %d: %v, got %d bytes, want %d", flags, i, err, len(got), len(want))
			}
		}
	}
}

func TestAllocationCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Size(p []byte)(int,error){return len(p),nil}`)
	write(t, dir, "main.go", `package main
import ("strings";"example.org/check/leaf")
func run(p []byte){
	n,e:=leaf.Size(p)
	if e!=nil{return}
	a:=make([]byte,n)
	d:=make([]byte,0,n)
	var c []byte
	c=append(c,make([]byte,n)...)
	var b strings.Builder
	b.Grow(len(p))
	b.Grow(n)
	b.Write(p)
	println(len(a),cap(d),len(c),b.Len())
}
func main(){run(nil);run([]byte{1,2,3})}`)
	checkProfiles(t, dir, "0 0 0 0\n3 3 3 3\n")
}

func TestRejectAllocationCount(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "n,_:=read(p);a:=make([]byte,n);println(len(a))"},
		{"failure", "n,e:=read(p);if e==nil{return};a:=make([]byte,n);println(len(a))"},
		{"width", "n,e:=read(p);if e!=nil{return};a:=make([]uint64,n);println(len(a))"},
		{"capacity", "n,e:=read(p);if e!=nil{return};a:=make([]byte,1,n);println(len(a))"},
		{"unrelated", "n,_:=read(p);_,e:=read(p);if e!=nil{return};var a []byte;a=append(a,make([]byte,n)...);println(len(a))"},
		{"mutated", "n,e:=read(p);if e!=nil{return};n--;a:=make([]byte,n);println(len(a))"},
		{"narrow source", "n:=len(p);a:=make([]int,n);println(len(a))"},
		{"zero width", "s:=make([]struct{},1);n:=len(s);a:=make([]byte,n);println(len(a))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func read(p []byte)(int,error){return syscall.Read(syscall.Stdin,p)}
func run(p []byte){`+tc.body+`}
func main(){run(nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestNumstat(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile("testdata/numstat/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	const max = "18446744073709551615"
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for i, tc := range []struct{ input, want string }{
			{"", "0 0 0\n"},
			{"1\t2\ta\n-\t-\tb\n4\t5\tα β", "5 7 1\n"},
			{"1\t2\t" + strings.Repeat("x", 8186) + "\n3\t4\tz\n", "4 6 0\n"},
			{strings.Repeat("10\t22\tx\n", 1024), "10240 22528 0\n"},
			{strings.Repeat("10\t22\tx\n", 8193), "81930 180246 0\n"},
			{max + "\t" + max + "\tfile", max + " " + max + " 0\n"},
			{"18446744073709551616\t1\toverflow", ""},
			{max + "\t1\ta\n1\t0\tb", ""},
			{"1\t" + max + "\ta\n0\t1\tb", ""},
			{"1\t-\tx", ""}, {"\t2\tx", ""}, {"1\t2", ""}, {"1\t2\t", ""}, {"1\t2\tx\n\n", ""},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.input)
			var log bytes.Buffer
			cmd.Stderr = &log
			got, err := cmd.Output()
			var diagnostic string
			if tc.want == "" {
				diagnostic = "numstat: invalid record or overflow\n"
			}
			if err != nil || string(got) != tc.want || log.String() != diagnostic {
				t.Fatalf("%v case %d: got %q, %q, %v, want %q, %q", flags, i, got, &log, err, tc.want, diagnostic)
			}
		}
	}
}

// A count may be valid even when its matching status reports a short
// operation. Carry that fact through a join, an unchanged pair of
// locals, and an imported declaration with the buffer in a later slot.
func TestCountOnFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "part/count.go", `package part
import "io"
func step(p []byte)(int,error){return copy(p,"abc"),io.ErrUnexpectedEOF}
func Fill(skip bool,p []byte)(int,error){
	if skip {return 0,nil}
	n,err:=step(p)
	return n,err
}`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/part")
func split(p []byte)([]byte,[]byte,error){
	n,e:=part.Fill(false,p)
	return p[:n],p[n:],e
}
func check(p []byte,want int)bool{
	a,b,e:=split(p)
	if e!=io.ErrUnexpectedEOF || len(a)!=want || len(b)!=len(p)-want{return false}
	n,_:=part.Fill(false,p)
	buf:=make([]byte,n)
	if len(buf)!=want{return false}
	m,_:=part.Fill(true,p)
	return len(p[:m])==0
}
func main(){
	p:=make([]byte,131073)
	if check(p,3)&&check(p[:2],2)&&check(p[:0],0)&&check(nil,0)&&p[2]=='c'{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectCountOnFailure(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"prefix", "n,_:=part.Fill(false,p);return len(p[:n])"},
		{"suffix", "n,_:=part.Fill(false,p);return len(p[n:])"},
		{"allocation", "n,_:=part.Fill(false,p);s:=make([]byte,n);return len(s)"},
		{"nonzero", "n,_:=part.Fill(false,p);if n!=0{return int(p[0])};return 0"},
		{"zero exit", "n,_:=part.Fill(false,p);if 0==n{return 0};return int(p[0])"},
		{"mutated", "n,_:=part.Fill(true,p);n++;return len(p[:n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "part/count.go", `package part
import "syscall"
func Fill(skip bool,p []byte)(int,error){
	if skip{return len(p),nil}
	return syscall.Read(-1,p)
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/part"
func check(p []byte)int{`+tc.body+`}
func main(){println(check(nil))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStaleCountBound(t *testing.T) {
	const decl = "//go:noinline\nfunc Size(p []byte)(int,error){return "
	checkStaleEffect(t, decl+"len(p),nil}", decl+"-1,nil}",
		"p:=make([]byte,2);n,_:=leaf.Size(p);if len(p[:n])==2", "runtime.panicBounds")
}

func TestByteSpan(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile("testdata/bytespan/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ input, want string }{
			{"", "empty\n"},
			{"\xff", "1 255 255\n"},
			{"\x00\xff", "2 0 255\n"},
			{"a" + strings.Repeat("b", 65535) + "c", "65537 97 99\n"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.input)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("%v, %d bytes: %v, got %q, want %q", flags, len(tc.input), err, out, tc.want)
			}
		}
	}
}

// An exported count may refer to the initial length after guarded
// clipping and a deferred call. Spare capacity cannot justify a cut.
func TestCountWindowClipped(t *testing.T) {
	dir := setup(t)
	write(t, dir, "part/part.go", `package part
func finish(){}
func Size(p []byte)(int,error){
 defer finish()
 if len(p)>3{p=p[:3]}
 return len(p),nil
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/part"
func consume(p []byte)int{n,e:=part.Size(p);if e!=nil{return -1};return len(p[:n])}
func main(){p:=make([]byte,5);println(consume(p),consume(p[:1]),consume(p[:0]))}`)
	checkProfiles(t, dir, "3 1 0\n")
}

func TestCountWindowGrowthReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", "if cap(p)>3{p=p[:3]}"},
		{"different input", "if len(q)>3{p=p[:3]}"},
		{"alternative", "if len(p)>3 || len(q)>3{p=p[:3]}"},
		{"replacement", "p=q"},
		{"loop", "for i:=range 2{if i>0{p=q}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size(p,q []byte)(int,error){`+tc.body+`;return len(p),nil}
func consume(p,q []byte)int{n,e:=size(p,q);if e!=nil{return -1};return len(p[:n:n])}
func main(){p:=make([]byte,4);q:=make([]byte,5);println(consume(p[:0],q))}`)
			rejectProfiles(t, dir)
		})
	}
}
