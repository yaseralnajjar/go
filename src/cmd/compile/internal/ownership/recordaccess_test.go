// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

const errorState = `
type State struct{ Count int; err, saved error }
func(s *State) Stop(){s.err=io.EOF}
func(s *State) Save(){s.saved=s.err}
func(s *State) Restore(){s.err=s.saved}
func(s *State) Peek()error{return s.err}
func(s *State) Take()error{x:=s.err;s.err=nil;return x}
func(s *State) Other() error { return io.ErrClosedPipe }
`

func TestErrorSnapshots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Read(n int) (int,error) { if n==0{return n,io.EOF};return n,nil }
func Copy(n int)(int,error){
 i,e:=Read(n)
 a:=e
 b:=a
 a=nil
 e=io.ErrUnexpectedEOF
 if a!=nil||e!=io.ErrUnexpectedEOF{return 0,e}
 return i,b
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){
 for i:=range 8{
  n,e:=leaf.Copy(i)
  saved:=e
  e=io.ErrClosedPipe
  if n!=i||e!=io.ErrClosedPipe{return}
  if i==0{
   if saved!=io.EOF||saved.Error()!="EOF"{return}
  }else if saved!=nil{return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordAccess(t *testing.T) {
	const body = `
 s.Count=42
 s.Stop()
 s.Save()
 first:=s.Take()
 empty:=s.Take()
 if first!=io.EOF||empty!=nil||s.Count!=42{return}
 s.Restore()
 if e:=s.Take();e!=io.EOF||e.Error()!="EOF"{return}
 s.Restore()
 s.Take()
 if s.Peek()!=nil{return}
 s.Restore()
 if s.Take()!=io.EOF||s.Take()!=nil{return}
 for i:=range 4 {
  s.Stop()
  if i==0&&s.Take()!=io.EOF{return}
  e:=s.Peek()
  if (i==0)!=(e==nil){return}
  if i!=0||s.Take()!=nil{continue}
 }
 println("ok")
}`
	for _, tc := range []struct {
		name, decl string
		imported   bool
	}{
		{"local", "var s State", false},
		{"pointer", "s:=new(State)", false},
		{"imported", "var s leaf.State", true},
		{"imported pointer", "s:=new(leaf.State)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := "package main\nimport \"io\"\n"
			if tc.imported {
				write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+errorState)
				src += "import \"example.org/check/leaf\"\n"
			} else {
				src += errorState
			}
			write(t, dir, "main.go", src+"func main(){"+tc.decl+"\n"+body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// The same storage flows through functions and methods in either
// direction. A helper can move the record to another argument
// position, but may never substitute a different binding.
const stateTransfers = `
func Replace(n int,s *State,e error) error {
 old:=s.err
 s.Count=n
 s.err=e
 return old
}
func Clear(s *State)error{return s.Take()}
func(s *State) Reset(n int)error{return Replace(n,s,nil)}
func Set(n int,e error,s *State)error{return Replace(n,s,e)}
`

func TestRecordParameters(t *testing.T) {
	for _, imported := range []bool{false, true} {
		dir := setup(t)
		src := "package main\nimport \"io\"\n"
		defs := errorState + stateTransfers
		if imported {
			write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+defs)
			src += "import . \"example.org/check/leaf\"\n"
		} else {
			src += defs
		}
		write(t, dir, "main.go", src+`
func main(){
 var a State
 b:=new(State)
 for i:=range 12{
  if Replace(i,&a,io.EOF)!=nil{return}
  if Set(i+1,io.ErrClosedPipe,b)!=nil{return}
  if i%2==0{
   if a.Reset(4)!=io.EOF||a.Count!=4{return}
  }else{
   e:=Clear(&a)
   if e!=io.EOF||a.Count!=i{return}
  }
  if b.Count!=i+1||Clear(b)!=io.ErrClosedPipe{return}
 }
 println("ok")
}`)
		checkProfiles(t, dir, "ok\n")
	}
}

// A local function value with a single reaching target is resolved
// before record expansion. The call must update the original receiver.
func TestRecordParameterBinding(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nimport \"io\"\n"+errorState+stateTransfers+`func main(){
 var s State
 f:=Clear
 println(f(&s)==nil)
 s.Stop()
 e:=f(&s)
 println(e==io.EOF,s.err==nil)
}`)
	checkProfiles(t, dir, "true\ntrue true\n")
}

func TestRecordParameterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", "p:=&s;Replace(1,&s,nil);p.err=io.EOF"},
		{"deferred", "defer Clear(&s)"},
		{"stale", "s.Stop();if s.err!=nil{Clear(&s);println(s.err.Error())}"},
		{"reassigned", "p:=new(State);if s.Count!=0{p=new(State)};Clear(p)"},
		{"indirect", "f:=Clear;if s.Count!=0{f=nil};println(f(&s)==nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+errorState+stateTransfers+"func main(){var s State;"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordAccessReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained address", "p:=&s;s.Stop();p.err=nil"},
		{"defer", "defer s.Stop()"},
		{"method value", "f:=s.Take;e:=f();println(e==nil)"},
		{"capture", "f:=func(){s.err=nil};s.Stop();f()"},
		{"stale guard", "s.Stop();if s.err!=nil{s.Take();println(s.err.Error())}"},
		{"guard on source", "s.Stop();e:=s.err;if s.err!=nil{println(e.Error())}"},
		{"guard on copy", "s.Stop();e:=s.err;s.err=nil;if e!=nil{println(s.err.Error())}"},
		{"captured copy", "s.Stop();e:=s.err;f:=func(){println(e==nil)};f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+errorState+"func main(){var s State;"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordAccessWithinPackage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+errorState+`
func Result() error {
 var s State
 s.Stop()
 return s.Take()
}
func Checked() bool {
 s:=new(State)
 s.Stop()
 return s.Take()==io.EOF && s.Take()==nil
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){
 var s leaf.State
 s.Stop()
 if s.Take()==io.EOF && leaf.Result()==io.EOF && leaf.Checked(){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const batchState = `
type Batch struct {
	N, Saved int
	err, saved error
}
func (s *Batch) Fill() {
	s.N,s.err=42,io.EOF
	s.Saved,s.saved=19,io.ErrClosedPipe
}
func (s *Batch) Swap() {
	s.N,s.Saved,s.err,s.saved=s.Saved,s.N,s.saved,s.err
}
func (s *Batch) Take() (int,error) {
	n,e:=s.N,s.err
	s.N,s.err=0,nil
	return n,e
}
func (s *Batch) Peek() (int,int,error) {return s.N,s.Saved,s.err}
func (s *Batch) Last() error {e:=s.err;s.err=nil;return e}
func Forward() (int,error) {
	var s Batch
	s.Fill()
	return s.Take()
}
func WithCount(n int) (int,error) {
	s:=new(Batch)
	s.Fill()
	return n,s.Last()
}
`

func TestRecordAccessTuple(t *testing.T) {
	for _, tc := range []struct{ name, prefix, decl string }{
		{"value", "", "var s Batch"},
		{"pointer", "", "s:=new(Batch)"},
		{"import", "leaf.", "var s leaf.Batch"},
		{"import pointer", "leaf.", "s:=new(leaf.Batch)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := "package main\nimport \"io\"\n"
			if tc.prefix != "" {
				write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+batchState)
				src += "import \"example.org/check/leaf\"\n"
			} else {
				src += batchState
			}
			write(t, dir, "main.go", src+"func main(){"+tc.decl+`
 s.Fill()
 s.Swap()
 a,b,e:=s.Peek()
 if a!=19||b!=42||e!=io.ErrClosedPipe{return}
 s.Swap()
 n,err:=s.Take()
 if n!=42||err!=io.EOF{return}
 i,j,after:=s.Peek()
 if i!=0||j!=19||after!=nil{return}
 s.Swap()
 s.Take()
 if s.Last()!=nil{return}
 m,f:=`+tc.prefix+`Forward()
 if m!=42||f!=io.EOF{return}
 x,y:=`+tc.prefix+`WithCount(23)
 if x==23&&y==io.EOF{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecordAccessTupleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "p:=&s;n,e:=s.Take();println(p.N,n,e==nil)"},
		{"capture", "f:=func(){s.Fill()};f();n,e:=s.Take();println(n,e==nil)"},
		{"deferred", "defer s.Take()"},
		{"method value", "take:=s.Take;n,e:=take();println(n,e==nil)"},
		{"stale field", "if s.err!=nil{s.Take();println(s.err.Error())}"},
		{"stale result", "n,e:=s.Take();if e!=nil{println(n,s.err.Error())}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+batchState+"func main(){var s Batch;s.Fill();"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

const progressRecord = `
type Progress struct {
	Total, Last int
	Err error
}
func (p *Progress) Record(n int, err error) {
	p.Total += n
	p.Last, p.Err = n, err
}
func (p *Progress) Replace(n int, err error) (int, error) {
	k, prior := p.Last, p.Err
	p.Last, p.Err = 0, nil
	p.Last, p.Err = n, err
	return k, prior
}
func (p *Progress) Clear(err error) error {
	old := p.Err
	p.Err = err
	return old
}
`

// A method's inputs are values, even when supplied by the receiver.
// Check that the body cannot read its own partially committed stores.
func TestRecordInputs(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"local", "var p Progress"},
		{"imported", "var p leaf.Progress"},
		{"allocated", "p:=new(leaf.Progress)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := "package main\nimport \"io\"\n"
			if tc.name == "local" {
				src += progressRecord
			} else {
				write(t, dir, "leaf/state.go", "package leaf\n"+progressRecord)
				src += "import \"example.org/check/leaf\"\n"
			}
			write(t, dir, "main.go", src+`
func emit(n int)int{print(n);return n}
func eof()error{println("eof");return io.EOF}
func main(){
	`+tc.decl+`
	p.Record(emit(1)+emit(2),eof())
	if p.Total!=3||p.Err!=io.EOF{return}
	n,old:=p.Replace(p.Last,p.Err)
	if n!=3||old!=io.EOF||p.Err!=io.EOF||p.Last!=3{return}
	if p.Clear(nil)!=io.EOF||p.Clear(io.ErrClosedPipe)!=nil{return}
	_,kept:=p.Replace(2,p.Err)
	if kept!=io.ErrClosedPipe||p.Last!=2{return}
	count,_:=p.Replace(3,p.Err)
	if count!=2||p.Err!=io.ErrClosedPipe{return}
	if p.Err==io.ErrClosedPipe||p.Clear(eof())==nil{println(p.Err==io.ErrClosedPipe)}
}`)
			checkProfiles(t, dir, "12eof\ntrue\n")
		})
	}
}

// The single tuple producer runs once before any field update. Each
// worker owns a separate reader and preserves the final partial count.
func TestWorkerReadRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "report/report.go", "package report\n"+progressRecord)
	write(t, dir, "main.go", `package main
import("example.org/check/report";"io";"strings")
func scan() bool {
	r:=strings.NewReader("abcdEFGH123")
	buf:=make([]byte,4)
	var p report.Progress
	for i:=range 3 {
		p.Record(io.ReadFull(r,buf))
		if i<2&&(p.Err!=nil||p.Last!=4){return false}
	}
	n,e:=p.Replace(0,nil)
	if n!=3||e!=io.ErrUnexpectedEOF||p.Total!=11||p.Err!=nil{return false}
	p.Record(io.ReadFull(r,buf))
	return p.Err==io.EOF&&p.Last==0&&p.Total==11
}
func worker(done chan<- int) {
	n:=0
	for range 64{if scan(){n++}}
	done<-n
}
func main(){
	c:=make(chan int,4)
	for range 4{go worker(c)}
	n:=0
	for range 4{n+=<-c}
	println(n)
}`)
	checkProfiles(t, dir, "256\n")
}

func TestRecordInputReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"address", "q:=&p;p.Record(1,io.EOF);q.Err=nil"},
		{"captured receiver", "defer func(){p.Err=nil}();p.Record(1,io.EOF)"},
		{"nested capture", "f:=func(){g:=func(){p.Err=nil};g()};p.Record(1,io.EOF);f()"},
		{"stale guard", "if p.Err!=nil{p.Record(1,nil);println(p.Err.Error())}"},
		{"defer", "defer p.Record(1,io.EOF)"},
		{"method value", "f:=p.Record;f(1,io.EOF)"},
		{"mutable input", "n:=1;p.Record(n,reset(&n))"},
		{"fresh identities", "p.Record(1,fresh());_,e:=p.Replace(2,fresh());println(e==p.Err)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("errors";"io")
`+progressRecord+`
func reset(p *int)error{*p=0;return io.EOF}
func fresh()error{return errors.New("EOF")}
func main(){var p Progress;p.Err=io.EOF;`+tc.body+`}`)
			switch tc.name {
			case "mutable input":
				rejectProfilesWith(t, dir, "cannot snapshot a record argument")
			case "fresh identities":
				rejectProfilesWith(t, dir, "cannot compare error identities")
			default:
				rejectProfiles(t, dir)
			}
		})
	}
}

// The outer declaration comes first. A reader must check the same
// chain again after the unified reader gives each method a new receiver.
const transferChain = `
type Status struct { Total int; err error }
func(s *Status) Finish(n int, err error) (int, error) {
 s.put(n,err)
 return s.flush()
}
func(s *Status) flush() (int,error) {
 n:=s.Total
 return n,s.take()
}
func(s *Status) take() error { r:=s.err; s.err=nil; return r }
func(s *Status) put(n int,e error) { s.Total+=n; s.err=e }
func(s *Status) Peek() error { return s.err }
`

func TestRecordAccessComposition(t *testing.T) {
	const body = `
 a,e:=s.Finish(20,io.EOF)
 if a!=20||e!=io.EOF||s.Peek()!=nil{return}
 b,x:=s.Finish(22,io.ErrClosedPipe)
 if b==42&&x==io.ErrClosedPipe&&s.Peek()==nil{println("ok")}
}`
	checkRecordTransfers(t, transferChain, body)
}

func checkRecordTransfers(t *testing.T, methods, body string) {
	t.Helper()
	for _, tc := range []struct{ name, decl string }{
		{"local", "var s Status"},
		{"imported", "s:=new(leaf.Status)"},
		{"forwarded", "var s leaf.Status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := "package main\nimport \"io\"\n" + methods + "func main(){" + tc.decl + body
			if tc.name != "local" {
				write(t, dir, "leaf/status.go", "package leaf\n"+methods)
				imports := "\nimport (\"io\";\"example.org/check/leaf\")\n"
				if tc.name == "forwarded" {
					write(t, dir, "mid/call.go", "package mid"+imports+"func Run(){"+tc.decl+body)
					source = "package main\nimport \"example.org/check/mid\"\nfunc main(){mid.Run()}"
				} else {
					source = "package main" + imports + "func main(){" + tc.decl + body
				}
			}
			write(t, dir, "main.go", source)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecordAccessSnapshots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/status.go", "package leaf\n"+transferChain+`
func (s *Status) Restore(n int, e error) (int,error) {
 s.put(n, e)
 s.rotate(s.Total,s.err)
 return s.flush()
}
func (s *Status) rotate(n int, e error) {
 s.Total,s.err=0,nil
 s.put(n,e)
}
`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/leaf")
func amount() int { print("count ");return 13 }
func status() error { print("status ");return io.EOF }
func main(){
 var s leaf.Status
 s.Total=29
 n,e:=s.Restore(amount(),status())
 if n==42 && e==io.EOF && s.Peek()==nil {println("ok")}
}`)
	checkProfiles(t, dir, "count status ok\n")
}

func TestRecordAccessCompositionReject(t *testing.T) {
	for _, tc := range []struct{ name, method, body string }{
		{"reassigned", "s=nil;return s.take()", "s.Drain()"},
		{"different receiver", "var other *Status;return other.take()", "s.Drain()"},
		{"recursive", "s.put(1,nil);return s.Drain()", "s.Drain()"},
		{"defer", "defer s.take();return s.err", "s.Drain()"},
		{"method value", "take:=s.take;return take()", "s.Drain()"},
		{"alias", "return s.take()", "p:=&s;s.Drain();p.err=nil"},
		{"stale guard", "return s.take()", "if s.err!=nil{s.Drain();println(s.err.Error())}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+transferChain+"func(s *Status) Drain()error{"+tc.method+"}\nfunc main(){var s Status;s.err=io.EOF;"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// The first error survives until a consumer takes it. A forced update
// can clear the saved error. Each inner call sees the argument values
// that existed before any of its stores.
func TestRecordAccessBranches(t *testing.T) {
	const methods = `
func (s *Status) Update(n int, e error, force bool) {
	if !force && s.err != nil {
		s.Total += n
	} else {
		if n > 0 || force {
			s.put(n,e)
		}
	}
}
func (s *Status) ResetIfFailed() error {
	if old := s.take(); old != nil {
		s.Total=0
		s.err=old
	}
	return s.err
}
func (s *Status) SwapIfFailed(n int,e error) {
	if s.err != nil {
		old,prior:=s.Total,s.err
		s.Total,s.err=n,e
		if n<old {
			s.Total,s.err=old,prior
		}
	}
}
`
	const run = `
	s.Update(0,io.ErrClosedPipe,false)
	if s.Peek()!=nil{return}
	s.Update(10,io.EOF,false)
	s.Update(12,io.ErrClosedPipe,false)
	if s.Total!=22||s.Peek()!=io.EOF{return}
	s.SwapIfFailed(7,io.ErrClosedPipe)
	if s.Total!=22||s.Peek()!=io.EOF{return}
	s.SwapIfFailed(42,io.ErrClosedPipe)
	if s.Total!=42||s.Peek()!=io.ErrClosedPipe{return}
	if e:=s.ResetIfFailed();e!=io.ErrClosedPipe||s.Total!=0{return}
	s.Update(3,nil,true)
	if s.Total!=3||s.Peek()!=nil{return}
	s.ResetIfFailed()
	if s.Total==3{println("ok")}
}`
	checkRecordTransfers(t, transferChain+methods, run)
}

// Every exit has to freeze the result before the caller can overwrite
// the destination. Exercise nested exits, discarded calls and methods
// composed across a package boundary.
func TestRecordAccessExits(t *testing.T) {
	const methods = `
func(s *Status) Keep(keep bool) {
 if keep{return}
 s.err=nil
}
func(s *Status) next(n int, e error) (int,error) {
 if n<0 {
  if s.err!=nil {
   prior:=s.err
   s.err=nil
   return s.Total,prior
  }
  s.Total++
 }
 if n==0{return s.Total,s.err}
 s.Total+=n
 s.err=e
 return n,e
}
func(s *Status) Next(n int, e error) (int,error) {
 return s.next(n,e)
}
func(s *Status) Pick(ok bool) error {
 if ok{return s.err}else{return nil}
}
`
	const body = `
 s.Next(7,io.EOF)
 s.Keep(true)
 if s.Pick(true)!=io.EOF||s.Pick(false)!=nil{return}
 a,x:=s.Next(-1,io.ErrClosedPipe)
 if a!=7||x!=io.EOF||s.Total!=7||s.Peek()!=nil{return}
 b,y:=s.Next(-1,io.ErrClosedPipe)
 if b!= -1||y!=io.ErrClosedPipe||s.Total!=7{return}
 c,z:=s.Next(0,nil)
 if c!=7||z!=io.ErrClosedPipe||s.Peek()!=io.ErrClosedPipe{return}
 s.Keep(false)
 if s.Peek()==nil{println("ok")}
}`
	checkRecordTransfers(t, transferChain+methods, body)
}

// Conditional updates can invalidate a fact even when the other
// branch preserves it. A caller must test the error again after a join.
func TestRecordAccessBranchReject(t *testing.T) {
	for _, tc := range []struct{ name, method, call string }{
		{"stale guard", "if clear{s.err=nil}", "if s.err!=nil{s.Update(clear);println(s.err.Error())}"},
		{"early return stale guard", "if clear{return};s.err=nil", "if s.err!=nil{s.Update(clear);println(s.err.Error())}"},
		{"effectful guard", "if change(&s.Total){s.err=nil}", "s.Update(clear)"},
		{"method value", "if clear{s.err=nil}", "f:=s.Update;f(clear)"},
		{"deferred", "if clear{defer s.take()}", "s.Update(clear)"},
		{"mutated receiver", "if clear{s=nil};s.take()", "s.Update(clear)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+transferChain+`
func change(n *int) bool { *n=1; return true }
func(s *Status) Update(clear bool){`+tc.method+`}
func run(clear bool) {var s Status; s.err=io.EOF;`+tc.call+`}
func main(){run(true)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Each invocation starts with a fresh result frame. Reads from named
// outputs, input updates, and receiver writes in a tuple must observe
// the same pre-assignment state, including on the early return paths.
func TestRecordAccessNamedResults(t *testing.T) {
	const methods = `
func (s *Status) shift(delta int, next error) (n int, err error) {
 if delta==0 { return }
 n,err,s.Total,s.err=s.Total,s.err,s.Total+delta,next
 if delta<0 { return }
 delta+=n
 if err!=nil { return delta,err }
 n,s.Total = s.Total,n
 return
}
func (s *Status) Shift(delta int, next error) (n int, err error) {
 return s.shift(delta,next)
}
func (s *Status) Drain() (n int, err error) {
 n,err,s.Total,s.err=s.Total,s.err,0,nil
 return
}
func (s *Status) Swap(x int, e error) (first,second int, err error){
 first,second,err=s.Total,x,e
 first,second,err,s.err=second,first,s.err,err
 return
}
`
	const body = `
 s.Shift(7,io.EOF)
 a,x:=s.Shift(3,nil)
 if a!=3||x!=io.EOF||s.Total!=3||s.Peek()!=nil{return}
 b,y:=s.Shift(-1,io.ErrClosedPipe)
 if b!=3||y!=nil||s.Total!=2{return}
 c,z:=s.Shift(0,nil)
 if c!=0||z!=nil||s.Peek()!=io.ErrClosedPipe{return}
 d,f,w:=s.Swap(11,io.ErrUnexpectedEOF)
 if d!=11||f!=2||w!=io.ErrClosedPipe{return}
 i,e:=s.Drain()
 if i!=2||e!=io.ErrUnexpectedEOF||s.Total!=0||s.Peek()!=nil{return}
 j,q:=s.Drain()
 if j==0&&q==nil{println("ok")}
}`
	checkRecordTransfers(t, transferChain+methods, body)
}

func TestRecordNamedResultReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"escaping result", "err=s.err; saved=&err; return"},
		{"deferred result", "defer func(){err=s.err}();return"},
		{"stale receiver", "err=s.err;s.err=nil;return"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := "package main\nimport \"io\"\n" + transferChain
			if tc.name == "escaping result" {
				source += "var saved *error\n"
			}
			source += "func(s *Status) Clear()(err error){" + tc.body + "}\n"
			source += "func main(){var s Status;s.put(1,io.EOF);if s.err!=nil{s.Clear();println(s.err.Error())}}"
			write(t, dir, "main.go", source)
			rejectProfiles(t, dir)
		})
	}
}

// Record roots remain separate from copied arguments. When two formals
// name the same object the second store observes the first, while a
// parallel assignment still evaluates all its sources before either store.
const exchangeRecords = `
type State struct{ Count int; Err error }
type Log struct{ Last error; Calls int }
func Replace(dst *State, n int, src *State, e error) error {
 old:=dst.Err
 dst.Err=src.Err
 src.Err=e
 dst.Count=n
 src.Count+=dst.Count
 return old
}
func (src *State) Send(n int,dst *State,e error) error {
 return Replace(dst,n,src,e)
}
func Rotate(a,b,c *State){
 a.Count,b.Count,c.Count=b.Count,c.Count,a.Count
 a.Err,b.Err,c.Err=b.Err,c.Err,a.Err
}
func Move(dst *State, log *Log, src *State, ok bool)(int,error){
 if !ok {return dst.Count,log.Last}
 log.Calls++
 log.Last=dst.Err
 dst.Count,dst.Err=src.Count,src.Err
 src.Count,src.Err=0,nil
 return dst.Count,log.Last
}
`

func TestRecordRoots(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"distinct", `
 var a,b State
 a.Count=3
 a.Err=io.EOF
 b.Err=io.ErrClosedPipe
 old:=a.Send(5,&b,nil)
 println(a.Count,b.Count,a.Err==nil,b.Err==io.EOF,old==io.ErrClosedPipe)`, "8 5 true true true\n"},
		{"same", `
 a:=new(State)
 a.Err=io.ErrClosedPipe
 old:=a.Send(5,a,io.EOF)
 println(a.Count,a.Err==io.EOF,old==io.ErrClosedPipe)`, "10 true true\n"},
		{"parallel", `
 var a,b State
 a.Count=1
 a.Err=io.EOF
 b.Count=2
 b.Err=io.ErrClosedPipe
 Rotate(&a,&b,&a)
 println(a.Count,b.Count,a.Err==io.EOF,b.Err==io.EOF)`, "1 1 true true\n"},
		{"different types", `
 var a State
 b:=new(State)
 var log Log
 a.Count=9
 b.Err=io.ErrClosedPipe
 a.Err=io.EOF
 n,e:=Move(b,&log,&a,false)
 println(n,e==nil,log.Calls)
 k,err:=Move(b,&log,&a,true)
 println(k,err==io.ErrClosedPipe,log.Calls,b.Err==io.EOF,a.Err==nil)`, "0 true 0\n9 true 1 true true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, imported := range []bool{false, true} {
				dir := setup(t)
				src := "package main\nimport \"io\"\n"
				if imported {
					write(t, dir, "leaf/leaf.go", "package leaf\n"+exchangeRecords)
					src += "import . \"example.org/check/leaf\"\n"
				} else {
					src += exchangeRecords
				}
				write(t, dir, "main.go", src+"func main(){"+tc.body+"}")
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}

func TestRecordRootsForwarded(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+exchangeRecords)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/leaf"
func Transfer(n int,src,dst *leaf.State,e error) error {
 return src.Send(n,dst,e)
}
func Repeat(x *leaf.State,e error) error {return Transfer(7,x,x,e)}
`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/leaf";"example.org/check/bridge")
func main(){
 var a,b leaf.State
 a.Err=io.EOF
 old:=bridge.Transfer(3,&a,&b,nil)
 if old!=nil||b.Err!=io.EOF||a.Err!=nil{return}
 if bridge.Repeat(&b,io.ErrClosedPipe)!=io.EOF{return}
 println(a.Count,b.Count,b.Err==io.ErrClosedPipe)
}`)
	checkProfiles(t, dir, "3 14 true\n")
}

func TestRecordRootsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "p:=&b;Replace(&a,1,&b,nil);p.Err=io.EOF"},
		{"stale", "a.Err=io.EOF;if a.Err!=nil{Replace(&b,1,&a,nil);println(a.Err.Error())}"},
		{"same guard", "a.Err=io.EOF;if a.Err!=nil{Replace(&a,1,&a,nil);println(a.Err.Error())}"},
		{"reassigned", "p:=new(State);if a.Count!=0{p=&b};Replace(&a,1,p,nil)"},
		{"deferred", "defer Replace(&a,1,&b,nil)"},
		{"escaping", "go Replace(&a,1,&b,nil)"},
		{"nil", "Replace(&a,1,nil,nil)"},
		{"method value", "transfer:=a.Send;transfer(1,&b,nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+exchangeRecords+"func main(){var a,b State;b.Err=io.EOF;"+tc.body+";println(b.Err==nil)}")
			rejectProfiles(t, dir)
		})
	}
}

// Compare every placement of three arguments over three distinct storage
// locations with a simultaneous assignment in the host Go compiler. Reset
// the fields for each placement so no permutation starts with equal data.
func TestRecordRootsAliases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+exchangeRecords)
	var src, want strings.Builder
	src.WriteString(`package main
import("io"; "example.org/check/leaf")
func main(){
 var a, c leaf.State
 b:=new(leaf.State)
`)
	roots := [...]string{"&a", "b", "&c"}
	for i, x := range roots {
		for j, y := range roots {
			for k, z := range roots {
				src.WriteString(`
 a.Count,b.Count,c.Count=1,2,3
 a.Err,b.Err,c.Err=io.EOF,io.ErrClosedPipe,nil
`)
				fmt.Fprintf(&src, "leaf.Rotate(%s,%s,%s)\n", x, y, z)
				state := [...]int{1, 2, 3}
				state[i], state[j], state[k] = state[j], state[k], state[i]
				for l, v := range state {
					name := strings.TrimPrefix(roots[l], "&")
					fmt.Fprintf(&src, "println(%s.Count,%s.Err==io.EOF,%s.Err==io.ErrClosedPipe,%s.Err==nil)\n", name, name, name, name)
					fmt.Fprintln(&want, v, v == 1, v == 2, v == 3)
				}
			}
		}
	}
	src.WriteString("}")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, want.String())
}

func TestRecordAccessNamedWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type source struct{
 A,B []byte
 Count int
 Err error
}
func (b *source) Take(n int) (line []byte, err error) {
 for i:=0;i<5;i++ {
  if i<n{continue}
  b.Count=i
  if i==1{line=b.A[1:3];break}
  if i==2{line=b.B[:2];break}
  err=b.Err
  break
 }
 return
}
func read(n int){
 b:=source{A:make([]byte,17), B:make([]byte,33),Err:io.EOF}
 p,e:=b.Take(n)
 q:=p
 for len(q)>0 {q[0]++; q=q[1:]}
 println(b.Count,len(p),cap(p),p==nil,e==io.EOF,b.A[1],b.B[0])
}
func main(){read(0);read(1);read(2);read(8)}
`)
	checkProfiles(t, dir, "0 0 0 true true 0 0\n1 2 16 false false 1 0\n2 2 33 false false 0 1\n0 0 0 true false 0 0\n")
}

func TestRecordAccessLoopExit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type counter struct {N int; Err error}
func (b *counter) Visit(n int)(int,error){
 for i:=0;i<5;i++{
  if i<n {continue}
  for j:=0;j<4;j++{
   if j<2 {continue}
   if j==n{return b.N,b.Err}
   if j==3{break}
   b.N++
  }
  if i==3 {break}
 }
 return b.N,nil
}
func run(n int){var b counter;b.Err=io.EOF;x,e:=b.Visit(n);println(x,e==io.EOF,b.N)}
func main(){run(0);run(2);run(3);run(4);run(5)}
`)
	checkProfiles(t, dir, "4 false 4\n0 true 0\n1 true 1\n1 false 1\n0 false 0\n")
}

func TestRecordErrorArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type state struct { n int; err error }
func (s *state) take() error {
 s.n++
 e:=s.err
 s.err=nil
 return e
}
func observe(a,b,c bool) { println(a,b,c) }
func run(skip bool) {
 s:=state{err:io.EOF}
 observe(skip || s.take()==nil, s.take()==io.EOF, s.take()==nil)
 println(s.n)
 s.err=io.EOF
 a,b:=s.take()==nil,s.take()==nil
 println(a,b,s.n)
}
func main(){ run(true); run(false) }
`)
	checkProfiles(t, dir, "true true true\n2\nfalse true 4\nfalse false true\n3\nfalse true 5\n")
}
