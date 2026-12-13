// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestChannelPipelineCleanup(t *testing.T) {
	for _, tc := range []struct{ name, capacity, worker, main, events string }{
		{"buffer owns", "1", "p:=<-a;b<-p;done<-1", "<-done", "A 1 B -B write -1 -A"},
		{"blocked sender owns", "0", "p:=<-a;done<-1;b<-p", "<-done", "A 1 B write -1 -B -A"},
		{"receiver owns", "1", "p:=<-a;p[0]++;b<-p;done<-1", "<-done;q:=<-b;if q[0]!=8{return}", "A 1 B -B write -1 -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "batch/batch.go", batchFactory+"func Worker(a <-chan *Batch,b chan<- *Batch,done chan<- int){"+tc.worker+"}")
			write(t, dir, "main.go", "package main\nimport \"example.org/check/batch\"\nfunc main(){a:=make(chan *batch.Batch,1);b:=make(chan *batch.Batch,"+tc.capacity+");done:=make(chan int);go batch.Worker(a,b,done);p:=batch.New(7);a<-p;"+tc.main+";println(\"pass\")}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}
