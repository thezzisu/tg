// Package tgtime parses time expressions and formats message times. It is
// pure: the caller passes the current instant and the time zone, so nothing
// here reads the clock or time.Local.
package tgtime

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	dateTimeLayout = "2006-01-02 15:04:05"
	minuteLayout   = "2006-01-02 15:04"
	hourLayout     = "2006-01-02 15:00"
	dateLayout     = "2006-01-02"
	monthLayout    = "2006-01"
	yearLayout     = "2006"
)

// Parse turns a time expression into a Unix timestamp. It tries, in order:
// RFC 3339 (`T`, `t` or space separator, `Z`/`z` or numeric offset); a naive
// local `YYYY-M-DTHH:MM:SS` or `YYYY-M-D HH:MM:SS`; a local date (midnight);
// `today` / `yesterday` (local midnight); `Nmin`; and `N{s,h,d,w,y}` (a year
// is 365 days). `5m` is an error. A local time that a DST change repeats
// resolves to the earlier instant; one it skips is an error.
func Parse(s string, now time.Time, loc *time.Location) (int64, error) {
	if ts, ok := parseRFC3339(s); ok {
		return ts, nil
	}
	for _, layout := range []string{"2006-1-2T15:04:05", "2006-1-2 15:04:05", "2006-1-2"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return resolveLocal(t, loc)
		}
	}

	nowTS := now.Unix()
	switch s {
	case "today":
		return resolveLocal(localMidnight(now.In(loc), 0), loc)
	case "yesterday":
		return resolveLocal(localMidnight(now.In(loc), -1), loc)
	}

	if num, ok := strings.CutSuffix(s, "min"); ok {
		minutes, err := strconv.ParseInt(num, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("Invalid number in '%s'", s)
		}
		return nowTS - minutes*60, nil
	}

	if len(s) >= 2 {
		numPart, unit := s[:len(s)-1], s[len(s)-1:]
		if num, err := strconv.ParseInt(numPart, 10, 64); err == nil {
			switch unit {
			case "s":
				return nowTS - num, nil
			case "h":
				return nowTS - num*3600, nil
			case "d":
				return nowTS - num*86400, nil
			case "w":
				return nowTS - num*604800, nil
			case "y":
				return nowTS - num*365*86400, nil
			default:
				return 0, fmt.Errorf("Unknown time unit '%s' in '%s'", unit, s)
			}
		}
	}

	return 0, fmt.Errorf("Cannot parse time expression '%s'. Use ISO 8601 (e.g. '2024-01-01T00:00:00') "+
		"or relative (e.g. '5min', '1h', '7d', '1y', 'today').", s)
}

func localMidnight(t time.Time, dayOffset int) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day()+dayOffset, 0, 0, 0, 0, time.UTC)
}

func parseRFC3339(s string) (int64, bool) {
	if len(s) < 20 {
		return 0, false
	}
	norm := strings.ReplaceAll(s, "\u2212", "-")
	b := []byte(norm)
	if b[10] == 't' || b[10] == ' ' {
		b[10] = 'T'
	}
	if b[len(b)-1] == 'z' {
		b[len(b)-1] = 'Z'
	}
	t, err := time.Parse(time.RFC3339Nano, string(b))
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

// resolveLocal resolves a UTC-parsed wall-clock time in loc, picking the
// earlier instant across a repeated DST hour and rejecting a nonexistent
// skipped DST hour.
func resolveLocal(wallTime time.Time, loc *time.Location) (int64, error) {
	wall := wallTime.Unix()
	var found []int64
	seen := map[int]bool{}
	for _, probe := range []int64{wall - 86400, wall, wall + 86400} {
		_, off := time.Unix(probe, 0).In(loc).Zone()
		if seen[off] {
			continue
		}
		seen[off] = true
		candidate := wall - int64(off)
		if _, got := time.Unix(candidate, 0).In(loc).Zone(); got == off {
			found = append(found, candidate)
		}
	}
	if len(found) == 0 {
		return 0, fmt.Errorf("Local time '%s' does not exist in the system time zone.", wallTime.Format(dateTimeLayout))
	}
	earliest := found[0]
	for _, c := range found[1:] {
		earliest = min(earliest, c)
	}
	return earliest, nil
}

// BucketKind names how message times are grouped.
type BucketKind int

const (
	BucketPerMessage BucketKind = iota + 1
	BucketNone
	BucketMinute
	BucketHour
	BucketDay
	BucketMonth
	BucketYear
)

// Bucket is a message time grouping.
type Bucket struct {
	Kind BucketKind
	N    int64
}

var (
	PerMessage = Bucket{Kind: BucketPerMessage}
	NoTime     = Bucket{Kind: BucketNone}
	Day        = Bucket{Kind: BucketDay}
	Month      = Bucket{Kind: BucketMonth}
	Year       = Bucket{Kind: BucketYear}
)

func Minutes(n int64) Bucket { return Bucket{Kind: BucketMinute, N: n} }
func Hours(n int64) Bucket   { return Bucket{Kind: BucketHour, N: n} }

// BucketValues lists the bucket spellings offered for shell completion.
var BucketValues = []string{"1m", "1min", "1h", "1d", "1mo", "1y", "full", "none"}

// ParseBucket parses a --time-bucket value.
func ParseBucket(s string) (Bucket, error) {
	value := strings.ToLower(strings.TrimSpace(s))
	switch value {
	case "full", "always":
		return PerMessage, nil
	case "none", "off":
		return NoTime, nil
	}

	split := strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' })
	if split < 0 {
		return Bucket{}, fmt.Errorf("Missing time unit in '%s'", s)
	}
	numStr, unit := value[:split], value[split:]
	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return Bucket{}, fmt.Errorf("Invalid number in '%s'", s)
	}
	if num <= 0 {
		return Bucket{}, fmt.Errorf("Time bucket must be positive in '%s'", s)
	}

	switch unit {
	case "m", "min", "mins", "minute", "minutes":
		return Minutes(num), nil
	case "h", "hour", "hours":
		return Hours(num), nil
	}
	var calendar Bucket
	switch unit {
	case "d", "day", "days":
		calendar = Day
	case "mo", "mon", "month", "months":
		calendar = Month
	case "y", "year", "years":
		calendar = Year
	default:
		return Bucket{}, fmt.Errorf("Unknown time bucket '%s'. Use 1m, 1min, 1h, 1d, 1mo, 1y, full, or none.", s)
	}
	if num != 1 {
		return Bucket{}, fmt.Errorf("Only 1%s is supported for calendar buckets.", unit)
	}
	return calendar, nil
}

func (b Bucket) mustValid() {
	switch b.Kind {
	case BucketMinute, BucketHour:
		if b.N <= 0 {
			panic(fmt.Sprintf("tgtime: bucket %d with non-positive count %d", b.Kind, b.N))
		}
	case BucketPerMessage, BucketNone, BucketDay, BucketMonth, BucketYear:
	default:
		panic(errors.New("tgtime: zero or unknown Bucket"))
	}
}

func format(ts int64, layout string, loc *time.Location) string {
	return time.Unix(ts, 0).In(loc).Format(layout)
}

func FormatLocal(ts int64, loc *time.Location) string        { return format(ts, dateTimeLayout, loc) }
func FormatLocalMinutes(ts int64, loc *time.Location) string { return format(ts, minuteLayout, loc) }

func FormatLocalDateAndMinute(ts int64, loc *time.Location) (string, string) {
	return format(ts, dateLayout, loc), format(ts, "15:04", loc)
}

// ParseLocalMinutes parses `YYYY-MM-DD HH:MM` or `YYYY-MM-DD HH:MM:SS` in loc.
func ParseLocalMinutes(s string, loc *time.Location) (int64, bool) {
	trimmed := strings.TrimSpace(s)
	for _, layout := range []string{"2006-1-2 15:04", "2006-1-2 15:04:05"} {
		if t, err := time.Parse(layout, trimmed); err == nil {
			ts, err := resolveLocal(t, loc)
			return ts, err == nil
		}
	}
	return 0, false
}

// TimeKey is the group key of ts under b. False for BucketNone.
func TimeKey(ts int64, b Bucket, loc *time.Location) (int64, bool) {
	b.mustValid()
	switch b.Kind {
	case BucketPerMessage:
		return ts, true
	case BucketMinute:
		return floorDiv(ts, b.N*60), true
	case BucketHour:
		return floorDiv(ts, b.N*3600), true
	case BucketDay:
		t := time.Unix(ts, 0).In(loc)
		return int64(t.Year())*400 + int64(t.YearDay()), true
	case BucketMonth:
		t := time.Unix(ts, 0).In(loc)
		return int64(t.Year())*12 + int64(t.Month()) - 1, true
	case BucketYear:
		return int64(time.Unix(ts, 0).In(loc).Year()), true
	}
	return 0, false
}

// FormatBucket is the header text of ts's group under b; "" for BucketNone.
func FormatBucket(ts int64, b Bucket, loc *time.Location) string {
	b.mustValid()
	switch b.Kind {
	case BucketPerMessage:
		return FormatLocal(ts, loc)
	case BucketMinute:
		return format(floorDiv(ts, b.N*60)*b.N*60, minuteLayout, loc)
	case BucketHour:
		return format(floorDiv(ts, b.N*3600)*b.N*3600, hourLayout, loc)
	case BucketDay:
		return format(ts, dateLayout, loc)
	case BucketMonth:
		return format(ts, monthLayout, loc)
	case BucketYear:
		return format(ts, yearLayout, loc)
	}
	return ""
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
