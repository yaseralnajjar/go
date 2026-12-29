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
		{"local", `n:=42;p:=&n;wg.Go(func(){count.Add(int64(*p))});wg.Wait();n++`},
		{"local field", `type pair struct{X,Y int};var a [2]pair;a[1].X=40;a[1].Y=2;p:=&a[1];wg.Go(func(){count.Add(int64(p.X+p.Y))});wg.Wait();a[1].X++`},
		{"local element", `a:=[2]int{4,7};i:=1;p:=&a[i];for range 6{wg.Go(func(){count.Add(int64(*p))})};wg.Wait();a[1]++`},
		{"array", `p:=new([2]int);p[0]=40;p[1]=2;wg.Go(func(){count.Add(int64(p[0]+p[1]))});wg.Wait();p[1]++`},
		{"nested", `type pair struct{Tag byte;X int};type row struct{A,B pair};p:=new(row);p.A.X=40;p.B.X=2;wg.Go(func(){count.Add(int64(p.A.X+p.B.X))});wg.Wait()`},
		{"array of structs", `type slot struct{Tag byte;X int};type row struct{V [2]slot};p:=new(row);p.V[0].X=20;p.V[1].X=2;wg.Go(func(){count.Add(int64(p.V[0].X+p.V[1].X+p.V[0].X))});wg.Wait()`},
		{"nested arrays", `p:=new([3][4]int);p[2][1]=42;wg.Go(func(){count.Add(int64((*p)[2][1]))});wg.Wait()`},
		{"batch array", `type row struct{V [2]int};p:=new(row);p.V[1]=1;for i:=range 129{wg.Go(func(){if i<42{count.Add(int64(p.V[1]))}})};wg.Wait();p.V[1]++`},
		{"large array", `type row struct{V [1024]int};p:=new(row);p.V[1023]=42;wg.Go(func(){count.Add(int64(p.V[1023]))});wg.Wait()`},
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
		{"local mutation", `n:=42;p:=&n;wg.Go(func(){*p++});wg.Wait()`},
		{"local parent", `n:=42;p:=&n;wg.Go(func(){count.Add(int64(*p))});n++;wg.Wait()`},
		{"local sibling", `n:=42;p:=&n;wg.Go(func(){n++});wg.Go(func(){count.Add(int64(*p))});wg.Wait()`},
		{"local rebind", `n,m:=42,43;p:=&n;p=&m;wg.Go(func(){count.Add(int64(*p))});wg.Wait()`},
		{"local bad index", `a:=[2]int{4,7};i:=1;i++;p:=&a[i];wg.Go(func(){count.Add(int64(*p))});wg.Wait()`},
		{"array write", `p:=new([2]int);wg.Go(func(){p[1]++});wg.Wait()`},
		{"array address", `p:=new([2]int);wg.Go(func(){q:=&p[1];*q++});wg.Wait()`},
		{"variable", `p:=new([2]int);i:=1;wg.Go(func(){count.Add(int64(p[i]))});wg.Wait()`},
		{"array effect", `p:=new([2]int);wg.Go(func(){count.Add(int64(p[count.Add(1)]))});wg.Wait()`},
		{"nested store", `type pair struct{X int};p:=new([2]pair);wg.Go(func(){p[1].X=p[0].X});wg.Wait()`},
		{"array before wait", `p:=new([2]int);wg.Go(func(){count.Add(int64(p[0]))});p[0]++;wg.Wait()`},
		{"array moved", `p:=new([2]int);c:=make(chan *[2]int,1);c<-p;wg.Go(func(){count.Add(int64(p[0]))});wg.Wait()`},
		{"write", `p:=new(41);wg.Go(func(){*p++});wg.Wait()`},
		{"address", `p:=new(21);wg.Go(func(){q:=&*p;*q=42});wg.Wait()`},
		{"two stores", `p:=new(1);q:=new(2);wg.Go(func(){*p,*q=*q,*p});wg.Wait()`},
		{"self assignment", `p:=new(1);wg.Go(func(){*p=*p});wg.Wait()`},
		{"literal write", `type pair struct{X,Y int};p:=&pair{40,2};wg.Go(func(){p.X++});wg.Wait()`},
		{"literal replace", `type pair struct{X,Y int};p:=&pair{40,2};wg.Go(func(){count.Add(int64(p.X+p.Y))});p=&pair{41,1};wg.Wait()`},
		{"field write", `type pair struct{X,Y int};p:=new(pair);wg.Go(func(){p.X=p.Y+1});wg.Wait()`},
		{"write before wait", `p:=new(21);wg.Go(func(){count.Add(int64(*p))});*p++;wg.Wait()`},
		{"replace before wait", `p:=new(21);wg.Go(func(){count.Add(int64(*p))});p=new(22);wg.Wait()`},
		{"alias", `p:=new(21);q:=p;wg.Go(func(){count.Add(int64(*q))});*p++;wg.Wait()`},
		{"pointer argument", `p:=new(21);wg.Add(1);go func(x int){defer wg.Done();count.Add(int64(*p+x))}(*p);*p++;wg.Wait()`},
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
