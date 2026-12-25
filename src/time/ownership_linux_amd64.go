// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package time provides times, durations and waits for checked programs.
package time

// A Duration is elapsed time in nanoseconds.
type Duration int64

// Common durations.
const (
	Nanosecond  Duration = 1
	Microsecond          = 1000 * Nanosecond
	Millisecond          = 1000 * Microsecond
	Second               = 1000 * Millisecond
	Minute               = 60 * Second
	Hour                 = 60 * Minute
)

// Nanoseconds returns the duration as an integer nanosecond count.
func (d Duration) Nanoseconds() int64 { return int64(d) }

// Microseconds returns the duration as an integer microsecond count.
func (d Duration) Microseconds() int64 { return int64(d) / 1000 }

// Milliseconds returns the duration as an integer millisecond count.
func (d Duration) Milliseconds() int64 { return int64(d) / 1000000 }

// Keep the division order, rounding and overflow behavior in sync with time.go.
const (
	minDuration Duration = -1 << 63
	maxDuration Duration = 1<<63 - 1
)

// Seconds returns the duration as a floating point number of seconds.
func (d Duration) Seconds() float64 {
	sec := d / Second
	nsec := d % Second
	return float64(sec) + float64(nsec)/1e9
}

// Minutes returns the duration as a floating point number of minutes.
func (d Duration) Minutes() float64 {
	min := d / Minute
	nsec := d % Minute
	return float64(min) + float64(nsec)/(60*1e9)
}

// Hours returns the duration as a floating point number of hours.
func (d Duration) Hours() float64 {
	hour := d / Hour
	nsec := d % Hour
	return float64(hour) + float64(nsec)/(60*60*1e9)
}

// Truncate returns the result of rounding d toward zero to a multiple of m.
// If m <= 0, Truncate returns d unchanged.
func (d Duration) Truncate(m Duration) Duration {
	if m <= 0 {
		return d
	}
	return d - d%m
}

// lessThanHalf reports whether x+x < y but avoids overflow,
// assuming x and y are both positive (Duration is signed).
func lessThanHalf(x, y Duration) bool {
	return uint64(x)+uint64(x) < uint64(y)
}

// Round returns the result of rounding d to the nearest multiple of m.
// The rounding behavior for halfway values is to round away from zero.
// If the result exceeds the maximum (or minimum)
// value that can be stored in a [Duration],
// Round returns the maximum (or minimum) duration.
// If m <= 0, Round returns d unchanged.
func (d Duration) Round(m Duration) Duration {
	if m <= 0 {
		return d
	}
	r := d % m
	if d < 0 {
		r = -r
		if lessThanHalf(r, m) {
			return d + r
		}
		if d1 := d - m + r; d1 < d {
			return d1
		}
		return minDuration // overflow
	}
	if lessThanHalf(r, m) {
		return d - r
	}
	if d1 := d + m - r; d1 > d {
		return d1
	}
	return maxDuration // overflow
}

// Abs returns the absolute value of d.
// As a special case, Duration([math.MinInt64]) is converted to Duration([math.MaxInt64]),
// reducing its magnitude by 1 nanosecond.
func (d Duration) Abs() Duration {
	switch {
	case d >= 0:
		return d
	case d == minDuration:
		return maxDuration
	default:
		return -d
	}
}

// Sleep pauses the current goroutine for at least d.
// A negative or zero duration causes Sleep to return immediately.
//
//go:noescape
func Sleep(d Duration)

// Time represents an instant with nanosecond precision. As in time.go,
// wall holds nanoseconds and, when packed, seconds since 1885. In that
// case ext holds a monotonic reading. Otherwise it holds seconds since
// year 1. The two supported location identities need no heap references.
type Time struct {
	wall  uint64
	ext   int64
	local bool
}

const (
	unixToInternal int64 = 62135596800
	wallToInternal int64 = (1884*365 + 1884/4 - 1884/100 + 1884/400) * 86400
	hasMonotonic         = 1 << 63
	nsecMask             = 1<<30 - 1
	nsecShift            = 30
)

//go:noescape
func readTime() (sec, nsec, mono int64)

//go:noescape
func readMonotonic() uint64

// Now returns the current local time.
func Now() Time {
	sec, nsec, mono := readTime()
	return monotonicTime(sec+unixToInternal, uint64(nsec), mono)
}

// Only Now and Add preserve a monotonic reading. Its origin is private
// to the runtime. Differences use the same clock as the scheduler.
func monotonicTime(sec int64, nsec uint64, mono int64) Time {
	wall := uint64(sec - wallToInternal)
	if wall>>33 != 0 {
		return Time{nsec, sec, true}
	}
	return Time{hasMonotonic | wall<<nsecShift | nsec, mono, true}
}

// nsec returns the time's nanoseconds.
func (t Time) nsec() int32 {
	return int32(t.wall & nsecMask)
}

// sec returns the time's seconds since Jan 1 year 1.
func (t Time) sec() int64 {
	if t.wall&hasMonotonic != 0 {
		return wallToInternal + int64(t.wall<<1>>(nsecShift+1))
	}
	return t.ext
}

// UTC returns t in UTC, without a monotonic reading.
func (t Time) UTC() Time { return Time{t.wall & nsecMask, t.sec(), false} }

// Local returns t in local time, without a monotonic reading.
func (t Time) Local() Time { return Time{t.wall & nsecMask, t.sec(), true} }

// IsZero reports whether t represents January 1, year 1, 00:00:00 UTC.
func (t Time) IsZero() bool { return t.wall == 0 && t.ext == 0 }

// Compare compares the time instant t with u. If t is before u, it returns -1;
// if t is after u, it returns +1; if they're the same, it returns 0.
func (t Time) Compare(u Time) int {
	var tc, uc int64
	if t.wall&u.wall&hasMonotonic != 0 {
		tc, uc = t.ext, u.ext
	} else {
		tc, uc = t.sec(), u.sec()
		if tc == uc {
			tc, uc = int64(t.nsec()), int64(u.nsec())
		}
	}
	switch {
	case tc < uc:
		return -1
	case tc > uc:
		return +1
	}
	return 0
}

// Equal reports whether t and u represent the same instant.
func (t Time) Equal(u Time) bool { return t.Compare(u) == 0 }

// Before reports whether t is before u.
func (t Time) Before(u Time) bool { return t.Compare(u) < 0 }

// After reports whether t is after u.
func (t Time) After(u Time) bool { return t.Compare(u) > 0 }

// Add returns the time t+d.
func (t Time) Add(d Duration) Time {
	dsec := int64(d / 1e9)
	nsec := t.nsec() + int32(d%1e9)
	if nsec >= 1e9 {
		dsec++
		nsec -= 1e9
	} else if nsec < 0 {
		dsec--
		nsec += 1e9
	}

	sec := t.sec()
	sum := sec + dsec
	if (sum > sec) != (dsec > 0) {
		sum = 1<<63 - 1
		if dsec < 0 {
			sum = -(1<<63 - 1)
		}
	}
	if t.wall&hasMonotonic != 0 {
		mono := t.ext + int64(d)
		if (mono > t.ext) == (d > 0) {
			return monotonicTime(sum, uint64(nsec), mono)
		}
	}
	return Time{uint64(nsec), sum, t.local}
}

// Sub returns the duration t-u. If the result exceeds the maximum (or minimum)
// value that can be stored in a [Duration], the maximum (or minimum) duration
// will be returned.
// To compute t-d for a duration d, use t.Add(-d).
func (t Time) Sub(u Time) Duration {
	if t.wall&u.wall&hasMonotonic != 0 {
		return subMono(t.ext, u.ext)
	}
	d := Duration(t.sec()-u.sec())*Second + Duration(t.nsec()-u.nsec())
	// Check for overflow or underflow.
	switch {
	case u.Add(d).Equal(t):
		return d // d is correct
	case t.Before(u):
		return minDuration // t - u is negative out of range
	default:
		return maxDuration // t - u is positive out of range
	}
}

func subMono(t, u int64) Duration {
	d := Duration(t - u)
	if d < 0 && t > u {
		return maxDuration // t - u is positive out of range
	}
	if d > 0 && t < u {
		return minDuration // t - u is negative out of range
	}
	return d
}

// Since returns the time elapsed since t.
func Since(t Time) Duration {
	if t.wall&hasMonotonic != 0 {
		return subMono(int64(readMonotonic()), t.ext)
	}
	return Now().Sub(t)
}

// Until returns the duration until t.
func Until(t Time) Duration {
	if t.wall&hasMonotonic != 0 {
		return subMono(t.ext, int64(readMonotonic()))
	}
	return t.Sub(Now())
}

// The context lowering uses these methods through the checked method
// set, including in callers that do not directly import time.
func (d Duration) deadline() Time { return Now().Add(d) }

// timerTick converts an absolute deadline to the scheduler clock. A
// monotonic timestamp already uses that clock. For wall times use the
// same paired reading to measure and anchor the delay. A second sample
// after the subtraction could silently extend the requested timeout.
func (t Time) timerTick() uint64 {
	if t.wall&hasMonotonic != 0 {
		if t.ext <= 0 {
			return 0
		}
		return uint64(t.ext)
	}
	sec, nsec, mono := readTime()
	d := t.Sub(monotonicTime(sec+unixToInternal, uint64(nsec), mono))
	if d <= 0 {
		return 0
	}
	return uint64(mono) + uint64(d)
}

// Unix returns the local time corresponding to sec seconds and nsec
// nanoseconds since January 1, 1970 UTC. nsec need not be normalized.
func Unix(sec, nsec int64) Time {
	sec += nsec / 1e9
	nsec %= 1e9
	if nsec < 0 {
		sec--
		nsec += 1e9
	}
	return Time{uint64(nsec), sec + unixToInternal, true}
}

// UnixMilli returns the local Time corresponding to the given Unix time,
// msec milliseconds since January 1, 1970 UTC.
func UnixMilli(msec int64) Time {
	return Unix(msec/1e3, (msec%1e3)*1e6)
}

// UnixMicro returns the local Time corresponding to the given Unix time,
// usec microseconds since January 1, 1970 UTC.
func UnixMicro(usec int64) Time {
	return Unix(usec/1e6, (usec%1e6)*1e3)
}

// Unix returns the number of seconds since January 1, 1970 UTC.
func (t Time) Unix() int64 { return t.sec() - unixToInternal }

// UnixMilli returns t as a Unix time in milliseconds.
func (t Time) UnixMilli() int64 { return t.Unix()*1e3 + int64(t.nsec())/1e6 }

// UnixMicro returns t as a Unix time in microseconds.
func (t Time) UnixMicro() int64 { return t.Unix()*1e6 + int64(t.nsec())/1e3 }

// UnixNano returns t as a Unix time in nanoseconds.
func (t Time) UnixNano() int64 { return t.Unix()*1e9 + int64(t.nsec()) }

// Nanosecond returns the nanosecond offset within the second.
func (t Time) Nanosecond() int { return int(t.nsec()) }

// After waits for the duration to elapse and then sends the current
// time on the returned channel. Ownership mode requires a private channel
// whose receive discards the timestamp, including in a select.
//
//go:noescape
func After(d Duration) <-chan Time

// A Timer represents a single event. A private timer's pending
// delivery is kept in its owner's frame until a receiver parks.
type Timer struct {
	C         <-chan Time
	initTimer bool
}

// AfterFunc waits for the duration to elapse and then calls f in its
// own goroutine. Stop can prevent a pending callback from starting.
func AfterFunc(d Duration, f func()) *Timer

// NewTimer creates a timer that sends on C after at least d.
//
//go:noescape
func NewTimer(d Duration) *Timer

// Stop prevents the pending delivery and reports whether it was active.
//
//go:noescape
func (t *Timer) Stop() bool

// Reset schedules a new delivery and reports whether one was pending.
//
//go:noescape
func (t *Timer) Reset(d Duration) bool
