// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestWaitGroupCycle(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"joined result", `
 c:=make(chan *int,4)
 var result int
 for i:=range 4{
  wg.Go(func(){p:=new(i);c<-p;result=2*i})
  wg.Wait()
  if result!=2*i{return}
 }
 close(c)
 sum:=0
 for p:=range c{sum+=*p}
 if sum==6{println("pass")}`},
		{"indexed result", `
 c:=make(chan int,260)
 var results [65]int
 for r:=range 4{
  for i:=range 65{wg.Go(func(){c<-i;results[i]=r+i})}
  wg.Wait()
  for j:=range 65{if results[j]!=r+j{return}}
 }
 close(c)
 sum:=0
 for n:=range c{sum+=n}
 if sum==4*65*32{println("pass")}`},
		{"compact result", `
 c:=make(chan int,2)
 a:=make([]int32,2)
 for i:=range 4{
  c<-i
  c<-i
  for j:=range 2{wg.Go(func(){x:=<-c;a[j]=int32(x+j)})}
  wg.Wait()
  if a[0]!=int32(i)||a[1]!=int32(i+1){return}
 }
 close(c)
 println("pass")`},
		{"durable queue", `
 c:=make(chan int,4)
 for i:=range 4{wg.Go(func(){c<-i+1});wg.Wait()}
 close(c)
 n:=0
 for x:=range c{n=10*n+x}
 if n==1234{println("pass")}`},
		{"wide rendezvous", `
 c:=make(chan int)
 for r:=range 8{
  for i:=range 129{wg.Go(func(){
   if i==128{c<-r+1}else if i==0{count.Add(int64(<-c))}
  })}
  wg.Wait()
 }
 close(c)
 if count.Load()==36{println("pass")}`},
		{"independent widths", `
 a:=make(chan int,256)
 b:=make(chan int,256)
 for _,n:=range [5]int{-1,65,0,128,63}{
  m:=uint8(4)
  if n>128||m>8{return}
  for i:=range n{wg.Go(func(){a<-i+1})}
  wg.Add(int(m))
  for i:=range m{go func(){defer wg.Done();b<-int(i)+1}()}
  wg.Wait()
 }
 close(a)
 close(b)
 sum:=0
 for x:=range a{sum+=x}
 for x:=range b{sum+=x}
 if sum==65*33+128*129/2+63*32+50{println("pass")}`},
		{"descendant", `
 c:=make(chan int,12)
 for r:=range 4{
  for i:=range 3{wg.Go(func(){wg.Go(func(){c<-3*r+i})})}
  wg.Wait()
 }
 close(c)
 n:=0
 for x:=range c{n+=x}
 if n==66{println("pass")}`},
		{"backedge", `
 c:=make(chan int,1)
 c<-7
 for i:=range 10{
  if i==3{continue}
  wg.Go(func(){x:=<-c;c<-x+1})
  wg.Wait()
  if i==6{break}
 }
 close(c)
 if <-c==13{println("pass")}`},
		{"select generations", `
 c:=make(chan int,1)
 for i:=range 20{
  wg.Go(func(){select{case c<-i+1:default:}})
  wg.Wait()
  if i%2==1{count.Add(int64(<-c))}
 }
 close(c)
 if count.Load()==100{println("pass")}`},
		{"empty generation", `
 c:=make(chan int)
 for range 0{wg.Go(func(){c<-1});wg.Wait()}
 close(c)
 if _,ok:=<-c;!ok{println("pass")}`},
		{"independent ranges", `
 var mu sync.Mutex
 total:=0
 for _,n:=range [5]int{-2,3,0,4,1}{
  m:=int8(4-n)
  if n>4||m>6{return}
  for i:=range n{
   wg.Go(func(){mu.Lock();total+=i;mu.Unlock()})
   wg.Go(func(){mu.Lock();total++;mu.Unlock()})
  }
  wg.Go(func(){mu.Lock();total+=10;mu.Unlock()})
  for j:=range m{wg.Go(func(){wg.Go(func(){mu.Lock();total+=int(j)+1;mu.Unlock()})})}
  wg.Wait()
 }
 if total==105{println("pass")}`},
		{"explicit reservations", `
 for _,n:=range [3]int{0,1,4}{
  m:=4-n
  if n<0||n>4||m<0||m>4{return}
  wg.Add(n)
  for range n{go func(){defer wg.Done();add()}()}
  wg.Add(m)
  for range m{go func(){defer wg.Done();add()}()}
  wg.Wait()
 }
 if count.Load()==12*42{println("pass")}`},
		{"interleaved", `
 for r:=range 64{
  for i:=range 3{
   wg.Go(func(){count.Add(int64(i+1))})
   wg.Go(func(){count.Add(int64(r))})
  }
  wg.Wait()
  if count.Load()!=int64((r+1)*6+3*r*(r+1)/2){return}
 }
 println("pass")`},
		{"interleaved variable", `
 for _,n:=range [6]int{0,7,-1,1,3,8}{
  if n>8{return}
  for i:=range n{
   wg.Go(func(){count.Add(int64(i))})
   wg.Go(func(){count.Add(int64(i+1))})
  }
  wg.Wait()
 }
 if count.Load()==123{println("pass")}`},
		{"interleaved trees", `
 for _,n:=range [4]int{2,0,1,4}{
  if n>4{return}
  for range n {
   wg.Go(func(){wg.Go(add);wg.Go(add)})
   wg.Go(add)
  }
  wg.Wait()
 }
 if count.Load()==7*3*42{println("pass")}`},
		{"skip generation", `for _,n:=range [6]int{99,2,-1,3,0,65}{
			if n>3{continue}
			for range n{wg.Go(add)}
			wg.Wait()
		};if count.Load()==5*42{println("pass")}`},
		{"stop generation", `for _,n:=range [5]int{2,3,99,1,1}{
			if n>3{break}
			for range n{wg.Go(add)}
			wg.Wait()
		};if count.Load()==5*42{println("pass")}`},
		{"tree conditional", `for r:=range 4{wg.Go(func(){if r>0{wg.Go(add)}});wg.Wait()};if count.Load()==126{println("pass")}`},
		{"variable descendants", `var mu sync.Mutex; total:=0; expected:=0
		for r:=range 32 {
			n:=r%5
			if n>4{return}
			for i:=range n {
				wg.Go(func(){
					for j:=range 4{
						if (i+j+r)%2==0{
							wg.Go(func(){
								if i!=j{wg.Go(func(){mu.Lock();total+=i+j+r;mu.Unlock()})}
							})
						}
					}
				})
			}
			wg.Wait()
			for i:=range n{for j:=range 4{if (i+j+r)%2==0&&i!=j{expected+=i+j+r}}}
			if expected!=total{return}
		}
		println("pass")`},
		{"guarded tree", `for _,n:=range [5]int{0,3,2,0,1}{
			if n<0||n>3{return}
			for i:=range n{wg.Go(func(){for j:=range 2{wg.Go(func(){count.Add(int64(i+j+1))})}})}
			wg.Wait()
		};if count.Load()==26{println("pass")}`},
		{"parent captures", `for r:=range 8{
			if r%2==0{continue}
			next:=r*2
			var jobs sync.WaitGroup
			for range 3{jobs.Go(func(){count.Add(int64(next))})}
			jobs.Wait()
			if count.Load()!=int64(6*((r+1)/2)*((r+1)/2)){return}
		};wg.Wait();println("pass")`},
		{"registered input", `for r:=range 5{
			n:=int(count.Load())+1
			if n<0||n>16{return}
			wg.Add(n)
			for range n{go func(){defer wg.Done();count.Add(1)}()}
			wg.Wait()
			if count.Load()!=1<<uint(r+1)-1{return}
		};println("pass")`},
		{"guarded batch", `for _,n:=range [4]int{129,0,65,64}{
			if n>129{return}
			for range n{wg.Go(add)}
			wg.Wait()
		};if count.Load()==258*42{println("pass")}`},
		{"read previous", `var a [4]int;for r:=range 6{
			v:=a[3]+r
			for i:=range 4{wg.Go(func(){a[i]=v+i})}
			wg.Wait()
			if a[0]!=v{return}
		};if a[3]==33{println("pass")}`},
		{"guarded publication", `var mu sync.Mutex;var a [2]int
		for r:=range 4{
			a[1]=a[0]+1
			for range 3{wg.Go(func(){mu.Lock();a[0]+=a[1];mu.Unlock()})}
			wg.Wait()
			if a[0]!=1<<(2*uint(r+1))-1{return}
		};println("pass")`},
		{"narrow roots", `n:=uint8(count.Load())+65;for range 3{for range n{wg.Go(func(){for range 4{wg.Go(add)}})};wg.Wait()};if count.Load()==3*65*4*42{println("pass")}`},
		{"named roots", `type tasks int8;n:=tasks(count.Load())+7;for r:=range 4{for i:=range n{wg.Go(func(){wg.Go(func(){count.Add(int64(i)+int64(r))})})};wg.Wait()};if count.Load()==126{println("pass")}`},
		{"tree single", `for r:=range 7{wg.Go(func(){wg.Go(func(){count.Add(int64(r))});wg.Go(add)});wg.Wait();if count.Load()!=int64((r+1)*42+r*(r+1)/2){return}};println("pass")`},
		{"tree range", `for r:=range 3{for i:=range 33{wg.Go(func(){for j:=range 3{wg.Go(func(){count.Add(int64(1000*r+100*i+j))})}})};wg.Wait();if count.Load()!=int64(99*(r+1)*(500*r+1601)){return}};println("pass")`},
		{"tree deep", `for r:=range 4{for i:=range 2{wg.Go(func(){for j:=range 4{wg.Go(func(){wg.Go(func(){count.Add(int64(r+i+j))})})}})};wg.Wait()};if count.Load()==112{println("pass")}`},
		{"batch zero", `n:=int(count.Load());if n>65{return};for range 4{for range n{wg.Go(add)};wg.Wait()};if count.Load()==0{println("pass")}`},
		{"batch single tail", `for range 4{for range 65{wg.Go(add)};wg.Wait()};if count.Load()==4*65*42{println("pass")}`},
		{"batch exact", `var a [128]int32;for r:=range 7{for i:=range a{wg.Go(func(){a[i]=int32(i+r)})};wg.Wait();for i,v:=range a{if v!=int32(i+r){return}}};println("pass")`},
		{"batch wide", `a:=make([]int,193);for r:=range 7{wg.Add(193);for i:=range a{go func(){defer wg.Done();a[i]=i+r}()};wg.Wait();for i,v:=range a{if v!=i+r{return}}};println("pass")`},
		{"batch dynamic", `count.Store(131);n:=int(count.Load());if n<0||n>256{return};for r:=range 5{wg.Add(n);for i:=range n{go func(){defer wg.Done();count.Add(int64(i+r))}()};wg.Wait();if r==2{break}};if count.Load()==131+3*131*66{println("pass")}`},
		{"batch local", `wg.Wait();for range 4{var jobs sync.WaitGroup;for range 129{jobs.Go(add)};jobs.Wait()};if count.Load()==4*129*42{println("pass")}`},
		{"after scalar", `var x int;sum:=0;for i:=range 17{wg.Go(func(){x=i+1});wg.Wait();sum+=x};if sum==153{println("pass")}`},
		{"after index", `var a [4]int;sum:=0;for r:=range 17{for i:=range 4{wg.Go(func(){a[i]=r*4+i})};wg.Wait();sum+=a[3]};if sum==595{println("pass")}`},
		{"after break", `for i:=range 20{wg.Go(add);wg.Wait();if i==5{break}};if count.Load()==252{println("pass")}`},
		{"after continue", `sum:=0;for r:=range 4{wg.Go(add);wg.Wait();if r%2==0{continue};sum+=int(count.Load())};if sum==252{println("pass")}`},
		{"after return", `for i:=range 8{wg.Go(add);wg.Wait();if i==1{if count.Load()==84{println("pass")};return}};println("bad")`},
		{"after local", `wg.Wait();for r:=range 8{var jobs sync.WaitGroup;jobs.Add(1);go func(){defer jobs.Done();add()}();jobs.Wait();if int(count.Load())!=42*(r+1){return}};println("pass")`},
		{"local", `wg.Wait();for range 32{var wg sync.WaitGroup;wg.Go(add);wg.Wait()};if count.Load()==42*32{println("pass")}`},
		{"local declaration", `wg.Wait();for round:=range 24 {var jobs sync.WaitGroup;jobs.Add(4);for i:=range 4{go func(){defer jobs.Done();count.Add(int64(round*4+i))}()};jobs.Wait()};if count.Load()==96*95/2{println("pass")}`},
		{"local literal", `wg.Wait();for range 5{jobs:=sync.WaitGroup{};jobs.Add(1);go func(){defer jobs.Done();add()}();jobs.Wait()};for range 7{var jobs sync.WaitGroup;jobs.Go(add);jobs.Wait()};if count.Load()==42*12{println("pass")}`},
		{"variable", `n:=int(count.Load())+5;if n<0||n>8{return};for round:=range 32{for i:=range n{wg.Go(func(){count.Add(int64(round*5+i))})};wg.Wait()};if count.Load()==160*159/2{println("pass")}`},
		{"variable add", `n:=int(count.Load())+3;if n<0||n>8{return};for range 32{wg.Add(n);for range n{go func(){defer wg.Done();add()}()};wg.Wait()};if count.Load()==32*3*42{println("pass")}`},
		{"variable zero", `n:=int(count.Load());if n<0||n>64{return};for range 8{wg.Add(n);for range n{go func(){defer wg.Done();add()}()};wg.Wait()};wg.Go(add);wg.Wait();if count.Load()==42{println("pass")}`},
		{"variable negative", `n:=int(count.Load())-1;if n>8{return};for range 5{for range n{wg.Go(add)};wg.Wait()};if count.Load()==0{println("pass")}`},
		{"variable output", `n:=int(count.Load())+63;if n<0||n>64{return};var a [64]int;for round:=range 16{for i:=range n{wg.Go(func(){a[i]=i+round})};wg.Wait()};for i:=range n{if a[i]!=i+15{return}};if a[63]==0{println("pass")}`},
		{"single", `for range 1024 {wg.Go(add);wg.Wait()};if count.Load()==42*1024{println("pass")}`},
		{"indices", `for round:=range 32 {for i:=range 64 {wg.Go(func(){count.Add(int64(round*64+i))})};wg.Wait()};if count.Load()==2048*2047/2{println("pass")}`},
		{"add", `for n:=range 64 {wg.Add(4);for range 4 {go func(){defer wg.Done();count.Add(int64(n))}()};wg.Wait()};if count.Load()==4*63*32{println("pass")}`},
		{"paired", `for n:=range 64 {for i:=range 8 {wg.Add(1);go func(){defer wg.Done();count.Add(int64(n*8+i))}()};wg.Wait()};if count.Load()==512*511/2{println("pass")}`},
		{"outer array", `a:=[3]int{2,8,32};for _,v:=range a{wg.Go(func(){count.Add(int64(v))});wg.Wait()};if count.Load()==42{println("pass")}`},
		{"outer slice", `a:=[]int{1,6,32};for i,v:=range a{for range 2{wg.Go(func(){count.Add(int64(v+i))})};wg.Wait()};if count.Load()==84{println("pass")}`},
		{"outer string", `s:="AΩ";for i,r:=range s{wg.Go(func(){count.Add(int64(i)+int64(r))});wg.Wait()};if count.Load()==1003{println("pass")}`},
		{"outer malformed", `s:="\xffX";for _,r:=range s{var jobs sync.WaitGroup;jobs.Go(func(){count.Add(int64(r))});jobs.Wait()};wg.Wait();if count.Load()==65533+88{println("pass")}`},
		{"nested slices", `a:=[]int{1,6,32};b:=[]int{2,4};var out [2]int;for _,v:=range a{for j,w:=range b{wg.Go(func(){out[j]=v+w})};wg.Wait()};if out[0]==34 && out[1]==36{println("pass")}`},
		{"batch transform", `a:=[]int{1,2,3};for range 5{for i,v:=range a{wg.Go(func(){a[i]=v*2})};wg.Wait()};if a[0]+a[1]+a[2]==192{println("pass")}`},
		{"one element", `var a [1]int;for r:=range 8{for i:=range 1{wg.Go(func(){a[i]=r+i})};wg.Wait()};if a[0]==7{println("pass")}`},
		{"one compact", `a:=make([]uint32,4);for r:=range 4{for i:=range 1{wg.Go(func(){a[i]=uint32(r)})};wg.Wait()};if a[0]==3 && a[1]==0{println("pass")}`},
		{"at most one", `n:=int(count.Load())+1;if n>1{return};var a [1]int;for r:=range 4{for i:=range n{wg.Go(func(){a[i]=r})};wg.Wait()};if a[0]==3{println("pass")}`},
		{"one repeated float", `var a [1]float64;for r:=range 4{for i:=range 1{wg.Go(func(){a[i]=float64(r)+0.5})};wg.Wait()};if a[0]==3.5{println("pass")}`},
		{"array", `var a [16]int;for round:=range 32 {for i:=range 16{wg.Go(func(){a[i]=round*100+i})};wg.Wait()};for i:=range 16{if a[i]!=3100+i{return}};println("pass")`},
		{"slice", `a:=make([]int32,16);for round:=range 32 {for i:=range 16{wg.Go(func(){a[i]=int32(round*100+i)})};wg.Wait()};for i:=range 16{if a[i]!=int32(3100+i){return}};println("pass")`},
		{"scalar", `var n int;for i:=range 8{wg.Go(func(){n=i});wg.Wait()};if n==7{println("pass")}`},
		{"surrounding joins", `for range 64{wg.Go(add)};wg.Wait();for range 4{for range 64{wg.Go(add)};wg.Wait()};for range 64{wg.Go(add)};wg.Wait();if count.Load()==42*64*6{println("pass")}`},
		{"variable rounds", `n:=int(count.Load())+7;for r:=range n{for i:=range 3{wg.Go(func(){count.Add(int64(i+r))})};wg.Wait()};if count.Load()==84{println("pass")}`},
		{"worker returns", `for n:=range 9{for i:=range 4{wg.Go(func(){if i==1{return};count.Add(int64(n))})};wg.Wait()};if count.Load()==108{println("pass")}`},
		{"empty", `for range 0{wg.Go(add);wg.Wait()};wg.Go(add);wg.Wait();if count.Load()==42{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWaitGroupCycleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"multiple unmatched", `for range 3{wg.Go(add);wg.Add(2);go func(){defer wg.Done();add()}();wg.Wait()}`},
		{"multiple interrupted", `for i:=range 3{wg.Go(add);if i==1{continue};wg.Go(add);wg.Wait()}`},
		{"multiple unguarded", `x:=0;for range 3{wg.Go(func(){x++});wg.Go(func(){x++});wg.Wait()};println(x)`},
		{"interleaved groups", `var g sync.WaitGroup;for range 3{for range 4{wg.Go(add);g.Go(add)};wg.Wait()};g.Wait()`},
		{"interleaved skip", `for r:=range 3{for range 4{wg.Go(add);wg.Go(add)};if r==1{continue};wg.Wait()}`},
		{"interleaved capture", `for range 3{for i:=range 4{wg.Go(func(){i++});wg.Go(func(){count.Add(int64(i))})};wg.Wait()}`},
		{"mutated range length", `for _,n:=range [3]int{1,2,3}{if n>3{return};n++;for range n{wg.Go(add)};wg.Wait()}`},
		{"captured range length", `for _,n:=range [3]int{1,2,3}{if n>3{return};for range n{wg.Go(func(){n++})};wg.Wait()}`},
		{"aliased range length", `for _,n:=range [3]int{1,2,3}{p:=&n;if n>3{return};*p=8;for range n{wg.Go(add)};wg.Wait()}`},
		{"narrowed range length", `for _,n:=range [3]int{1,258,3}{if uint8(n)>3{return};for range n{wg.Go(add)};wg.Wait()}`},
		{"unmatched registration", `for _,n:=range [3]int{1,2,3}{if n<0||n>3{return};m:=n+1;wg.Add(n);for range m{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"before launch", `for range 4{go add();wg.Go(add);wg.Wait()}`},
		{"before second group", `var other sync.WaitGroup;for range 4{other.Go(add);wg.Go(add);wg.Wait()};other.Wait()`},
		{"before alias", `var a [2]int;for range 3{p:=&a[0];for i:=range 2{wg.Go(func(){a[i]=i})};wg.Wait();_=*p}`},
		{"before reslice", `a:=make([]int,2);for range 3{a=a[:1];for i:=range 2{wg.Go(func(){a[i]=i})};wg.Wait()}`},
		{"before split registration", `for i:=range 4{wg.Add(1);if i==0{continue};go func(){defer wg.Done();add()}();wg.Wait()}`},
		{"before conditional bound", `for r:=range 4{n:=int(count.Load());if r==1{if n>4{return}};for range n{wg.Go(add)};wg.Wait()}`},
		{"before changed bound", `for range 4{n:=int(count.Load());if n>4{return};n++;for range n{wg.Go(add)};wg.Wait()}`},
		{"before stale bound", `n:=int(count.Load());for range 0{if n>4{return};for range n{wg.Go(add)};wg.Wait()};for range n{wg.Go(add)};wg.Wait()`},
		{"before unsynchronized", `var a [2]int;for r:=range 4{a[1]=r;for range 3{wg.Go(func(){a[0]+=a[1]})};wg.Wait()}`},
		{"tree overflow", `for range 4{for range 65536{wg.Go(func(){for range 65536{wg.Go(add)}})};wg.Wait()}`},
		{"tree wrong group", `var other sync.WaitGroup;for range 4{wg.Go(func(){other.Go(add)});wg.Wait()};other.Wait()`},
		{"tree mutable capture", `for r:=range 4{for range 3{wg.Go(func(){wg.Go(func(){r++})})};wg.Wait()}`},
		{"local escape", `wg.Wait();for range 4{var jobs sync.WaitGroup;ptr:=&jobs;jobs.Go(add);ptr.Wait()}`},
		{"wrong local group", `for range 4{var jobs sync.WaitGroup;jobs.Go(add);wg.Wait()}`},
		{"negative conversion", `n:=int8(count.Load())-1;if n>8{return};for range 4{wg.Add(int(n));for range n{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"narrowed registration", `n:=int16(count.Load())+257;if n<0||n>258{return};for range 4{wg.Add(int(uint8(n)));for range n{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"converted different range", `n,m:=uint8(2),uint8(3);for range 4{wg.Add(int(n));for range m{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"negative registration", `n:=int(count.Load())-1;if n>8{return};for range 4{wg.Add(n);for range n{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"changed registration", `n:=int(count.Load());if n<0||n>8{return};m:=n;if m<0||m>8{return};for range 4{wg.Add(n);for range m{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"worker count mutation", `n:=int(count.Load());if n<0||n>8{return};for range 4{for range n{wg.Go(func(){n--})};wg.Wait()}`},
		{"variable over counter", `n:=int(count.Load());if n>1<<31{return};for range 4{for range n{wg.Go(add)};wg.Wait()}`},
		{"after launch", `for range 4{wg.Go(add);wg.Wait();wg.Go(add)}`},
		{"after add", `for range 4{wg.Go(add);wg.Wait();wg.Add(1)}`},
		{"after pointer", `var a [2]int;for range 3{for i:=range 2{wg.Go(func(){a[i]=i})};wg.Wait();p:=&a[0];_=*p}`},
		{"after reslice", `a:=make([]int,2);for range 3{for i:=range 2{wg.Go(func(){a[i]=i})};wg.Wait();a=a[:1]}`},
		{"after alias", `a:=make([]int,2);for range 3{for i:=range 2{wg.Go(func(){a[i]=i})};wg.Wait();b:=a;_=b[0]}`},
		{"wrong group", `var other sync.WaitGroup;for range 4{wg.Go(add);other.Wait()};wg.Wait()`},
		{"partial wait", `for i:=range 4{wg.Go(add);if i==0{continue};wg.Wait()}`},
		{"missing wait", `for range 4{for range 32{wg.Go(add)}};wg.Wait()`},
		{"conditional", `for i:=range 4{if i==1{wg.Go(add)};wg.Wait()}`},
		{"prior launch", `wg.Go(add);for range 4{wg.Go(add);wg.Wait()}`},
		{"other live group", `var other sync.WaitGroup;other.Go(add);for range 4{wg.Go(add);wg.Wait()};other.Wait()`},
		{"unjoined", `c:=make(chan int);go func(){c<-1}();for range 4{wg.Go(add);wg.Wait()};<-c`},
		{"premature result close", `c:=make(chan int,4);var x int;close(c);for range 4{wg.Go(func(){c<-1;x=1});wg.Wait()};println(x)`},
		{"skipped result", `c:=make(chan int,4);var x int;for i:=range 4{wg.Go(func(){c<-1;if i==2{return};x=i});wg.Wait()};println(x)`},
		{"overlapping results", `c:=make(chan int,8);var x int;for range 4{for i:=range 2{wg.Go(func(){c<-i;x=i})};wg.Wait()};println(x)`},
		{"reassigned queue", `c:=make(chan int,4);for range 4{wg.Go(func(){c<-1});wg.Wait();c=make(chan int,1)}`},
		{"local queue", `for range 4{c:=make(chan int,1);wg.Go(func(){c<-1});wg.Wait();<-c}`},
		{"premature close", `c:=make(chan int,4);close(c);for range 4{wg.Go(func(){c<-1});wg.Wait()}`},
		{"repeated close", `c:=make(chan int,4);for range 4{wg.Go(func(){c<-1});wg.Wait();close(c)}`},
		{"worker close", `c:=make(chan int,4);for range 4{wg.Go(func(){close(c)});wg.Wait()}`},
		{"descendant after close", `c:=make(chan int,4);close(c);for range 4{wg.Go(func(){wg.Go(func(){c<-1})});wg.Wait()}`},
		{"unjoined after cycle", `c:=make(chan int,5);for range 4{wg.Go(func(){c<-1});wg.Wait()};go func(){c<-5}();close(c)`},
		{"owner reuse", `c:=make(chan *int,4);for range 4{wg.Go(func(){p:=new(1);c<-p;println(*p)});wg.Wait()}`},
		{"extra ticket", `for range 4{wg.Add(2);go func(){defer wg.Done();add()}();wg.Wait()}`},
		{"missing ticket", `for range 4{wg.Add(1);for range 2{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"batch pending", `wg.Go(add);for range 4{for range 65{wg.Go(add)};wg.Wait()}`},
		{"batch incomplete", `for range 4{wg.Add(128);for range 129{go func(){defer wg.Done();add()}()};wg.Wait()}`},
		{"batch alias", `var a [65]int;for range 4{for i:=range 65{wg.Go(func(){a[i]=i})};wg.Wait();p:=&a[64];_=*p}`},
		{"outer mutation", `a:=[]int{1,2};for _,v:=range a{wg.Go(func(){v++});wg.Wait()}`},
		{"outer alias", `a:=[]int{1,2};for _,v:=range a{wg.Go(func(){a[0]=v});wg.Wait()};count.Store(int64(a[0]))`},
		{"mutated index", `var a [2]int;for range 4{for i:=range 1{wg.Go(func(){i++;a[i]=1})};wg.Wait()};if a[1]==1{println("pass")}`},
		{"mutable round", `for i:=range 4{wg.Go(func(){i++});wg.Wait()}`},
		{"duplicate destination", `var a [8]int;for i:=range 4{for range 8{wg.Go(func(){a[i]=1})};wg.Wait()};count.Store(int64(a[0]))`},
		{"alias", `var a [2]int;p:=&a[0];for range 4{for i:=range 2{wg.Go(func(){a[i]=1})};wg.Wait()};count.Store(int64(*p))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

// A wait ends one publication interval. Parent code and later groups
// may observe its writes even when a backedge skips the next launch.
func TestTaskSchedule(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"reused group", `
 for r:=range 4{
  wg.Go(func(){count.Add(int64(r))})
  wg.Wait()
  if count.Load()!=int64(r*(r+1)/2+3*r){return}
  wg.Go(func(){count.Add(3)})
  wg.Wait()
 }
 if count.Load()==18{println("pass")}`},
		{"local groups", `
 c:=make(chan int,1)
 for i:=range 3{
  var a sync.WaitGroup
  a.Go(func(){c<-i})
  a.Wait()
  var b sync.WaitGroup
  b.Go(func(){count.Add(int64(<-c))})
  b.Wait()
 }
 close(c)
 wg.Wait()
 if count.Load()==3{println("pass")}`},
		{"shared graph", `
 type counter struct{value *int;next *counter}
 s:=&counter{value:new(int)}
 s.next=s
 var mu sync.Mutex
 var other sync.WaitGroup
 for i:=range 4{
  wg.Go(func(){mu.Lock();*s.next.value+=i;mu.Unlock()})
  wg.Wait()
  *s.value+=2
  other.Go(func(){mu.Lock();*s.value++;mu.Unlock()})
  other.Wait()
  if *s.next.value!=i*(i+1)/2+3*(i+1){return}
 }
 println("pass")`},
		{"shared phases", `
 var mu sync.Mutex
 var other sync.WaitGroup
 x:=0
 for r:=range 4{
  for i:=range 3{wg.Go(func(){mu.Lock();x+=r+i;mu.Unlock()})}
  wg.Wait()
  x+=7
  for range 2{other.Go(func(){mu.Lock();x++;mu.Unlock()})}
  other.Wait()
 }
 if x==66{println("pass")}`},
		{"split and explicit", `
 for i:=range 5{
  for range 129{wg.Go(func(){count.Add(int64(i))})}
  wg.Wait()
  wg.Add(3)
  for range 3{go func(){defer wg.Done();count.Add(4)}()}
  wg.Wait()
 }
 if count.Load()==1350{println("pass")}`},
		{"dominating guard", `
 for r:=range 10{
  n:=r%4
  if n<0||n>3{return}
  for i:=range n{wg.Go(func(){count.Add(int64(i+1))})}
  wg.Wait()
  if r==4{continue}
  wg.Add(n)
  for i:=range n{go func(){defer wg.Done();count.Add(int64(i))}()}
  wg.Wait()
 }
 if count.Load()==29{println("pass")}`},
		{"descendants", `
 for r:=range 4{
  wg.Go(func(){for i:=range 3{if i!=r{wg.Go(add)}}})
  wg.Wait()
  if r==1{continue}
  wg.Go(func(){wg.Go(add)})
  wg.Wait()
 }
 if count.Load()==12*42{println("pass")}`},
		{"indexed results", `
 var a,b [3]int
 for r:=range 4{
  for i:=range 3{wg.Go(func(){a[i]=r+i})}
  wg.Wait()
  for i:=range 3{wg.Go(func(){b[i]=r+i+1})}
  wg.Wait()
 }
 if a[2]==5&&b[2]==6{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestTaskScheduleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"skipped drain", `for i:=range 2{wg.Go(add);wg.Wait();wg.Go(add);if i>0{continue};wg.Wait()}`},
		{"skipped first", `for i:=range 2{wg.Go(add);if i>0{break};wg.Wait();wg.Go(add);wg.Wait()}`},
		{"missing completion", `for range 3{wg.Go(add);wg.Wait();wg.Add(2);go func(){defer wg.Done();add()}();wg.Wait()}`},
		{"interrupted", `var g sync.WaitGroup;for range 3{wg.Go(add);g.Go(add);wg.Wait();g.Wait()}`},
		{"pointer to group", `for range 2{var g sync.WaitGroup;wg.Go(add);wg.Wait();p:=&g;g.Go(add);p.Wait()}`},
		{"mutated limit", `for i:=range 4{n:=i;if n>3{return};for range n{wg.Go(add)};wg.Wait();n++;for range n{wg.Go(add)};wg.Wait()}`},
		{"late guard", `for range 2{n:=int(count.Load());for range n{wg.Go(add)};wg.Wait();if n>4{return};for range n{wg.Go(add)};wg.Wait()}`},
		{"race", `var mu sync.Mutex;x:=0;for range 2{wg.Go(func(){mu.Lock();x++;mu.Unlock()});wg.Wait();for range 2{wg.Go(func(){x++})};wg.Wait()};println(x)`},
		{"reuse after transfer", `c:=make(chan []byte,1);for range 2{wg.Go(func(){b:=make([]byte,9000);c<-b;println(len(b))});wg.Wait();wg.Go(func(){b:=<-c;println(len(b))});wg.Wait()}`},
		{"early close", `c:=make(chan int,2);for range 2{wg.Go(func(){c<-1});wg.Wait();close(c);wg.Go(func(){c<-2});wg.Wait()}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Parent work contributes no registrations, but observes the same
// published storage and must finish before the group can be drained.
func TestPhaseWork(t *testing.T) {
	const start = `package main
import "sync"
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 var sum, local int
`
	for _, tc := range []struct{ name, body, want string }{
		{"guards", `
 for r:=range 6 {
  wg.Go(func(){mu.Lock();sum++;mu.Unlock()})
  mu.Lock()
  sum+=r
  mu.Unlock()
  local+=r
  wg.Go(func(){mu.Lock();sum+=2;mu.Unlock()})
  if r&1==0 {local*=2} else {local++}
  wg.Wait()
 }
 println(sum,local)`, "33 38\n"},
		{"queue", `
 q:=make(chan *int,8)
 for r:=range 4{
  for i:=range 2{
   wg.Go(func(){mu.Lock();sum++;mu.Unlock();q<-new(r+i)})
  }
  n:=r*2
  local+=n
  wg.Wait()
  wg.Go(func(){mu.Lock();sum+=r;mu.Unlock()})
  local+=n
  wg.Wait()
 }
 close(q)
 for x:=range q{local+=*x}
 println(sum,local)`, "14 40\n"},
		{"dynamic", `
 for _,n:=range [4]int{3,0,4,1}{
  if n<0||n>4{return}
  wg.Add(n)
  local++
  for i:=range n{
   go func(){defer wg.Done();mu.Lock();sum+=i;mu.Unlock()}()
  }
  mu.Lock()
  sum+=10
  mu.Unlock()
  wg.Wait()
 }
 println(sum,local)`, "49 4\n"},
		{"descendants", `
 for r:=range 4 {
  wg.Go(func(){wg.Go(func(){mu.Lock();sum+=r;mu.Unlock()})})
  if r>1{mu.Lock();sum+=10;mu.Unlock()}
  local+=r
  wg.Wait()
 }
 println(sum,local)`, "26 6\n"},
		{"window", `
 s:=make([]int,0,8)
 v:=s[2:6:6]
 for r:=range 5{
  for i:=range 4{
   p:=&v[i]
   wg.Go(func(){mu.Lock();*p+=i;mu.Unlock()})
  }
  mu.Lock()
  s[:6][(r&3)+2]++
  mu.Unlock()
  local+=r
  wg.Wait()
  sum+=v[1]
 }
 println(sum,local,v[0],v[1],v[2],v[3])`, "19 10 2 6 11 16\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestPhaseWorkReject(t *testing.T) {
	const start = `package main
import "sync"
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 var n int
 for i:=range 4{
 wg.Go(func(){mu.Lock();n++;mu.Unlock()})
 `
	const end = `
 wg.Wait()
 }
 println(n)
}`
	for _, tc := range []struct{ name, body string }{
		{"read", "i+=n"},
		{"write", "n+=i"},
		{"branch", "if i==1{n++}"},
		{"wrong lock", "var other sync.Mutex;other.Lock();n+=i;other.Unlock()"},
		{"unbalanced", "mu.Lock();if i>0{mu.Unlock()}"},
		{"cross launch", "mu.Lock();n+=i;wg.Go(func(){});mu.Unlock()"},
		{"fault", "i+=4/i"},
		{"early return", "if i==0{return}"},
		{"skip drain", "if i==1{continue}"},
		{"break", "if i==2{break}"},
		{"hidden launch", "if i==3{wg.Go(func(){})}"},
		{"receive", "ch:=make(chan int);i+=<-ch"},
		{"extra drain", "if i==0{wg.Wait()}"},
		{"mutated read", "x:=i;wg.Go(func(){println(x)});x++"},
		{"wrong count", "a:=i&3;b:=(i+1)&3;wg.Add(a);i++;for range b{go func(){defer wg.Done()}()}"},
		{"registration escape", "k:=i&3;wg.Add(k);if k>0{continue};for range k{go func(){defer wg.Done()}()}"},
		{"change count", "k:=i&3;wg.Add(k);k++;for range k{go func(){defer wg.Done()}()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+end)
			rejectProfiles(t, dir)
		})
	}
}
