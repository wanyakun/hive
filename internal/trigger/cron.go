package trigger

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type cronField struct {
	bits     uint64
	wildcard bool
}

func (f cronField) matches(v int) bool {
	if v < 0 || v >= 64 {
		return false
	}
	return (f.bits & (uint64(1) << uint(v))) != 0
}

type cronSchedule struct {
	minute cronField
	hour   cronField
	dom    cronField
	month  cronField
	dow    cronField
}

var monthAliases = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4,
	"may": 5, "jun": 6, "jul": 7, "aug": 8,
	"sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowAliases = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3,
	"thu": 4, "fri": 5, "sat": 6,
}

// ValidateCronExpr validates a trigger cron expression without computing a sequence of dates.
func ValidateCronExpr(expr string) error {
	_, err := NextCronTime(expr, time.Unix(1700000000, 0).UTC())
	return err
}

// NextCronTime computes the next firing instant strictly after `from` for:
//   - "@every <duration>" (e.g. "@every 10s", "@every 5m")
//   - "@hourly", "@daily", "@midnight", "@weekly", "@monthly", "@yearly", "@annually"
//   - Standard 5-field cron: "min hour dom month dow" supporting *, */n, a, a-b, a-b/n, a/n, and comma lists.
func NextCronTime(expr string, from time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return time.Time{}, fmt.Errorf("cron expression is empty")
	}

	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "@every") {
		rest := strings.TrimSpace(trimmed[len("@every"):])
		if rest == "" {
			return time.Time{}, fmt.Errorf("invalid @every expression %q: missing duration", expr)
		}
		d, err := time.ParseDuration(rest)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid @every duration %q: %w", rest, err)
		}
		if d <= 0 {
			return time.Time{}, fmt.Errorf("invalid @every duration %q: must be > 0", rest)
		}
		return from.Add(d), nil
	}

	switch lower {
	case "@hourly":
		trimmed = "0 * * * *"
	case "@daily", "@midnight":
		trimmed = "0 0 * * *"
	case "@weekly":
		trimmed = "0 0 * * 0"
	case "@monthly":
		trimmed = "0 0 1 * *"
	case "@yearly", "@annually":
		trimmed = "0 0 1 1 *"
	default:
		if strings.HasPrefix(lower, "@") {
			return time.Time{}, fmt.Errorf("unsupported cron macro %q", trimmed)
		}
	}

	sched, err := parseCron5(trimmed)
	if err != nil {
		return time.Time{}, err
	}
	return sched.nextAfter(from, expr)
}

func parseCron5(expr string) (cronSchedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return cronSchedule{}, fmt.Errorf("cron expression %q must have 5 fields (min hour dom month dow)", expr)
	}
	minF, err := parseCronField(parts[0], 0, 59, 59, nil, false)
	if err != nil {
		return cronSchedule{}, fmt.Errorf("minute field %q: %w", parts[0], err)
	}
	hourF, err := parseCronField(parts[1], 0, 23, 23, nil, false)
	if err != nil {
		return cronSchedule{}, fmt.Errorf("hour field %q: %w", parts[1], err)
	}
	domF, err := parseCronField(parts[2], 1, 31, 31, nil, false)
	if err != nil {
		return cronSchedule{}, fmt.Errorf("day-of-month field %q: %w", parts[2], err)
	}
	monthF, err := parseCronField(parts[3], 1, 12, 12, monthAliases, false)
	if err != nil {
		return cronSchedule{}, fmt.Errorf("month field %q: %w", parts[3], err)
	}
	dowF, err := parseCronField(parts[4], 0, 6, 7, dowAliases, true)
	if err != nil {
		return cronSchedule{}, fmt.Errorf("day-of-week field %q: %w", parts[4], err)
	}
	return cronSchedule{
		minute: minF,
		hour:   hourF,
		dom:    domF,
		month:  monthF,
		dow:    dowF,
	}, nil
}

// parseCronField parses a single cron field.
// starMax is the upper bound used for "*" (e.g. 6 for dow), while maxAllowed allows e.g. 7 for Sunday in dow.
func parseCronField(raw string, minVal, starMax, maxAllowed int, aliases map[string]int, foldSevenToZero bool) (cronField, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return cronField{}, fmt.Errorf("empty field")
	}

	var bits uint64
	isWildcard := raw == "*"
	segments := strings.Split(raw, ",")
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return cronField{}, fmt.Errorf("empty list element in %q", raw)
		}

		step := 1
		rangePart := seg
		if slashIdx := strings.IndexByte(seg, '/'); slashIdx >= 0 {
			rangePart = strings.TrimSpace(seg[:slashIdx])
			stepStr := strings.TrimSpace(seg[slashIdx+1:])
			if strings.Contains(stepStr, "/") {
				return cronField{}, fmt.Errorf("multiple '/' in %q", seg)
			}
			parsedStep, err := strconv.Atoi(stepStr)
			if err != nil || parsedStep <= 0 {
				return cronField{}, fmt.Errorf("invalid step %q in %q", stepStr, seg)
			}
			step = parsedStep
		}

		var start, end int
		switch {
		case rangePart == "*":
			start = minVal
			end = starMax
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return cronField{}, fmt.Errorf("invalid range %q", rangePart)
			}
			s, err := parseCronAtom(bounds[0], minVal, maxAllowed, aliases)
			if err != nil {
				return cronField{}, err
			}
			e, err := parseCronAtom(bounds[1], minVal, maxAllowed, aliases)
			if err != nil {
				return cronField{}, err
			}
			if s > e {
				return cronField{}, fmt.Errorf("range start %d > end %d in %q", s, e, rangePart)
			}
			start, end = s, e
		default:
			v, err := parseCronAtom(rangePart, minVal, maxAllowed, aliases)
			if err != nil {
				return cronField{}, err
			}
			start = v
			if strings.Contains(seg, "/") {
				end = starMax
				if start > end {
					end = maxAllowed
				}
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			bitPos := v
			if foldSevenToZero && bitPos == 7 {
				bitPos = 0
			}
			bits |= uint64(1) << uint(bitPos)
		}
	}

	if bits == 0 {
		return cronField{}, fmt.Errorf("field %q matches no values", raw)
	}
	return cronField{bits: bits, wildcard: isWildcard}, nil
}

func parseCronAtom(s string, minVal, maxVal int, aliases map[string]int) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty value")
	}
	if aliases != nil {
		if v, ok := aliases[strings.ToLower(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q", s)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range [%d, %d]", v, minVal, maxVal)
	}
	return v, nil
}

func (s cronSchedule) dayMatches(t time.Time) bool {
	domMatch := s.dom.matches(t.Day())
	dowMatch := s.dow.matches(int(t.Weekday()))
	if s.dom.wildcard && s.dow.wildcard {
		return true
	}
	if s.dom.wildcard {
		return dowMatch
	}
	if s.dow.wildcard {
		return domMatch
	}
	// Standard Vixie cron semantics: when both dom and dow are restricted, either match satisfies.
	return domMatch || dowMatch
}

func (s cronSchedule) nextAfter(from time.Time, origExpr string) (time.Time, error) {
	loc := from.Location()
	// Start at the next whole minute strictly after `from`.
	t := time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), from.Minute(), 0, 0, loc).Add(time.Minute)
	maxYear := from.Year() + 5

	for t.Year() <= maxYear {
		if !s.month.matches(int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.hour.matches(t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !s.minute.matches(t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("no matching cron instant within 5 years for %q", origExpr)
}
