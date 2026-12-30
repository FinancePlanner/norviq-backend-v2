package goalplanning

import (
	"time"
)

// The money plan works in calendar months, in UTC. A month stays open until it
// is closed, or through the 7th of the month after it.

// monthCloseDays is how many days of the next month a month stays open.
const monthCloseDays = 7

// calendarMonth is a month of a year, counted as year*12 + month-1, so that
// months can be compared and subtracted.
type calendarMonth int

// monthOf is the month t falls in.
func monthOf(t time.Time) calendarMonth {
	t = t.UTC()
	return calendarMonth(t.Year()*12 + int(t.Month()) - 1)
}

// parseMonth reads a month written as "2027-01". There is no year 0.
func parseMonth(s string) (calendarMonth, bool) {
	t, err := time.Parse("2006-01", s)
	if err != nil || t.Year() == 0 {
		return 0, false
	}
	return monthOf(t), true
}

func (m calendarMonth) String() string {
	return m.start().Format("2006-01")
}

// start is the first instant of the month.
func (m calendarMonth) start() time.Time {
	return time.Date(int(m)/12, time.Month(int(m)%12+1), 1, 0, 0, 0, 0, time.UTC)
}

// openMonth is the month the plan currently works on: the first one, from the
// plan's first month on, that is neither closed nor past its time to close.
// lastClosed is nil when no month has been closed.
func openMonth(first calendarMonth, lastClosed *calendarMonth, now time.Time) calendarMonth {
	open := max(first, monthOf(now.UTC().AddDate(0, 0, -monthCloseDays)))
	if lastClosed != nil {
		open = max(open, *lastClosed+1)
	}
	return open
}

// paymentsLeft counts the monthly payments from the open month to the target
// month, both included. It is at least 1 and at most maximumPlanMonths. passed
// reports that the target month is before the open one.
func paymentsLeft(open, target calendarMonth) (months int, passed bool) {
	return min(max(int(target-open)+1, 1), maximumPlanMonths), target < open
}
