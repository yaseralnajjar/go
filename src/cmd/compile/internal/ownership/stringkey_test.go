// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestStringKeyCopies(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	m:=make(map[string]int)
	b:=make([]byte,2)
	b[0]=255
	for i:=range 256{
		b[1]=byte(i)
		x:=string(b)
		y:=leaf.Same(x)
		m[y]=i
		m[x]++
	}
	if len(m)!=256{return}
	for i:=range 256{
		b[1]=byte(i)
		x:=string(b)
		if v,ok:=m[x];!ok || v!=i+1{return}
		if i&1==0 {delete(m,x)}
	}
	if len(m)!=128{return}
	for i:=range 256{
		b[1]=byte(i)
		x:=string(b)
		v,ok:=m[x]
		if i&1==0 {
			if ok||v!=0{return}
		} else if !ok||v!=i+1{return}
	}
	clear(m)
	m[""]=1
	{
		s:=leaf.Join("abc","xyz")
		if len(s)==0{return}
		p:=s[1:]
		m[p]+=9
		m["bcxyz"]*=3
		empty:=s[:0]
		m[empty]++
	}
	if len(m)==2&&m["bcxyz"]==27&&m[""]==2{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestStringKeyOwnerMap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func main(){
	m:=make(map[string]*int)
	x:="q"
	{
		s:=x+x
		m[s]=cell(5)
	}
	{
		k:=x+x
		m[k]=cell(7)
	}
	if p,ok:=m["qq"];!ok||*p!=7{return}
	a:=x+x
	delete(m,a)
	if len(m)==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
