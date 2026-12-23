// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestSharedCaptures(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"repeated tree", `
	type totals struct{hits [4]int; mask int}
	p:=new(totals)
	q:=&p.hits
	var mu sync.RWMutex
	var wg sync.WaitGroup
	sum:=1
	for r:=range 12{
		for i:=range 2{
			wg.Go(func(){
				for j:=range 2{
					wg.Go(func(){
						k:=2*i+j
						mu.Lock()
						q[k&3]+=r
						p.mask|=1<<uint(k)
						sum++
						mu.Unlock()
					})
				}
			})
		}
		wg.Wait()
		if p.mask!=15 || sum!=5+5*r || q[2]!=r*(r+1)/2{return}
		p.mask=0
		sum++
	}
	println(p.hits[1],sum,p.mask)`, "66 61 0\n"},
		{"successive scopes", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	x:=1
	wg.Go(func(){mu.Lock();x++;mu.Unlock()})
	wg.Wait()
	for r:=range 9{
		wg.Go(func(){mu.Lock();x<<=uint(1);mu.Unlock()})
		wg.Wait()
		if r==1{continue}
		if r==3{break}
		x++
	}
	wg.Go(func(){mu.Lock();x/=2;mu.Unlock()})
	wg.Wait()
	println(x)`, "21\n"},
		{"dynamic repeated tree", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	var count atomic.Int64
	roots:=int(count.Load())+2
	if roots<0||roots>8{return}
	x:=2
	for r:=range 5{
		for i:=range roots{
			wg.Go(func(){for j:=range 3{wg.Go(func(){mu.Lock();x+=i+j+r;mu.Unlock()})}})
		}
		wg.Wait()
		if x!=2+(r+1)*(9+3*r){return}
	}
	println(x)`, "107\n"},
		{"dynamic repeated workers", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	var count atomic.Int64
	count.Store(3)
	n:=int(count.Load())
	if n<0||n>8{return}
	x:=3
	for r:=range 8{
		for i:=range n{wg.Go(func(){mu.Lock();x+=i+r;mu.Unlock()})}
		wg.Wait()
		x--
	}
	println(x)`, "103\n"},
		{"empty generations", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	var count atomic.Int64
	n:=int(count.Load())
	if n<0||n>8{return}
	x:=5
	for range n{wg.Go(func(){mu.Lock();x++;mu.Unlock()});wg.Wait();x*=3}
	for range 4{
		for range n{wg.Go(func(){mu.Lock();x++;mu.Unlock()})}
		wg.Wait()
		x*=2
	}
	println(x)`, "80\n"},
		{"tree reductions", `
 var mu sync.Mutex
 var wg sync.WaitGroup
 n:=1
 for i:=range 3{
  wg.Go(func(){
   wg.Go(func(){mu.Lock();n++;mu.Unlock()})
   for j:=range 4{wg.Go(func(){mu.Lock();n+=2*i+j;mu.Unlock()})}
  })
 }
 wg.Wait()
 println(n)`, "46\n"},
		{"tree projections", `
 type record struct{counts [4]int;total int}
 p:=new(record)
 q:=&p.counts
 var mu sync.Mutex
 var wg sync.WaitGroup
 for i:=range 8{
  wg.Go(func(){for j:=range 4{wg.Go(func(){mu.Lock();q[j&3]+=i;p.total++;mu.Unlock()})}})
 }
 wg.Wait()
 println(p.total,q[0],p.counts[3])`, "32 28 28\n"},
		{"tree phases", `
 var mu sync.Mutex
 var wg sync.WaitGroup
 x:=4
 for range 8{wg.Go(func(){wg.Go(func(){mu.Lock();x++;mu.Unlock()})})}
 wg.Wait()
 x*=2
 wg.Go(func(){wg.Go(func(){wg.Go(func(){mu.Lock();x+=5;mu.Unlock()})})})
 wg.Wait()
 println(x)`, "29\n"},
		{"tree atomic", `
 var wg sync.WaitGroup
 var sum atomic.Int64
 for i:=range 3{wg.Go(func(){for j:=range 4{wg.Go(func(){sum.Add(int64(2*i+j))})}})}
 wg.Wait()
 println(sum.Load())`, "42\n"},
		{"signals", `
	var m sync.Mutex
	n:=5
	done:=make(chan bool)
	for range 2 {
		go func(){m.Lock();n++;m.Unlock();done<-true}()
	}
	<-done; <-done
	n*=3
	println(n)`, "21\n"},
		{"buffered", `
	var mu sync.Mutex
	var n int
	done:=make(chan int, 32)
	for i:=0;i<32;i++ {
		go func(){mu.Lock();n+=i;mu.Unlock();done<-i}()
	}
	for range 32 { <-done }
	println(n)`, "496\n"},
		{"reductions", `
	var mu sync.RWMutex
	var wg sync.WaitGroup
	n:=1
	sum:=4
	for i:=range 16 {
		wg.Go(func(){
			mu.Lock()
			n++
			sum+=i
			mu.Unlock()
		})
	}
	wg.Wait()
	println(n,sum)`, "17 124\n"},
		{"record", `
	type Stats struct { count int; sum int }
	var mu sync.Mutex
	var wg sync.WaitGroup
	var x Stats
	x.sum=9
	for i:=range 8 {
		wg.Go(func(){mu.Lock();x.count++;x.sum+=i;mu.Unlock()})
	}
	wg.Wait()
	println(x.count,x.sum)`, "8 37\n"},
		{"phases", `
	var m sync.Mutex
	var wg sync.WaitGroup
	n:=3
	for range 4 {wg.Go(func(){m.Lock();n++;m.Unlock()})}
	wg.Wait()
	n*=2
	for range 5 {wg.Go(func(){m.Lock();n+=3;m.Unlock()})}
	wg.Wait()
	println(n)`, "29\n"},
		{"branches", `
	var m sync.Mutex
	c:=make(chan int,16)
	n:=1
	for i:=range 16 {go func(){
		if i<8 {m.Lock();n++;m.Unlock();c<-1;return}
		m.Lock();n+=2;m.Unlock();c<-2
	}()}
	for range 16 {<-c}
	println(n)`, "25\n"},
		{"sites", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	x:=0
	wg.Add(1)
	go func(){defer wg.Done(); mu.Lock(); x+=2; mu.Unlock()}()
	wg.Go(func(){mu.Lock(); defer mu.Unlock(); x+=3})
	wg.Wait()
	println(x)`, "5\n"},
		{"mixed", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	n:=1
	c:=make(chan int)
	wg.Go(func(){mu.Lock();n++;mu.Unlock()})
	go func(){mu.Lock();n+=2;mu.Unlock();c<-1}()
	<-c
	wg.Wait()
	println(n)`, "4\n"},
		{"shared record", `
	type Pair struct { x, y int; a [2]int }
	var mu sync.Mutex
	var wg sync.WaitGroup
	p:=&Pair{x:1}
	q:=p
	r:=q
	for i:=range 6 {
		wg.Go(func(){mu.Lock();r.x+=i;q.y++;p.a[1]++;mu.Unlock()})
	}
	wg.Wait()
	println(q.x,p.y,r.a[1])`, "16 6 6\n"},
		{"dependent initializers", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	p:=new(int)
	*p=4
	q:=new(*p)
	wg.Go(func(){mu.Lock();*p++;*q+=*p;mu.Unlock()})
	wg.Wait()
	println(*p,*q)`, "5 9\n"},
		{"shared subobjects", `
	type Row struct{a,b int}
	type Box struct{rows [2]Row}
	var mu sync.Mutex
	var wg sync.WaitGroup
	p:=new(Box)
	rows:=&p.rows
	r:=&rows[1]
	a:=&r.a
	*a=1
	done:=make(chan int)
	go func(){mu.Lock();*a++;mu.Unlock();done<-1}()
	go func(){mu.Lock();r.b++;mu.Unlock();done<-1}()
	<-done
	<-done
	wg.Go(func(){mu.Lock();p.rows[1].a+=r.b;mu.Unlock()})
	wg.Wait()
	println(*a,r.b)`, "3 1\n"},
		{"indexed capture", `
	var mu sync.Mutex
	var wg sync.WaitGroup
	var grid [2][4]int
	for i:=range 16 {
		wg.Go(func(){mu.Lock();grid[(i/4)&1][i&3]++;mu.Unlock()})
	}
	wg.Wait()
	println(grid[0][2],grid[1][3])`, "2 2\n"},
		{"indexed owners", `
	type pair struct{x,y int}
	var mu sync.Mutex
	var wg sync.WaitGroup
	p:=new([4]pair)
	q:=p
	for i:=range 16 {
		wg.Go(func(){mu.Lock();q[i&3].x+=i;p[i&3].y++;mu.Unlock()})
	}
	wg.Wait()
	println(p[0].x,q[1].x,p[2].y,q[3].y)`, "24 28 4 4\n"},
		{"indexed copies", `
	type pair struct{x,y int}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var p [4]pair
	v:=pair{x:1,y:2}
	for i:=range 16 {
		wg.Go(func(){mu.Lock();p[i&3]=v;mu.Unlock()})
	}
	wg.Wait()
	println(p[1].x,p[2].y)`, "1 2\n"},
		{"guarded subscript", `
	type bucket struct{a [3]int; used int}
	p:=new(bucket)
	q:=&p.a
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func(){mu.Lock();q[uint(p.used)%3]++;p.used++;mu.Unlock()})
	}
	wg.Wait()
	println(p.used,q[0],q[1],q[2])`, "16 6 5 5\n"},
		{"typed atomic", `
	var wg sync.WaitGroup
	var sum atomic.Int64
	sum.Store(3)
	for i:=range 16 { wg.Go(func(){ sum.Add(int64(i)) }) }
	wg.Wait()
	println(sum.Load())`, "123\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := "package main\nimport \"sync\"\n"
			if strings.Contains(tc.body, "atomic.") {
				src += "import \"sync/atomic\"\n"
			}
			write(t, dir, "main.go", src+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestSharedCaptureReject(t *testing.T) {
	const start = `package main
import "sync"
func main(){
	var mu sync.Mutex
	n:=7
	done:=make(chan bool,4)
`
	const launch = `go func(){mu.Lock();n++;mu.Unlock();done<-true}();`
	for _, tc := range []struct{ name, body string }{
		{"missing drain", launch + "println(n)"},
		{"short drain", "for range 2{" + launch + "};<-done;println(n)"},
		{"extra signal", launch + "done<-false;<-done;println(n)"},
		{"second sender", launch + "go func(){done<-false}();<-done;println(n)"},
		{"competing receiver", launch + "go func(){<-done}();<-done;println(n)"},
		{"aliased completion", launch + "other:=done;other<-false;<-done;println(n)"},
		{"closed", launch + "close(done);<-done;println(n)"},
		{"early read", launch + "println(n);<-done"},
		{"early write", launch + "n=2;<-done;println(n)"},
		{"deferred access", launch + "defer func(){println(n)}();<-done"},
		{"extra argument", launch + "println(n+1);<-done"},
		{"early signal", "go func(){done<-true;mu.Lock();n++;mu.Unlock()}();<-done;println(n)"},
		{"late branch", "for i:=range 2 {go func(){mu.Lock();n++;mu.Unlock();done<-true;if i==0{mu.Lock();n++;mu.Unlock()}}()};<-done;<-done;println(n)"},
		{"second signal", "go func(){mu.Lock();n++;mu.Unlock();done<-true;done<-false}();<-done;<-done;println(n)"},
		{"parent before wait", "var wg sync.WaitGroup;for range 4{wg.Go(func(){mu.Lock();n++;mu.Unlock()});println(n);wg.Wait()};close(done)"},
		{"skipped iteration wait", "var wg sync.WaitGroup;for i:=range 4{wg.Go(func(){mu.Lock();n++;mu.Unlock()});if i==1{continue};wg.Wait();println(n)};close(done)"},
		{"unguarded descendant", "var wg sync.WaitGroup;for range 4{wg.Go(func(){wg.Go(func(){mu.Lock();n++;mu.Unlock()});wg.Go(func(){n++})});wg.Wait();println(n)};close(done)"},
		{"different phase guards", "var wg sync.WaitGroup;var other sync.Mutex;for range 4{wg.Go(func(){mu.Lock();n++;mu.Unlock()});wg.Wait()};wg.Go(func(){other.Lock();n++;other.Unlock()});wg.Wait();close(done)"},
		{"unguarded worker", launch + "go func(){n++;done<-true}();<-done;<-done;println(n)"},
		{"aliased value", "p:=&n;" + launch + "<-done;println(*p)"},
		{"copied lock", "other:=mu;" + launch + "<-done;other.Lock();println(n);other.Unlock()"},
		{"different locks", "var other sync.Mutex;" + launch + "go func(){other.Lock();n++;other.Unlock();done<-true}();<-done;<-done;println(n)"},
		{"read lock", "var rw sync.RWMutex;" + launch + "go func(){rw.RLock();n++;rw.RUnlock();done<-true}();<-done;<-done;println(n)"},
		{"reentrant", launch + "<-done;if n==0{main()}"},
		{"skipped drain", launch + "if n==7{goto out};<-done;out:println(n)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v\n%s", err, out)
			}
		})
	}
}

func TestSharedOwnerReject(t *testing.T) {
	const start = `package main
import "sync"
type Box struct{a [2]int}
func use(p *int){println(*p)}
func main(){
	var mu sync.RWMutex
	var wg sync.WaitGroup
	p:=new(Box)
	q:=&p.a[1]
`
	const launch = "wg.Go(func(){mu.Lock();*q++;mu.Unlock()});"
	for _, tc := range []struct{ name, body string }{
		{"early read", launch + "println(p.a[1]);wg.Wait()"},
		{"early initializer", launch + "r:=new(*q);wg.Wait();println(*r)"},
		{"no join", launch + "println(*q)"},
		{"unguarded", launch + "wg.Go(func(){p.a[1]++});wg.Wait()"},
		{"read lock", launch + "wg.Go(func(){mu.RLock();p.a[1]++;mu.RUnlock()});wg.Wait()"},
		{"guard mismatch", launch + "var m sync.Mutex;wg.Go(func(){m.Lock();p.a[1]++;m.Unlock()});wg.Wait()"},
		{"pointer use", launch + "wg.Wait();use(q)"},
		{"view", "s:=p.a[:];" + launch + "wg.Wait();println(s[1])"},
		{"defer", "defer func(){println(*q)}();" + launch + "wg.Wait()"},
		{"replace root", "p=new(Box);" + launch + "wg.Wait();println(p.a[1])"},
		{"replace active alias", launch + "q=&p.a[0];wg.Wait();println(*q)"},
		{"dynamic index before join", "i:=0;i++;r:=&p.a[i];i=0;" + launch + "println(*r);wg.Wait()"},
		{"dynamic index past end", "i:=1;i++;r:=&p.a[i];i=0;" + launch + "wg.Wait();println(*r)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// A snapshot is legal only when all aliases observe a single value.
// The parent worker may merely forward that value to a child.
func TestSharedOwnerInputs(t *testing.T) {
	const start = `package main
import "sync"
type Pair struct{ Left, Right int }
func main(){
 var wg sync.WaitGroup
 p:=&Pair{Left:13,Right:29}
 q:=&p.Right
 c:=make(chan int,1)
`
	const finish = "wg.Wait();println(<-c)}"
	const read = "wg.Go(func(){c<-p.Left+*q});"
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"direct", read, true},
		{"forwarded", "wg.Go(func(){" + read + "});", true},
		{"parent store", read + "p.Left=0;", false},
		{"parent alias", read + "*q=0;", false},
		{"sibling store", read + "wg.Go(func(){*q=0});", false},
		{"child store", read + "wg.Go(func(){wg.Go(func(){p.Right=0})});", false},
		{"rebind", read + "q=&p.Left;", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+finish)
			if tc.ok {
				checkProfiles(t, dir, "42\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

func TestSharedTaskResults(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"single", `var v int; wg.Go(func(){mu.Lock(); n++; mu.Unlock(); v=41}); wg.Wait(); println(n+v)`, "42"},
		{"packed", `var a [8]int32; for i:=range 8 {wg.Go(func(){mu.Lock(); n++; mu.Unlock(); a[i]=int32(i-4)})};wg.Wait();println(n,a[0],a[7])`, "8 -4 3"},
		{"owned", `var a [8]int; for i:=range 8 {wg.Go(func(){mu.Lock(); n++; mu.Unlock(); a[i]=i+1})};wg.Wait();println(n,a[0],a[7])`, "8 1 8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){var mu sync.Mutex;var wg sync.WaitGroup;n:=0;`+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}
