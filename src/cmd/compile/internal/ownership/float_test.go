// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestFloatValues(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type score float64
func dot[T ~float32|~float64](s []T) T{
	var v T
	for _,x:=range s{v+=x*x}
	return v
}
func fill(p *score, x score){*p=x+0.25}
func own(v score)*score{
	p:=new(score)
	fill(p,v)
	return p
}
func pair(x float32)(float32,float64){ return x/2,float64(x)*2 }
func main(){
	var values []score
	for i:=range 256{values=append(values,score(i))}
	x,y:=pair(3.5)
	p:=own(2)
	if x==1.75&&y==7&&*p==2.25&&dot(values)==5559680&&dot([]float32{0.5,1.5})==2.5 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFloatComparisons(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
//go:noinline
func zero()float64{return 0}
func main(){
	z:=zero()
	neg:=-z
	nan:=z/z
	inf:=1/z
	if 1/neg!=-inf || inf<=1e300 || nan==nan{return}
	if !slices.Equal([]float64{neg},[]float64{z}) || slices.Equal([]float64{nan},[]float64{nan}){return}
	if !slices.Equal([]float32{float32(neg)},[]float32{0}) || slices.Equal([]float32{float32(nan)},[]float32{float32(nan)}){return}
	if 1/min(z,neg)!=-inf || 1/max(neg,z)!=inf || min(nan,z)==z || max(z,nan)==z{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFloatMapValues(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type number float32
//go:noinline
func zero()float64{return 0}
func main(){
	z:=zero()
	m:=make(map[string]number)
	m["neg"]=number(-z)
	m["nan"]=number(z/z)
	m["total"]+=3.25
	m["total"]-=0.75
	m["total"]*=2
	v,ok:=m["neg"]
	if !ok || 1/v>=0 || m["nan"]==m["nan"] || m["total"]!=5{return}
	n:=make(map[int]float64)
	for i:=range 512{n[i]=float64(i)+0.75}
	for i:=range 512{if n[i]!=float64(i)+0.75{return}}
	n[0]=-z
	if 1/n[0]>0 {return}
	delete(n,0)
	if 1/n[0]<0{return}
	b:=make(map[bool]float32)
	b[true]=1.25
	if b[true]==1.25&&b[false]==0 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFloatChannels(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type number float64
func producer(c chan number,x number){
	c<- -x
	c<-x/x
	c<-7.25
	close(c)
}
func main(){
	var zero number
	c:=make(chan number,1)
	go producer(c,zero)
	x:=<-c
	y,ok:=<-c
	if 1/x>=0|| !ok||y==y{return}
	sum:=number(0)
	for v:=range c {sum+=v}
	z,more:=<-c
	if sum==7.25&&!more&&1/z>0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFloatSelect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(c,d chan float32){
	select {
	case c<-2.5:
	case d<-3.25:
	}
}
func main(){
	c:=make(chan float32)
	d:=make(chan float32)
	go worker(c,d)
	select {
	case x:=<-c:if x==2.5{println("ok")}
	case y:=<-d:if y==3.25{println("ok")}
	}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFloatDispatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type op interface { Eval(float64) float64 }
type scale float32
type offset float64
func (s scale) Eval(x float64)float64{return float64(s)*x}
func (b offset) Eval(x float64)float64{return x+float64(b)}
func apply(plus bool,x float64)float64{
	var f op=scale(-0.25)
	if plus {f=offset(1.25)}
	return f.Eval(x)
}
func weight(x float64)*float64{p:=new(float64);*p=x;return p}
func main(){
	p:=weight(2.0)
	read:=func()float64{return *p}
	if apply(false,read())==-0.5&&apply(true,read())==3.25{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
