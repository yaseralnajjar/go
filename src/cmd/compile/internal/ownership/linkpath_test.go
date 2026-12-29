// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

const graphProjections = sharedGraphSource + `
func (l *Link) Follow() *Link { return l.Next }
func (l *Link) Read() *int { return l.Value }
func Target(l *Link) *int { return l.Next.Value }
type Table struct { Entries [3]Link; Buffer *[4]int }
func (t *Table) Data() *[4]int {return t.Buffer}
func (t *Table) Second() *int { return t.Entries[1].Next.Value }
func Total[T ~int](b *Box[T]) *T { return b.Total }
`

func TestLinkPaths(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"methods", `
 a:=&leaf.Link{Value:new(1)}
 b:=&leaf.Link{Value:new(7)}
 a.Next,b.Next=b,a
 for range 4{wg.Go(func(){mu.Lock();*a.Follow().Read()++;*a.Follow().Follow().Read()+=2;mu.Unlock()})}
 wg.Wait()
 if *a.Read()==9 && *b.Read()==11 {println(*a.Read(),*b.Read())}`, "9 11\n"},
		{"free function", `
 a:=&leaf.Link{Value:new(1)}
 a.Next=a
 wg.Go(func(){mu.Lock();*leaf.Target(a)++;mu.Unlock()})
 wg.Wait()
 prior:=leaf.Target(a)
 a.Value=new(8)
 wg.Go(func(){mu.Lock();*leaf.Target(a)++;mu.Unlock()})
 wg.Wait()
 println(*prior,*leaf.Target(a))`, "2 9\n"},
		{"indexed", `
 a:=&leaf.Link{Value:new(4)}
 t:=&leaf.Table{Entries:[3]leaf.Link{1:{Next:a}}}
 wg.Go(func(){mu.Lock();*t.Second()+=5;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*t.Second())`, "9 9\n"},
		{"array pointer", `
 t:=&leaf.Table{Buffer:new([4]int)}
 for i:=range 4{wg.Go(func(){mu.Lock();t.Data()[i&3]+=i;mu.Unlock()})}
 wg.Wait()
 println(t.Data()[3])`, "3\n"},
		{"generic", `
 parent:=new(2);b:=leaf.New(parent,3)
 wg.Go(func(){mu.Lock();*leaf.Total(b)+=4;mu.Unlock()})
 wg.Wait()
 println(*b.Parent,*leaf.Total(b))`, "2 7\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", graphProjections)
			head := `package main
import("sync";"example.org/check/leaf")
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
`
			write(t, dir, "main.go", head+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestLinkPathReject(t *testing.T) {
	const begin = `package main
import("sync";"example.org/check/leaf")
func update(x *int)int{*x++;return *x}
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 a:=&leaf.Link{Value:new(2)}
 b:=&leaf.Link{Value:new(1),Next:a}
 a.Next=b
 wg.Go(func(){mu.Lock();*leaf.Target(a)++;mu.Unlock()})
`
	for _, tc := range []struct{ name, body string }{
		{"replace through alias", "b.Value=new(4);wg.Wait()"},
		{"replace prefix", "a.Next=a;wg.Wait()"},
		{"early read", "println(*b.Read());wg.Wait()"},
		{"unguarded write", "wg.Go(func(){*a.Follow().Read()++});wg.Wait()"},
		{"two locks", "var other sync.Mutex;wg.Go(func(){other.Lock();*b.Read()++;other.Unlock()});wg.Wait()"},
		{"uninitialized", "wg.Wait();p:=&leaf.Link{Value:new(1)};println(*leaf.Target(p))"},
		{"competing effects", "wg.Wait();println(*b.Read(),update(b.Value))"},
		{"method value", "wg.Wait();f:=b.Read;println(*f())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", graphProjections)
			write(t, dir, "main.go", begin+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestPrivateLinkPaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", graphProjections)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 a:=&leaf.Link{Value:new(2)}
 p:=a.Read()
 *p+=3
 println(*a.Read())
}`)
	checkProfiles(t, dir, "5\n")
}

// Keep the package boundary between the allocation and the final access.
// The caller must borrow the links that the intermediate package traverses.
const projectionLeaf = graphProjections + `
func Walk(l *Link)*int { return l.Follow().Read() }
type Buffer struct { Data []int; Next *Buffer }
func (b *Buffer) Contents() []int { return b.Data }
func (b *Buffer) More() *Buffer { n:=b.Next; return n }
type List[T any] struct { Data []T }
func Values[T any](b *List[T]) []T { return b.Data }
`

const projectionBridge = `package bridge
import "example.org/check/leaf"
func Value(a *leaf.Table) *int { return leaf.Walk(a.Entries[1].Next) }
func Input(b *leaf.Buffer) []int {
 p:=b.More()
 data:=p.Contents()
 return data
}
func Checked[T ~int](b *leaf.Box[T]) *T { x:=leaf.Total(b); return x }
func Data[T any](b *leaf.List[T]) []T { return leaf.Values(b) }
`

func projectionProgram(t *testing.T, src string) string {
	t.Helper()
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", projectionLeaf)
	write(t, dir, "bridge/access.go", projectionBridge)
	write(t, dir, "main.go", src)
	return dir
}

const workerMain = `package main
import ("sync"; "example.org/check/leaf"; "example.org/check/bridge")
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
`

const projectedWorkers = `
 a:=&leaf.Buffer{Data:make([]int,4,9)}
 a.Next=a
 alias:=a.Data
 alias[2]=7
 for i:=range 8{
  wg.Go(func(){mu.Lock();bridge.Input(a)[i&3]+=i;mu.Unlock()})
 }
`

const projectedLinks = `
 a:=&leaf.Link{Value:new(2)}
 b:=&leaf.Link{Value:new(4),Next:a}
 a.Next=b
 t:=&leaf.Table{Entries:[3]leaf.Link{1:{Next:a}}}
 wg.Go(func(){mu.Lock();*bridge.Value(t)++;mu.Unlock()})
`

func TestComposedProjections(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"cycle", projectedLinks + `
 wg.Wait()
 saved:=bridge.Value(t)
 b.Value=new(6)
 println(*saved,*bridge.Value(t))`, "5 6\n"},
		{"headers", projectedWorkers + `
 wg.Wait()
 println(alias[2], len(alias), cap(bridge.Input(a)), alias[alias[0]&3])
 a.Data=make([]int,4)
 println(alias[2],a.Data[2])`, "15 4 9 4\n15 0\n"},
		{"phases", projectedWorkers + `
 wg.Wait()
 wg.Go(func(){mu.Lock();alias[2]+=3;mu.Unlock()})
 wg.Wait()
 println(bridge.Input(a)[2])`, "18\n"},
		{"generic", `
 b:=&leaf.Box[int]{Total:new(2)}
 wg.Go(func(){mu.Lock();*bridge.Checked(b)++;mu.Unlock()})
 wg.Wait()
 println(*b.Total)`, "3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkProfiles(t, projectionProgram(t, workerMain+tc.body+"}"), tc.want)
		})
	}
}

func TestComposedProjectionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"prefix", projectedLinks + "a.Next=a;wg.Wait()"},
		{"terminal", projectedLinks + "b.Value=new(4);wg.Wait()"},
		{"read", projectedWorkers + "println(alias[2]);wg.Wait()"},
		{"write", projectedWorkers + "wg.Go(func(){alias[1]++});wg.Wait()"},
		{"wrong lock", projectedWorkers + "var other sync.Mutex;wg.Go(func(){other.Lock();alias[1]++;other.Unlock()});wg.Wait()"},
		{"replace", projectedWorkers + "a.Data=make([]int,4);wg.Wait()"},
		{"no wait", projectedWorkers + "println(alias[2])"},
		{"reslice", projectedWorkers + "x:=alias[1:];x[0]=2;wg.Wait()"},
		{"address", projectedWorkers + "p:=&alias[1];*p=2;wg.Wait()"},
		{"capacity", projectedWorkers + "wg.Wait();println(alias[4])"},
		{"nested read", projectedWorkers + "println(alias[alias[0]&3]);wg.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejectProfiles(t, projectionProgram(t, workerMain+tc.body+"}"))
		})
	}
}

func TestProjectionConsumers(t *testing.T) {
	dir := projectionProgram(t, `package main
import ("example.org/check/leaf"; "example.org/check/bridge")
func ends(x []int)(int,int){if len(x)<2{return 0,0};return x[0],x[1]}
func size(x []int)int{return len(x)}
func main(){
 a:=&leaf.List[int]{Data:make([]int,2)}
 b:=&leaf.List[int]{Data:make([]int,2)}
 a.Data[0],a.Data[1]=3,7
 n:=copy(bridge.Data(b),bridge.Data(a))
 x,y:=ends(bridge.Data(b))
 p:=new(int)
 var result [2]int
 *p=size(bridge.Data(a))
 result[1]=copy(bridge.Data(a),bridge.Data(b))
 println(n,x,y,*p,result[1])
}`)
	checkProfiles(t, dir, "2 3 7 2 2\n")
}

func TestProjectionProof(t *testing.T) {
	const input = `package main
type Node struct{Next *Node; Value *int}
func step(p *Node)*Node{return p.Next}
func main(){
 a:=&Node{Next:&Node{Value:new(3)}}
 println(*get(a).Value)
}
`
	t.Run("fixed callback", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "main.go", input+"func get(p *Node)*Node{f:=step;return f(p)}")
		checkProfiles(t, dir, "3\n")
	})
	for _, tc := range []struct{ name, decl string }{
		{"recursive", "func get(p *Node)*Node{return get(step(p))}"},
		{"mutual", "func get(p *Node)*Node{return other(p)};func other(p *Node)*Node{return get(p)}"},
		{"mutation", "func get(p *Node)*Node{p.Next.Value=new(5);return step(p)}"},
		{"initializer", "func get(p *Node)*Node{x:=change(p);return step(x)};func change(p *Node)*Node{p.Next.Value=new(7);return p}"},
		{"dynamic", `func get(p *Node)*Node{
 f:=step
 if *p.Next.Value==3 { f=change }
 return f(p)
}
func change(p *Node)*Node{p.Next.Value=new(7);return p.Next}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", input+tc.decl)
			rejectProfiles(t, dir)
		})
	}
	t.Run("doubling", func(t *testing.T) {
		var source strings.Builder
		source.WriteString(input)
		// Declare callers first. The source grows linearly while the
		// number of field reads represented by get doubles per call.
		from := "get"
		for i := range 16 {
			to := fmt.Sprintf("step%d", i)
			fmt.Fprintf(&source, "func %s(p *Node)*Node{return %s(%s(p))}\n", from, to, to)
			from = to
		}
		fmt.Fprintf(&source, "func %s(p *Node)*Node{return step(p)}\n", from)
		dir := setup(t)
		write(t, dir, "main.go", source.String())
		rejectProfilesWith(t, dir, "record projection graph exceeds")
	})
}

// A call or receive on the left is ordered with the call on the right.
// The tuple form has an implicit assignment in the first result's Init.
func TestProjectionDestinationReject(t *testing.T) {
	const head = `package main
import ("example.org/check/leaf"; "example.org/check/bridge")
func index(x *int)int{*x++;return 1}
func size(b []int)int{return len(b)}
func bounds(b []int)(int,int){return len(b),cap(b)}
func main(){
 b:=&leaf.List[int]{Data:make([]int,2)}
 calls:=new(int)
 var a [2]int
`
	for _, tc := range []struct{ name, assignment string }{
		{"call", "a[index(calls)] = size(bridge.Data(b))"},
		{"tuple", "a[index(calls)],a[0] = bounds(bridge.Data(b))"},
		{"receive", "ch:=make(chan int,1); ch<-1; a[<-ch] = size(bridge.Data(b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := projectionProgram(t, head+tc.assignment+";println(a[1],*calls)}")
			rejectProfilesWith(t, dir, "bind the record projection to a local")
		})
	}
}

const tupleLeaf = projectionLeaf + `
func (a *Link) Ends()(*int,*int) {return a.Value,a.Next.Value}
func PairOf(a,b *Link)(*int,*int) {return b.Value,a.Value}
func HeadTail(b *Buffer)([]int,[]int) {
 n:=b.Next
 return b.Data,n.Data
}
type Batch[T any] struct{ Input []T; Count *int }
func Parts[T any](b *Batch[T]) ([]T, *int){return b.Input,b.Count}
type Route[T any] struct{ Active *Batch[T] }
func Current[T any](r *Route[T])([]T,*int){return r.Active.Input,r.Active.Count}
`

const tupleBridge = projectionBridge + `
func Pair(a,b *leaf.Link)(*int,*int) {return leaf.PairOf(b,a)}
func Buffers(p *leaf.Buffer)([]int,[]int){return leaf.HeadTail(p)}
func Split[T any](b *leaf.Batch[T])([]T,*int){return leaf.Parts(b)}
func Selected[T any](r *leaf.Route[T])([]T,*int){return leaf.Current(r)}
`

func projectionTupleProgram(t *testing.T, src string) string {
	t.Helper()
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", tupleLeaf)
	write(t, dir, "bridge/access.go", tupleBridge)
	write(t, dir, "main.go", src)
	return dir
}

func TestProjectionTuples(t *testing.T) {
	const private = `package main
import ("example.org/check/leaf";"example.org/check/bridge")
func main(){
`
	const links = `
 a:=&leaf.Link{Value:new(3)}
 b:=&leaf.Link{Value:new(7),Next:a}
 a.Next=b
`
	for _, tc := range []struct{ name, src, want string }{
		{"linked after declaration", private + `
 a,b:=&leaf.Link{Value:new(3)},&leaf.Link{Value:new(7)}
 a.Next=b
 b.Next=a
 p,q:=bridge.Pair(a,b)
 *p+=2
 *q+=3
 println(*b.Next.Value,*a.Next.Value)
}`, "5 10\n"},
		{"fixed target", private + links + `
 f:=bridge.Pair
 p,q:=f(a,b)
 println(*p,*q)
}`, "3 7\n"},
		{"reorder", private + links + `
 p,q:=bridge.Pair(a,b)
 *p+=5
 *q+=9
 println(*a.Value,*b.Value)
}`, "8 16\n"},
		{"repeat", private + links + `
 p,q:=bridge.Pair(a,a)
 println(*p,*q,*a.Value,*b.Value)
}`, "3 3 3 7\n"},
		{"saved", workerMain + links + `
 x,y:=bridge.Pair(a,b)
 wg.Go(func(){mu.Lock();*x+=4;*y+=1;mu.Unlock()})
 wg.Wait()
 a.Value=new(11)
 println(*x,*y,*a.Value,*b.Value)
}`, "7 8 11 8\n"},
		{"cycle", workerMain + links + `
 wg.Go(func(){p,q:=a.Ends();mu.Lock();*p+=2;*q+=3;mu.Unlock()})
 wg.Wait()
 x,y:=bridge.Pair(a,b)
 println(*x,*y)
}`, "5 10\n"},
		{"views", private + `
 b:=&leaf.Buffer{Data:make([]int,4,6)}
 a:=&leaf.Buffer{Data:make([]int,2),Next:b}
 x,y:=bridge.Buffers(a)
 y[3]=13
 x[1]=y[3]
 println(x[1],y[3],len(x),cap(y))
}`, "13 13 2 6\n"},
		{"generic", workerMain + `
 b:=&leaf.Batch[int]{Input:make([]int,4,9),Count:new(1)}
 xs,n:=bridge.Split(b)
 for i:=range 4{
  wg.Go(func(){mu.Lock();xs[i&3]+=3;*n++;mu.Unlock()})
 }
 wg.Wait()
 println(b.Input[3],*b.Count,cap(xs))
}`, "3 5 9\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkProfiles(t, projectionTupleProgram(t, tc.src), tc.want) })
	}
}

func TestProjectionTupleReject(t *testing.T) {
	const setupLinks = `
 a:=&leaf.Link{Value:new(3)}
 b:=&leaf.Link{Value:new(7),Next:a}
 a.Next=b
`
	const launch = `
 wg.Go(func(){
  x,y:=bridge.Pair(a,b)
  mu.Lock()
  *x+=1
  *y+=2
  mu.Unlock()
 })
`
	// The launch is valid on its own. Each case adds a conflicting
	// use, a missing link or a call whose inputs cannot be projected.
	checkProfiles(t, projectionTupleProgram(t, workerMain+setupLinks+launch+"wg.Wait();println(*a.Value,*b.Value)}"), "4 9\n")
	const private = `package main
import ("example.org/check/leaf";"example.org/check/bridge")
func main(){
`
	rejectProfiles(t, projectionTupleProgram(t, private+setupLinks+"p,q:=bridge.Pair(a,a);*p+=5;*q+=9;println(*a.Value,*b.Value)}"))
	for _, tc := range []struct{ name, body string }{
		{"first loan", launch + "a.Value=new(9);wg.Wait()"},
		{"second loan", launch + "b.Value=new(8);wg.Wait()"},
		{"unguarded", launch + "println(*a.Value);wg.Wait()"},
		{"early alias", "p,q:=bridge.Pair(a,a);wg.Go(func(){mu.Lock();*q++;mu.Unlock()});println(*p);wg.Wait()"},
		{"missing link", "c:=&leaf.Link{Value:new(4)};x,y:=c.Ends();println(*x,*y);" + launch + "wg.Wait()"},
		{"mutating argument", "x,y:=bridge.Pair(change(a),b);println(*x,*y);" + launch + "wg.Wait()"},
		{"dynamic target", "f:=bridge.Pair;if *a.Value>0{f=leaf.PairOf};x,y:=f(a,b);println(*x,*y);" + launch + "wg.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := workerMain + setupLinks + tc.body + "}"
			if tc.name == "mutating argument" {
				src += "\nfunc change(a *leaf.Link)*leaf.Link{*a.Value++;return a}"
			}
			rejectProfiles(t, projectionTupleProgram(t, src))
		})
	}
}

// The decision belongs to the publication, not to the later worker.
// Keep both possible headers and pointer targets borrowed until Wait.
func TestSelectedProjectionTuple(t *testing.T) {
	const before = workerMain + `
 a:=&leaf.Batch[int]{Input:make([]int,4),Count:new(1)}
 b:=&leaf.Batch[int]{Input:make([]int,4),Count:new(4)}
 r:=&leaf.Route[int]{Active:a}
 if *b.Count>2 {r.Active=b}
 wg.Go(func(){
  values,count:=bridge.Selected(r)
  cell:=&values[2]
  mu.Lock()
  *cell+=3
  *count++
  mu.Unlock()
 })
`
	for _, tc := range []struct{ name, body string }{
		{"selected", ""},
		{"old header", "a.Input=make([]int,4)"},
		{"new pointer", "b.Count=new(6)"},
		{"link", "r.Active=a"},
		{"read", "println(a.Input[2])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := projectionTupleProgram(t, before+tc.body+`
 wg.Wait()
 println(a.Input[2],*a.Count,b.Input[2],*b.Count)
}`)
			if tc.body == "" {
				checkProfiles(t, dir, "0 1 3 5\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}
