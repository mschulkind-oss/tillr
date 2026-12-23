package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// efficiencyBucketCap is the hard ceiling on buckets one efficiency request may produce.
const efficiencyBucketCap = 720

// efficiencyDefaultWindow is the rolling window used when no range flag is given.
const efficiencyDefaultWindow = 24 * time.Hour

// efficiencyDefaultTop and the top range bound the non-landed leak rows.
const (
	efficiencyDefaultTop = 5
	efficiencyMaxTop     = 50
)

// efficiencyWindowInput is the raw range request, as the CLI flags spell it.
type efficiencyWindowInput struct {
	Window string
	Since  string
	Until  string
	Bucket string
	Top    int
}

// efficiencyBucketSpan is one UTC-aligned, clamped slice of the window.
type efficiencyBucketSpan struct {
	FromMs, ToMs int64
	Partial      bool
}

// efficiencyWindow is a resolved range: half-open [FromMs, ToMs), an optional bucket
// grid, and the leak row limit.
type efficiencyWindow struct {
	FromMs, ToMs int64
	Bucket       string
	BucketMs     int64
	Top          int
	Buckets      []efficiencyBucketSpan
}

var efficiencyDaysPrefix = regexp.MustCompile(`^(\d+)d`)

// parseEfficiencyDuration reads a positive duration: Go durations plus a `d` (24h)
// day prefix, so `7d`, `30d` and `2d12h` work alongside `1h` and `6h`.
func parseEfficiencyDuration(s string) (time.Duration, error) {
	var total time.Duration
	rest := s
	if m := efficiencyDaysPrefix.FindStringSubmatch(s); m != nil {
		var days int
		if _, err := fmt.Sscanf(m[1], "%d", &days); err != nil {
			return 0, fmt.Errorf("duration %q: %v", s, err)
		}
		total = time.Duration(days) * 24 * time.Hour
		rest = s[len(m[0]):]
	}
	if rest != "" {
		if strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "+") {
			return 0, fmt.Errorf("duration %q: sign not allowed", s)
		}
		d, err := time.ParseDuration(rest)
		if err != nil {
			return 0, fmt.Errorf("duration %q: %v", s, err)
		}
		total += d
	}
	if total <= 0 {
		return 0, fmt.Errorf("duration %q must be positive", s)
	}
	return total, nil
}

// efficiencyBucketMs maps the closed bucket set to its width in milliseconds.
func efficiencyBucketMs(bucket string) (int64, error) {
	switch bucket {
	case "":
		return 0, nil
	case "1h":
		return 3_600_000, nil
	case "6h":
		return 21_600_000, nil
	case "1d":
		return 86_400_000, nil
	}
	return 0, fmt.Errorf("--bucket %q: want 1h, 6h or 1d", bucket)
}

// resolveEfficiencyWindow turns a raw range request into a half-open window anchored
// to now. It is pure: the same input and clock always resolve to the same window.
func resolveEfficiencyWindow(in efficiencyWindowInput, now time.Time) (efficiencyWindow, error) {
	var w efficiencyWindow
	if in.Window != "" && (in.Since != "" || in.Until != "") {
		return w, errors.New("--window cannot be combined with --since or --until")
	}
	nowMs := now.UTC().UnixMilli()
	switch {
	case in.Since != "":
		from, err := time.Parse(time.RFC3339, in.Since)
		if err != nil {
			return w, fmt.Errorf("--since %q is not an RFC 3339 timestamp: %v", in.Since, err)
		}
		w.FromMs = from.UTC().UnixMilli()
		w.ToMs = nowMs
		if in.Until != "" {
			until, err := time.Parse(time.RFC3339, in.Until)
			if err != nil {
				return w, fmt.Errorf("--until %q is not an RFC 3339 timestamp: %v", in.Until, err)
			}
			w.ToMs = until.UTC().UnixMilli()
		}
	case in.Until != "":
		return w, errors.New("--until needs --since (an unbounded start is refused)")
	default:
		d := efficiencyDefaultWindow
		if in.Window != "" {
			parsed, err := parseEfficiencyDuration(in.Window)
			if err != nil {
				return w, fmt.Errorf("--window: %v", err)
			}
			d = parsed
		}
		w.ToMs = nowMs
		w.FromMs = nowMs - d.Milliseconds()
	}
	if w.FromMs >= w.ToMs {
		return w, errors.New("the window is empty: since must be before until")
	}
	top := in.Top
	if top < 1 || top > efficiencyMaxTop {
		return w, fmt.Errorf("--top %d: want 1..%d", top, efficiencyMaxTop)
	}
	w.Top = top
	w.Bucket = in.Bucket
	bms, err := efficiencyBucketMs(in.Bucket)
	if err != nil {
		return w, err
	}
	w.BucketMs = bms
	if bms > 0 {
		first := floorDiv(w.FromMs, bms) * bms
		n := (w.ToMs - first + bms - 1) / bms
		if n > efficiencyBucketCap {
			return w, fmt.Errorf("--bucket %s over this range makes %d buckets; the cap is %d: use a coarser bucket or a shorter range", in.Bucket, n, efficiencyBucketCap)
		}
		for b := first; b < w.ToMs; b += bms {
			s, e := b, b+bms
			if s < w.FromMs {
				s = w.FromMs
			}
			if e > w.ToMs {
				e = w.ToMs
			}
			w.Buckets = append(w.Buckets, efficiencyBucketSpan{FromMs: s, ToMs: e, Partial: e-s < bms})
		}
	}
	return w, nil
}
