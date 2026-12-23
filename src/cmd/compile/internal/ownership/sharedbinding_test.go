// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const bindingStart = `package main
import "sync"
func pick() int { return 2 }
func main() {
 var wg sync.WaitGroup
 var mu sync.Mutex
 s:=make([]int,12)
 i:=pick()&3
 v:=s[i:i+6:i+8]
`

func TestSharedBindings(t *testing.T) {
	for _, tc := range []struct{ name, program, want string }{
		{"alias", `package main
import "sync"
type Box struct{ a [2]int }
func main(){
 var mu sync.RWMutex
 var wg sync.WaitGroup
 p:=new(Box)
 q:=&p.a[1]
 q=&p.a[0]
 wg.Go(func(){mu.Lock();*q++;mu.Unlock()})
 wg.Wait()
 println(*q,p.a[0],p.a[1])
}`, "1 1 0\n"},
		{"reslice", bindingStart + `
 old:=v
 wg.Go(func(){mu.Lock();v[0]++;mu.Unlock()})
 wg.Wait()
 v=v[1:5:7]
 i=0
 wg.Go(func(){mu.Lock();v[0]+=2;old[1]++;mu.Unlock()})
 wg.Wait()
 println(old[0],v[0],len(v),cap(v),len(old),s[3],i)
}`, "1 3 4 6 6 3 0\n"},
		{"phases", bindingStart + `
 p:=&v[1]
 first:=p
 for k:=range 4 {wg.Go(func(){mu.Lock();*p+=k;mu.Unlock()})}
 wg.Wait()
 p=&v[2]
 wg.Go(func(){wg.Go(func(){mu.Lock();*p+=7;mu.Unlock()})})
 wg.Wait()
 p=&v[3]
 wg.Go(func(){mu.Lock();*p+=5;mu.Unlock()})
 wg.Wait()
 println(*first,v[1],v[2],v[3])
}`, "6 6 7 5\n"},
		{"independent", bindingStart + `
 b:=make([]int,8)
 a:=v
 wg.Go(func(){mu.Lock();v[2]++;mu.Unlock()})
 wg.Wait()
 v=b[1:7]
 wg.Go(func(){mu.Lock();v[2]+=2;a[2]+=3;mu.Unlock()})
 wg.Wait()
 println(s[4],b[3],a[2],v[2])
}`, "4 2 4 2\n"},
		{"import", workerMain + `
 a:=&leaf.Buffer{Data:make([]int,0,16)}
 a.Next=a
 v:=bridge.Input(a)[2:8:10]
 old:=v
 wg.Go(func(){mu.Lock();v[2]++;mu.Unlock()})
 wg.Wait()
 v=bridge.Input(a)[4:9]
 wg.Go(func(){mu.Lock();v[0]+=6;mu.Unlock()})
 wg.Wait()
 println(old[2],len(v),cap(v))
}`, "7 5 12\n"},
		{"loop", bindingStart + `
 for range 3 {
  wg.Go(func(){mu.Lock();v[0]++;mu.Unlock()})
  wg.Wait()
 }
 v=v[2:]
 wg.Go(func(){mu.Lock();v[0]+=5;mu.Unlock()})
 wg.Wait()
 println(s[2],s[4])
}`, "3 5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkProfiles(t, projectionProgram(t, tc.program), tc.want) })
	}
}

func TestSharedBindingReject(t *testing.T) {
	const launch = "wg.Go(func(){mu.Lock();v[1]++;mu.Unlock()});"
	for _, tc := range []struct{ name, body string }{
		{"live", launch + "v=s[:5];wg.Wait()"},
		{"earlier generation", launch + "wg.Wait();" + launch + "v=v[1:];wg.Wait()"},
		{"overlap", "var other sync.WaitGroup;other.Go(func(){mu.Lock();v[2]++;mu.Unlock()});" + launch + "wg.Wait();v=v[1:];other.Wait()"},
		{"nested", "wg.Go(func(){" + launch + "});v=v[1:];wg.Wait()"},
		{"branch", "if i>0{v=v[1:]};" + launch + "wg.Wait()"},
		{"worker store", "v=s[1:];wg.Go(func(){mu.Lock();v=v[1:];mu.Unlock()});wg.Wait()"},
		{"old bounds", "v=v[:9];" + launch + "wg.Wait()"},
		{"new bounds", "v=v[:1];" + launch + "wg.Wait()"},
		{"alias", launch + "wg.Wait();old:=v;v=v[1:];" + launch + "println(old[2]);wg.Wait()"},
		{"guard", launch + "wg.Wait();v=v[1:];wg.Go(func(){v[0]++});wg.Wait()"},
		{"address", "p:=&v;v=v[1:];" + launch + "wg.Wait();println(len(*p))"},
	} {
		t.Run(tc.name, func(t *testing.T) { rejectProfiles(t, projectionProgram(t, bindingStart+tc.body+"}")) })
	}
}

// A returned value can establish a bound without making the producing
// call pure. The call must execute once per assignment, in source order.
func TestSharedBindingEffects(t *testing.T) {
	const start = `package main
import "sync"
func read(n int) int { println(n);return n }
func main() {
 var mu sync.Mutex
 var wg sync.WaitGroup
 s:=make([]int,12)
 i:=read(-1)&3
 v:=s[i:i+6]
 saved:=v
 wg.Go(func(){mu.Lock();v[0]++;mu.Unlock()})
 wg.Wait()
`
	const end = `
 v=s[i:i+6]
 i=0
 wg.Go(func(){mu.Lock();v[1]+=2;mu.Unlock()})
 wg.Wait()
 println(saved[0],v[1],s[3],i)
}`
	checkProfiles(t, projectionProgram(t, start+"i=read(6)&3"+end), "-1\n6\n3 3 3 0\n")
	for _, change := range []string{
		"i=read(6)",
		"i=read(6)&7",
		"i=(read(6)&3)-1",
		"i=read(6)&3;if read(0)>0{i=7}",
		"i=read(6)&3;v=s[i:i+4];wg.Go(func(){mu.Lock();v[0]++;mu.Unlock()})",
	} {
		rejectProfiles(t, projectionProgram(t, start+change+end))
	}
}
