// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFreshPointerFactorySize(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	// Even an unreachable return must not cause the writer to publish a
	// fresh allocation certificate that its own reader would reject.
	for _, typ := range []string{"struct{}", "[1<<48 + 1]byte"} {
		write(t, dir, "leaf.go", fmt.Sprintf("package leaf\nfunc F() *%s { for {} }", typ))
		must(goTool, "tool", "compile", "-complete", "-p", "leaf", "-o", "ordinary.a", "leaf.go")
		msg, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "leaf", "-o", "checked.a", "leaf.go")
		if err == nil || !strings.Contains(msg, "invalid allocation size for a fresh pointer result") || !strings.Contains(msg, "leaf.go:2:") {
			t.Fatalf("fresh result %s: %v, %s", typ, err, msg)
		}
		if _, err := os.Stat(filepath.Join(dir, "checked.a")); !os.IsNotExist(err) {
			t.Fatalf("invalid pointer factory emitted an archive: %v", err)
		}
	}
	write(t, dir, "leaf/leaf.go", "package leaf\ntype Unit struct{}\nfunc Id(p *Unit)*Unit{return p}\nfunc Read(p *Unit)int{return 7}")
	write(t, dir, "leaf.go", "package main\nimport \"example.org/check/leaf\"\nfunc run()int{p:=new(leaf.Unit);return leaf.Read(leaf.Id(p))}\nfunc main(){if run()==7{println(\"ok\")}}")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%v: %v, %s", flags, err, out)
		}
	}
}
