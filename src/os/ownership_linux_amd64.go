// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package os

// Args holds the command-line arguments, starting with the program name.
// In ownership builds the runtime supplies this read-only table before init.
var Args []string

// Like Args, the initial environment is an immutable table of borrowed
// strings. No mutator is available in checked programs.
var environ []string

// LookupEnv returns the value of the environment variable named by key.
// The second result distinguishes an absent key from an empty value.
func LookupEnv(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	// Match syscall.Getenv's first occurrence and first '=' rules.
	for _, entry := range environ {
		for i := range len(entry) {
			if entry[i] == '=' {
				if entry[:i] == key {
					return entry[i+1:], true
				}
				break
			}
		}
	}
	return "", false
}

// Getenv returns the environment variable named by key or the empty
// string if key is absent.
func Getenv(key string) string {
	value, _ := LookupEnv(key)
	return value
}
