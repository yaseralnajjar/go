// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const windowWorkers = `
 a:=&leaf.Buffer{Data:make([]int,2,12)}
 a.Next=a
 alias:=a.Data[1:9:10]
 v:=alias[1:5:6]
 v[0]=7
 for i:=range 8 {
  wg.Go(func(){mu.Lock();bridge.Input(a)[2:6:8][i&3]+=i;mu.Unlock()})
 }
`

func TestSharedWindows(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"overlap", windowWorkers + `
 wg.Wait()
 println(alias[1],len(alias),cap(alias),v[2],len(v),cap(v))
 a.Data=make([]int,4)
 wg.Go(func(){mu.Lock();v[2]++;mu.Unlock()})
 wg.Wait()
 println(alias[3],a.Data[2])`, "11 8 9 8 4 5\n9 0\n"},
		{"range", windowWorkers + `
 wg.Wait()
 total:=0
 for i:=range 4 {total+=v[i]}
 println(total)`, "35\n"},
		{"narrow index", `
 a:=&leaf.Buffer{Data:make([]int,0,260)}
 a.Next=a
 v:=bridge.Input(a)[:259][255:]
 for i:=range 8{
  wg.Go(func(){mu.Lock();v[uint8(i&3)]+=i;mu.Unlock()})
 }
 wg.Wait()
 println(a.Data[:1][0],a.Data[:259][258],len(v),cap(v))`, "0 10 4 5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkProfiles(t, projectionProgram(t, workerMain+tc.body+"}"), tc.want)
		})
	}
}

// Each invalid subscript could point at a real element if checked
// against the backing storage instead of the corresponding view.
func TestSharedWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"before", "wg.Wait();i:=-1;println(v[i])"},
		{"after", "wg.Wait();println(v[4])"},
		{"limit", "wg.Wait();println(v[:6][0])"},
		{"root", "wg.Wait();i:=3;println(a.Data[i])"},
		{"range", "wg.Wait();for i:=range 5{println(v[i])}"},
		{"reassigned", "wg.Wait();for i:=range 4{i++;println(v[i])}"},
		{"hidden bound", "wg.Wait();i:=4;if v[0]>0{i=6};println(v[:i][0])"},
		{"early", "println(alias[3]);wg.Wait()"},
		{"guard", "var m sync.Mutex;wg.Go(func(){m.Lock();v[0]++;m.Unlock()});wg.Wait()"},
		{"address", "p:=&v[1];*p=2;wg.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejectProfiles(t, projectionProgram(t, workerMain+windowWorkers+tc.body+"}"))
		})
	}
}
