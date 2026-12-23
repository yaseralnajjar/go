// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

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
