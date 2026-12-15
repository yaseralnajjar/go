// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestTaskOwnerRead(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"one", `p:=new(int);*p=42;wg.Go(func(){count.Add(int64(*p))});wg.Wait();*p++`},
		{"registered", `p:=new(21);wg.Add(1);go func(){defer wg.Done();count.Store(int64(*p+*p))}();wg.Wait()`},
		{"range", `p:=new(7);for range 6{wg.Go(func(){count.Add(int64(*p))})};wg.Wait()`},
		{"batched", `p:=new(1);for i:=range 129{wg.Go(func(){if i<42{count.Add(int64(*p))}})};wg.Wait()`},
		{"result", `p:=new(41);var n int;wg.Go(func(){n=*p+1});wg.Wait();count.Store(int64(n))`},
		{"elements", `p:=new(5);var a [6]int;for i:=range 6{wg.Go(func(){a[i]=*p+2})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"literal", `type pair struct{X,Y int};p:=&pair{40,2};wg.Go(func(){count.Add(int64(p.X+p.Y))});wg.Wait();p.Y=3`},
		{"fields", `type pair struct{X,Y int};p:=new(pair);p.X=40;p.Y=2;wg.Go(func(){count.Add(int64(p.X+p.Y))});wg.Wait();p.Y=3`},
		{"two", `p:=new(20);q:=new(22);wg.Go(func(){count.Add(int64(*p+*q))});wg.Wait()`},
		{"direct result", `p:=new(42);var n int;wg.Go(func(){n=*p});wg.Wait();count.Store(int64(n))`},
		{"negative", `p:=new(-42);wg.Go(func(){count.Store(int64(-*p))});wg.Wait()`},
		{"two fields", `type pair struct{X,Y int};p:=new(pair);p.X=40;p.Y=2;wg.Go(func(){x,y:=p.X,p.Y;count.Store(int64(x+y))});wg.Wait()`},
		{"conditional", `p:=new(21);wg.Go(func(){if *p>0{count.Add(int64(*p*2))}});wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+`;if count.Load()==42{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectTaskOwnerRead(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"write", `p:=new(41);wg.Go(func(){*p++});wg.Wait()`},
		{"address", `p:=new(21);wg.Go(func(){q:=&*p;*q=42});wg.Wait()`},
		{"two stores", `p:=new(1);q:=new(2);wg.Go(func(){*p,*q=*q,*p});wg.Wait()`},
		{"self assignment", `p:=new(1);wg.Go(func(){*p=*p});wg.Wait()`},
		{"literal write", `type pair struct{X,Y int};p:=&pair{40,2};wg.Go(func(){p.X++});wg.Wait()`},
		{"literal replace", `type pair struct{X,Y int};p:=&pair{40,2};wg.Go(func(){count.Add(int64(p.X+p.Y))});p=&pair{41,1};wg.Wait()`},
		{"field write", `type pair struct{X,Y int};p:=new(pair);wg.Go(func(){p.X=p.Y+1});wg.Wait()`},
		{"write before wait", `p:=new(21);wg.Go(func(){count.Add(int64(*p))});*p++;wg.Wait()`},
		{"replace before wait", `p:=new(21);wg.Go(func(){count.Add(int64(*p))});p=new(22);wg.Wait()`},
		{"alias", `p:=new(21);q:=p;wg.Go(func(){count.Add(int64(*q))});wg.Wait()`},
		{"pointer argument", `p:=new(21);wg.Add(1);go func(x int){defer wg.Done();count.Add(int64(*p+x))}(*p);wg.Wait()`},
		{"moved", `c:=make(chan *int,1);p:=new(21);c<-p;wg.Go(func(){count.Add(int64(*p))});wg.Wait()`},
		{"second task writes", `p:=new(21);wg.Go(func(){*p++});wg.Go(func(){count.Add(int64(*p))});wg.Wait()`},
		{"pointer in aggregate", `type box struct{X *int};p:=new(box);wg.Go(func(){count.Add(int64(*p.X))});wg.Wait()`},
		{"nested", `p:=new(21);wg.Go(func(){f:=func()int{return *p};count.Add(int64(f()))});wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
