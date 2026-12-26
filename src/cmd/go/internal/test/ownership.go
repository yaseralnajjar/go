// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package test

import (
	"flag"
	"regexp"
	"strconv"
	"strings"

	"cmd/go/internal/base"
	"cmd/go/internal/load"
)

// Evaluate test filters in the driver. The generated source records the
// selection and repetition count in the build ID without adding flag or
// regexp dependencies to the checked executable.
func ownershipTestOptions() *load.OwnershipTestOptions {
	flags := &CmdTest.Flag
	pattern := func(name string) *regexp.Regexp {
		value := flags.Lookup(name).Value.String()
		if value == "" {
			return nil
		}
		if name != "list" && strings.Contains(value, "/") {
			base.Fatalf("go: -ownership does not support subtest patterns in -%s", name)
		}
		re, err := regexp.Compile(value)
		if err != nil {
			base.Fatalf("go: invalid -%s: %v", name, err)
		}
		return re
	}
	// Like testing.M.Run, list names before applying execution filters.
	if list := pattern("list"); list != nil {
		return &load.OwnershipTestOptions{List: true, Match: list.MatchString}
	}
	run, skip := pattern("run"), pattern("skip")
	count := 1
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "count" || f.Name == "test.count" {
			count, _ = strconv.Atoi(f.Value.String())
			if count < 0 {
				base.Fatalf("go: invalid negative test count")
			}
		}
	})
	return &load.OwnershipTestOptions{
		Match: func(name string) bool {
			return (run == nil || run.MatchString(name)) && (skip == nil || !skip.MatchString(name))
		},
		Count:    count,
		FailFast: testFailFast,
		Verbose:  testV.on,
	}
}
