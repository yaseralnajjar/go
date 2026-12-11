// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership && race

package runtime_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"runtime"
	"testing"
)

// Reuse of a slot by another worker starts a new allocation lifetime.
// It must not conceal a race on unrelated application data.
func TestOwnershipPoolRaceLifetime(t *testing.T) {
	const key = "GO_TEST_OWNERSHIP_RACE_LIFETIME"
	if os.Getenv(key) == "" {
		cmd := testenv.Command(t, os.Args[0], "-test.run=^TestOwnershipPoolRaceLifetime$")
		cmd.Env = append(cmd.Environ(), key+"=1", "GORACE=halt_on_error=1")
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("WARNING: DATA RACE")) || !bytes.Contains(out, []byte("TestOwnershipPoolRaceLifetime.func")) {
			t.Fatalf("expected a race on the unrelated word: %v\n%s", err, out)
		}
		return
	}
	p := runtime.OwnershipAlloc(64)
	var word int
	ready, done := make(chan struct{}), make(chan struct{})
	go func() {
		close(ready)
		for {
			q := runtime.OwnershipAlloc(64)
			if q == p {
				word = 2
				runtime.OwnershipFree(q, 64)
				close(done)
				return
			}
			runtime.OwnershipFree(q, 64)
			runtime.Gosched()
		}
	}()
	<-ready
	word = 1
	runtime.OwnershipFree(p, 64)
	<-done
	t.Log(word)
}
