// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"cmd/internal/goobj"
	"encoding/binary"
	"internal/testenv"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOwnershipToolIdentity(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	out, err := testenv.Command(t, goTool, "env", "GOTOOLDIR").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"compile", "link"} {
		path := filepath.Join(strings.TrimSpace(string(out)), name)
		id, err := testenv.Command(t, goTool, "tool", "buildid", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		cmd := testenv.Command(t, path, "-V=ownership")
		cmd.Dir = dir
		line, err := cmd.Output()
		want := append([]byte(" buildID="), id...)
		if err != nil || len(bytes.TrimSpace(id)) == 0 || !bytes.HasSuffix(line, want) {
			t.Fatalf("%s: %v %q, want suffix %q", name, err, line, want)
		}
	}
}

func TestOwnershipBuildCache(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/data"
func main(){if data.Value()==42{println("ok")}}`)
	write(t, dir, "data/data.go", "package data\nfunc Value()int{return 42}")
	wrapper := filepath.Join(dir, "wrap")
	write(t, dir, "wrap", `#!/bin/sh
tool=$1; shift
name=${tool##*/}
case "$1" in
-V=ownership)
	echo "probe $name" >> "$OWN_LOG"
	case "$name" in compile) id=$OWN_COMPILE;; link) id=$OWN_LINK;; *) exit 91;; esac
	case "$id" in
	missing) echo "$name version go1.27.5";;
	malformed) echo "$name version go1.27.5 buildID=x//y/z";;
	*) echo "$name version go1.27.5 buildID=a/b/c/$id";;
	esac
	exit 0;;
-V=*) exec "$tool" "$@";;
esac
case "$name" in
compile)
	prev=
	for arg do
		if test "$prev" = -p; then echo "compile $arg" >> "$OWN_LOG"; break; fi
		prev=$arg
	done
	if test "$OWN_COMPILE" = strip; then
		for arg do
			shift
			if test "$arg" != -ownership; then set -- "$@" "$arg"; fi
		done
	fi;;
link) echo link >> "$OWN_LOG";;
esac
exec "$tool" "$@"
`)
	if err := os.Chmod(wrapper, 0755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "invocations")
	cache := t.TempDir()
	type result struct {
		calls, output string
		err           error
	}
	run := func(compiler, linker string, args ...string) result {
		t.Helper()
		if err := os.WriteFile(log, nil, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"build", "-buildvcs=false", "-toolexec=" + wrapper, "-o", "output"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOAMD64=v1", "GOFLAGS=", "GOWORK=off", "GOCACHE="+cache, "OWN_LOG="+log, "OWN_COMPILE="+compiler, "OWN_LINK="+linker)
		out, err := cmd.CombinedOutput()
		calls, readErr := os.ReadFile(log)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return result{"\n" + string(calls), string(out), err}
	}
	verify := func(r result, expected, absent []string) {
		t.Helper()
		if r.err != nil {
			t.Fatalf("build failed: %v\n%s", r.err, r.output)
		}
		for _, line := range expected {
			if !strings.Contains(r.calls, "\n"+line+"\n") {
				t.Fatalf("missing %q in tool invocations:%s", line, r.calls)
			}
		}
		for _, line := range absent {
			if strings.Contains(r.calls, "\n"+line+"\n") {
				t.Fatalf("unexpected %q in tool invocations:%s", line, r.calls)
			}
		}
	}
	real := []string{"compile main", "compile example.org/check/data", "link"}
	probes := []string{"probe compile", "probe link"}
	verify(run("a", "a", "."), real, probes)
	verify(run("missing", "malformed", "."), nil, slices.Concat(real, probes))
	verify(run("a", "a", "-ownership", "."), real, nil)
	verify(run("a", "a", "-ownership", "."), probes, real)
	verify(run("b", "a", "-ownership", "."), real, nil)
	verify(run("b", "b", "-ownership", "."), []string{"link"}, real[:2])
	if out, err := testenv.Command(t, filepath.Join(dir, "output")).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("cached program: %v %q", err, out)
	}

	raw := "-gcflags=example.org/check/data=--ownership=true"
	verify(run("c", "missing", raw, "./data"), []string{"probe compile", "compile example.org/check/data"}, []string{"probe link"})
	verify(run("c", "missing", raw, "./data"), []string{"probe compile"}, []string{"compile example.org/check/data", "probe link"})
	verify(run("d", "missing", raw, "./data"), []string{"compile example.org/check/data"}, []string{"probe link"})
	// A flag-shaped argument to -D is a string, including when it looks
	// like it would disable a preceding -ownership.
	const dataFlags = "-gcflags=example.org/check/data="
	on := dataFlags + "-ownership -D --ownership=false"
	verify(run("d", "missing", on, "./data"), []string{"probe compile", "compile example.org/check/data"}, nil)
	verify(run("e", "missing", on, "./data"), []string{"probe compile", "compile example.org/check/data"}, nil)
	for _, flags := range []string{"-D -ownership", "-ownership --ownership=false", "--ownership=0", "-D -N -ownership=false"} {
		verify(run("missing", "missing", dataFlags+flags, "./data"), []string{"compile example.org/check/data"}, probes)
	}
	if r := run("e", "a", on, "."); r.err == nil || !strings.Contains(r.calls, "\nprobe link\n") || !strings.Contains(r.output, "requires a checked main") {
		t.Fatalf("ordinary main importing a raw checked library: %v %s %s", r.err, r.calls, r.output)
	}
	if r := run("e", "a", "-ownership", "-gcflags=-D", "."); r.err == nil || !strings.Contains(r.output, "would prevent -ownership from checking") {
		t.Fatalf("missing -D argument consumed the driver's flag: %v %s", r.err, r.output)
	}
	for range 2 {
		r := run("strip", "a", "-ownership", "./data")
		if r.err == nil || !strings.Contains(r.output, "compiler object is missing its ownership mark") || !strings.Contains(r.calls, "\ncompile example.org/check/data\n") {
			t.Fatalf("wrapper dropped the mandatory flag: %v %s %s", r.err, r.calls, r.output)
		}
	}
	write(t, dir, "compiler.args", "-ownership\n")
	if r := run("e", "a", dataFlags+"@"+filepath.Join(dir, "compiler.args"), "./data"); r.err == nil || !strings.Contains(r.output, "invalid command-line argument @") {
		t.Fatalf("user response file: %v %s", r.err, r.output)
	}
	for _, id := range []string{"missing", "malformed"} {
		if r := run(id, "b", "-ownership", "."); r.err == nil || !strings.Contains(r.output, "go tool compile -V=ownership") {
			t.Fatalf("compiler ID %q: %v %s", id, r.err, r.output)
		}
		if r := run("b", id, "-ownership", "."); r.err == nil || !strings.Contains(r.output, "go tool link -V=ownership") {
			t.Fatalf("linker ID %q: %v %s", id, r.err, r.output)
		}
	}
}

// Exercise the read side independently of how an archive entered the cache.
func TestOwnershipCachedObjectMark(t *testing.T) {
	dir := setup(t)
	write(t, dir, "lib.go", "package data\nfunc Value() int { return 42 }\n")
	cache := t.TempDir()
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := testenv.Command(t, testenv.GoToolPath(t), args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=", "GOAMD64=v1", "GOCACHE="+cache)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	list := []string{"list", "-export", "-f", "{{.Export}}", "-gcflags=-ownership", "."}
	path, err := run(list...)
	if err != nil || !strings.HasPrefix(path, cache+string(filepath.Separator)) {
		t.Fatalf("checked archive: %v %s", err, path)
	}
	// Keep the cached file size and build ID intact so this exercises an
	// actual cache hit, rather than a miss followed by a successful rebuild.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	i := bytes.Index(data, []byte(goobj.Magic))
	if i < 0 {
		t.Fatal("missing Go object in test archive")
	}
	i += len(goobj.Magic) + len(goobj.Header{}.Fingerprint)
	flags := binary.LittleEndian.Uint32(data[i:])
	if flags&goobj.ObjFlagOwnership == 0 {
		t.Fatal("compiler did not mark the original object")
	}
	binary.LittleEndian.PutUint32(data[i:], flags&^goobj.ObjFlagOwnership)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(list...); err == nil || !strings.Contains(out, "cached package example.org/check: compiler object is missing its ownership mark") {
		t.Fatalf("unchecked archive on cache hit: %v %s", err, out)
	}
}

func TestOwnershipMixedGenericImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\nfunc Twice[T ~int](n T) T { return n+n }")
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Twice(n int) int { return leaf.Twice(n) }`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf"; "example.org/check/mid")
func main(){if leaf.Twice(5)+mid.Twice(16)==42{println("ok")}}`)
	compareOutputs(t, dir, "ok\n")
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-gcflags=example.org/check/leaf=-ownership"}, "requires a checked main"},
		{[]string{"-gcflags=example.org/check=-ownership", "-gcflags=example.org/check/leaf=-ownership"}, "requires checked import example.org/check/mid"},
	} {
		if out, err := build(t, dir, tc.flags...); err == nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v: %v %s", tc.flags, err, out)
		}
	}
}
