// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package context carries deadlines and cancellation signals.
package context

import (
	"errors"
	"time"
)

// Context has the same method set as in context.go. The ownership
// compiler verifies the concrete origin of a receiver before replacing
// any method call. Operations with no checked representation are rejected.
type Context interface {
	Deadline() (deadline time.Time, ok bool)
	Done() <-chan struct{}
	Err() error
	Value(key any) any
}

// Canceled is the error returned by [Context.Err] when the context is canceled
// for some reason other than its deadline passing.
var Canceled = errors.New("context canceled")

// DeadlineExceeded is the error returned by [Context.Err] when the context is canceled
// due to its deadline passing.
var DeadlineExceeded error = deadlineExceededError{}

type deadlineExceededError struct{}

func (deadlineExceededError) Error() string   { return "context deadline exceeded" }
func (deadlineExceededError) Timeout() bool   { return true }
func (deadlineExceededError) Temporary() bool { return true }

// A CancelFunc tells an operation to abandon its work. Subsequent
// calls after the first do nothing.
type CancelFunc func()

// A CancelCauseFunc cancels its context with the supplied cause.
// If the cause is nil, the context records Canceled.
type CancelCauseFunc func(cause error)

// The compiler binds each root and its derived signals to their
// enclosing ownership scope. No interface or callback can escape it.

// Background returns an empty context that is never canceled.
//
//go:noescape
func Background() Context

// TODO returns an empty context for use until a parent is available.
//
//go:noescape
func TODO() Context

// WithCancel returns a child and a function that closes its Done channel.
func WithCancel(parent Context) (Context, CancelFunc)

// WithTimeout cancels the child when the timeout expires or the caller
// invokes the returned CancelFunc, whichever happens first.
func WithTimeout(parent Context, timeout time.Duration) (Context, CancelFunc)

// WithDeadline returns a child whose deadline is the earlier of d and
// the parent deadline. Cancel releases the associated timer.
func WithDeadline(parent Context, d time.Time) (Context, CancelFunc)

// WithValue returns a child of parent with the associated key and value.
func WithValue(parent Context, key, val any) Context

// WithCancelCause is like WithCancel but lets the caller supply a cause.
func WithCancelCause(parent Context) (Context, CancelCauseFunc)

// Cause returns the first cancellation cause of c or its parents.
// It returns nil while c is active.
func Cause(c Context) error

// WithoutCancel preserves values from parent but removes its deadline
// and cancellation. Its Done channel is nil.
func WithoutCancel(parent Context) Context

// WithDeadlineCause is like WithDeadline but supplies a cause on expiry.
// Calling the returned CancelFunc does not set that cause.
func WithDeadlineCause(parent Context, d time.Time, cause error) (Context, CancelFunc)

// WithTimeoutCause is like WithTimeout but supplies a cause on expiry.
func WithTimeoutCause(parent Context, timeout time.Duration, cause error) (Context, CancelFunc)
