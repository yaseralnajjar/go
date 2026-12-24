// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package os

import (
	"internal/oserror"
	"syscall"
)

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

// Portable file errors share their identities with io/fs. A wrapped
// system call error can match one of these through errors.Is.
var (
	ErrInvalid    = oserror.ErrInvalid
	ErrPermission = oserror.ErrPermission
	ErrExist      = oserror.ErrExist
	ErrNotExist   = oserror.ErrNotExist
	ErrClosed     = oserror.ErrClosed
)

// PathError records an error and the operation and file path that caused it.
type PathError = oserror.PathError

// ReadFile reads the named file and returns the contents.
// A successful call returns err == nil, not err == EOF.
// If there is an error, it will be of type [*PathError].
func ReadFile(name string) ([]byte, error) {
	fd, err := syscall.Open(name, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	for err == syscall.EINTR {
		fd, err = syscall.Open(name, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	}
	if err != nil {
		return nil, &PathError{Op: "open", Path: name, Err: err}
	}
	defer syscall.Close(fd)

	// Treat the size as a hint. Pipes and virtual files often report
	// zero. Bound the first allocation even for sparse or shrinking files.
	var st syscall.Stat_t
	hint := 8192
	if err := syscall.Fstat(fd, &st); err == nil && st.Size > 0 {
		hint = int(st.Size)
	}
	// Reserve room for EOF even after whole blocks. Some files in /proc
	// require a full sector of scratch space.
	const minBuf = 512
	initial := min(max(hint, 0), 8<<20) + minBuf
	data := make([]byte, initial)
	used := 0
	for {
		if len(data)-used < minBuf {
			size := min(len(data), 1<<20)
			data = append(data, make([]byte, size)...)
		}
		n, err := syscall.Read(fd, data[used:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			data = data[:used]
			return data, &PathError{Op: "read", Path: name, Err: err}
		}
		if n == 0 {
			data = data[:used]
			return data, nil
		}
		used += n
	}
}

// Getpid returns the process id of the caller.
func Getpid() int { return syscall.Getpid() }

// Getppid returns the process id of the caller's parent.
func Getppid() int { return syscall.Getppid() }

// Getuid returns the numeric user id of the caller.
//
// On Windows, it returns -1.
func Getuid() int { return syscall.Getuid() }

// Geteuid returns the numeric effective user id of the caller.
//
// On Windows, it returns -1.
func Geteuid() int { return syscall.Geteuid() }

// Getgid returns the numeric group id of the caller.
//
// On Windows, it returns -1.
func Getgid() int { return syscall.Getgid() }

// Getegid returns the numeric effective group id of the caller.
//
// On Windows, it returns -1.
func Getegid() int { return syscall.Getegid() }
