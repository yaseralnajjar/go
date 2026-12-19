// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const mutateViewLib = `package leaf
func Reset(s []int)[]int{clear(s);return s}
func set(s []int){if len(s)>0{s[0]=1}}
func Through(s []int)[]int{set(s);return s}
func Tail(s []int)[]int{if len(s)>0{return s[1:]};return s}
func Project(s []int)[]int{v:=Tail(s);if len(v)>0{v[0]=3};return s}
func Keep(s []int,k int)[]int{
 i:=0
 for _,v:=range s{if v>=k{s[i]=v;i++}}
 clear(s[i:])
 return s[:i]
}
func Pair(s,t []int)[]int{clear(s);return s}
func Copy(s,t []int)[]int{copy(s,t);return s}
func Read(s,t []int)[]int{if len(t)==0{return nil};return s}
`

func TestMutableView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mutateViewLib)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Keep(s []int,k int)[]int{return leaf.Keep(s,k)}
func Reset(s []int)[]int{return leaf.Reset(s)}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"example.org/check/relay")
func wipe[T any](s []T)[]T{clear(s);return s}
func main(){
 s:=make([]int,5,7)
 for i:=range s{s[i]=i}
 a:=relay.Keep(s,3)
 if len(a)!=2||cap(a)!=7||a[0]!=3||a[1]!=4||s[2]!=0||s[4]!=0{return}
 b:=relay.Reset(s)
 c:=leaf.Through(b)
 d:=leaf.Project(c)
 e:=leaf.Read(d,d)
 if len(e)!=5||e[0]!=1||e[1]!=3{return}
 f:=wipe(e)
 if len(f)==5&&f[0]==0&&f[1]==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMutableViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", "v:=leaf.Copy(s,s);read(v)"},
		{"sameLength", "v:=leaf.Pair(s,s);read(v)"},
		{"effect", "pair(s,s)"},
		{"indirect", "relay.Pair(s,s)"},
		{"pointer", "p:=&s[0];v:=relay.Keep(s);read(v);println(*p)"},
		{"interior", "h:=s[1:];p:=&s[1];v:=leaf.Reset(h);read(v);println(*p)"},
		{"captured", "p:=&s[0];v:=leaf.Through(s);read(v);*p=7"},
		{"sibling", "v:=leaf.Read(s,s);z:=leaf.Copy(v,s);read(z)"},
		{"forward", "use(s,s)"},
		{"view", "project(s,s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", mutateViewLib)
			write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Keep(s []int)[]int{return leaf.Keep(s,2)}
func Pair(s,t []int){v:=Keep(s);if len(v)>len(t){println(1)}}
`)
			write(t, dir, "main.go", `package main
import("example.org/check/leaf";"example.org/check/relay")
func read([]int){}
func pair(s,t []int){v:=relay.Keep(s);read(v);read(t)}
func use(s,t []int){v:=leaf.Through(s);read(v);read(t)}
func project(s,t []int){v:=leaf.Project(s);read(v);read(t)}
func main(){s:=make([]int,4);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// The filter compacts its input before returning a view through a
// second package. A later growth must preserve the compacted bytes.
func TestMutableViewGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mutateViewLib)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Keep(s []int)[]int{return leaf.Keep(s,2)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func main(){
 b:=make([]int,65537)
 b[65536]=7
 v:=relay.Keep(b)
 b=append(b,9)
 b[0]=4
 if len(v)==1&&v[0]==7&&b[65537]==9{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMutableLoopView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mutateViewLib)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Keep(s []int)[]int{return leaf.Keep(s,2)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func main(){
 b:=make([]int,65537)
 b[65536]=7
 for range 2{
    v:=relay.Keep(b)
    b=append(b,9)
    b[0]++
    if len(v)>0{println(len(v),v[0])}
 }
}`)
	checkProfiles(t, dir, "1 7\n2 9\n")
}

// A view of the initial stack buffer needs no extra cleanup slot.
func TestMutableViewStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mutateViewLib)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 s:=make([]int,4)
 s[3]=7
 v:=leaf.Keep(s,2)
 s=append(s,9)
 s[0]=4
 if len(v)==1&&v[0]==7&&s[4]==9{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestFilter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func check(mask int)bool{
 a:=make([]int,12,15)
 b:=make([]int,12,15)
 ones:=0
 runs:=0
 first:=mask&1
 for i:=range a{
  x:=(mask>>i)&1
  a[i]=x
  b[i]=x
  ones+=x
  if i==0||x!=((mask>>(i-1))&1){runs++}
 }
 calls:=0
 keep:=slices.DeleteFunc(a,func(v int)bool{calls++;return v==0})
 if calls!=12||len(keep)!=ones||cap(keep)!=15{return false}
 for i,v:=range a{
  if i<ones&&v!=1||i>=ones&&v!=0{return false}
 }
 calls=0
 eq:=func(x,y int)bool{calls++;return x==y}
 compact:=slices.CompactFunc(b,eq)
 if calls!=11||len(compact)!=runs||cap(compact)!=15{return false}
 for i,v:=range b{
  if i<runs&&v!=((first+i)&1)||i>=runs&&v!=0{return false}
 }
 return true
}
func main(){
 for i:=range 4096{if !check(i){println("bad",i);return}}
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestFilterEdges(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
type numbers []int
func same(x,y int)bool{return x==y}
func drop(x int)bool{return x==0}
func main(){
 var a numbers
 b:=make(numbers,0,8)
 c:=numbers{0}
 d:=numbers{5}
 v:=slices.DeleteFunc(a,drop)
 w:=slices.CompactFunc(a,same)
 x:=slices.DeleteFunc(b,drop)
 y:=slices.CompactFunc(b,same)
 u:=slices.DeleteFunc(c,drop)
 z:=slices.CompactFunc(d,same)
 if v==nil&&w==nil&&x!=nil&&y!=nil&&cap(x)==8&&cap(y)==8&&u!=nil&&len(u)==0&&len(z)==1&&z[0]==5{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestFilterWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func step(c chan int,x int){
 a:=[]int{1,1,2,3,3,4,4,4}
 b:=slices.DeleteFunc(a,func(n int)bool{return n==x})
 v:=slices.CompactFunc(b,func(x,y int)bool{return x==y})
 c<-len(v)
}
func main(){
 c:=make(chan int,2)
 go step(c,1)
 go step(c,5)
 a:=<-c
 b:=<-c
 println(a+b)
}`)
	checkProfiles(t, dir, "7\n")
}

func TestFilterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"startsHigh", "i:=1;for _,v:=range s{if v>0{s[i]=v;i++}};return s[:i]"},
		{"skips", "i:=0;for _,v:=range s{if v>0{s[i]=v;i+=2}};return s[:i]"},
		{"other", "i:=0;for _,v:=range a{if v>0{s[i]=v;i++}};return s[:i]"},
		{"rebind", "i:=0;for _,v:=range s{if s=a;v>0{s[i]=v;i++}};return s[:i]"},
		{"cursor", "i:=0;for _,v:=range s{if i=v;v>0{s[i]=v;i++}};return s[:i]"},
		{"hidden", "i:=0;for _,v:=range s{if set(&i);v>0{s[i]=v;i++}};return s[:i]"},
		{"extra", "i:=0;for _,v:=range s{if v>0{s[i]=v;i++}else{i+=2}};return s[:i]"},
		{"after", "i:=0;for _,v:=range s{if v>0{s[i]=v;i++}};i++;return s[:i]"},
		{"reverse", "i:=0;for _,v:=range s{if v>0{i++;s[i]=v}};return s[:i]"},
		{"clear", "i:=0;for _,v:=range s{if v>0{s[i]=v;i++}};clear(s[i+1:]);return s[:i]"},
		{"negative", "i:=find(s);if i==0{return s};for j:=i+1;j<len(s);j++{if s[j]>0{s[i]=s[j];i++}};return s[:i]"},
		{"wrongSearch", "i:=find(a);if i==-1{return s};for j:=i+1;j<len(s);j++{if s[j]>0{s[i]=s[j];i++}};return s[:i]"},
		{"badKey", "i:=wrong(s);if i==-1{return s};for j:=i+1;j<len(s);j++{if s[j]>0{s[i]=s[j];i++}};return s[:i]"},
		{"wrongTail", "if len(s)<2{return s};for i:=1;i<len(s);i++{if s[i]==s[i-1]{t:=s[:i];for j:=1;j<len(t);j++{if t[j]>0{s[i]=t[j];i++}};return s[:i]}};return s"},
		{"resume", "if len(s)<2{return s};for i:=1;i<len(s);i++{if s[i]==s[i-1]{t:=s[i:];for j:=1;j<len(t);j++{if t[j]>0{s[i]=t[j];i++}};if i>0{return s[:i]}}};return s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func set(i *int){*i=10}
func find(s []int)int{for i:=range s{if s[i]==0{return i}};return -1}
func wrong(s []int)int{for i:=range s{if i>=0{return i+1}};return -1}
func bad(s,a []int)[]int{`+tc.body+`}
func main(){s:=[]int{1,1,1,1};a:=[]int{0,0,0,0,0};v:=bad(s,a);println(len(v))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A mutation through a projected header needs only its capacity
// interval. An earlier element outside that interval stays usable.
func TestMutableViewDisjoint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mutateViewLib)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 s:=[]int{1,3,5,7}
 a:=s[1:4:4]
 p:=&s[0]
 v:=leaf.Reset(a)
 *p+=2
 if len(v)==3&&v[0]==0&&s[0]==3&&s[3]==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
