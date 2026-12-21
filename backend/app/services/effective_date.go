package services

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// effectiveDateCalendarForwardDays bounds the forward walk from an event's
// New York calendar date to find the next trading day (design §6.1). It
// matches the valuation service's calendar forward margin and covers weekends
// and US market holidays.
const effectiveDateCalendarForwardDays = 14

// EffectiveDateSource supplies exchange sessions for the calendar-aware
// effective trade date (design §6.1). *clients.CachedSource satisfies it
// (market_days cache in front of mds). date is a date marker formatted
// YYYY-MM-DD in its own Location: callers pass UTC midnight of the
// America/New_York calendar date, the same convention as the valuation
// scheduler and clients.MDSSource.
type EffectiveDateSource interface {
	Session(ctx context.Context, date time.Time) (clients.Session, error)
}

var _ EffectiveDateSource = (*clients.CachedSource)(nil)

// CalendarEffectiveDate returns an EffectiveDateFunc that assigns the design
// §6.1 effective trade date using core.EffectiveDate over cal: a trading day
// at or before its session close stays on that date (early closes use the
// session's own close), while after-hours, weekend and holiday timestamps
// move to the next trading day.
//
// cal must be a pure lookup over calendar data that is already available (no
// I/O), so the returned func is safe to call while holding the tracker row
// lock. On any resolution error (missing calendar answer, trading day without
// a close, no next trading day) it logs a warning and falls back to the New
// York calendar date (DefaultEffectiveDate). The fallback is never after the
// true effective date (§6.1 only moves events forward), so the dirty marker's
// LEAST semantics stay safe: recomputing from the earlier date is always
// correct, and a successful recompute clears the marker.
func CalendarEffectiveDate(cal core.TradingCalendar, logger *slog.Logger) EffectiveDateFunc {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ts time.Time) core.Date {
		var err error
		if cal != nil {
			var d core.Date
			d, err = core.EffectiveDate(ts, cal)
			if err == nil {
				return d
			}
		} else {
			err = errors.New("nil trading calendar")
		}
		logger.Warn("effective date: calendar resolution failed; falling back to New York calendar date",
			"timestamp", ts.UTC().Format(time.RFC3339Nano),
			"fallback_date", string(DefaultEffectiveDate(ts)),
			"err", err)
		return DefaultEffectiveDate(ts)
	}
}

// CachedEffectiveDate resolves design §6.1 effective trade dates from an
// EffectiveDateSource (typically *clients.CachedSource). Prefetch loads the
// exchange sessions needed for a set of timestamps before the tracker row
// lock is taken; the returned EffectiveDateFunc then works purely in memory
// via CalendarEffectiveDate, falling back to the New York calendar date with
// a warning when a session could not be fetched.
//
// Calendar failures never fail a ledger write: a failed lookup leaves that
// date absent so the effective-date resolution falls back to the New York
// calendar date (which is on or before the true effective date).
type CachedEffectiveDate struct {
	source EffectiveDateSource
	logger *slog.Logger
}

// NewCachedEffectiveDate builds a CachedEffectiveDate over source. A nil
// logger uses slog.Default.
func NewCachedEffectiveDate(source EffectiveDateSource, logger *slog.Logger) *CachedEffectiveDate {
	if logger == nil {
		logger = slog.Default()
	}
	return &CachedEffectiveDate{source: source, logger: logger}
}

// Prefetch fetches the sessions required to resolve the effective date of
// each timestamp and returns a pure EffectiveDateFunc over the pre-fetched
// calendar. Timestamps are event instants: Prefetch derives each timestamp's
// America/New_York calendar date (nyDateOf(ts)) and only
// EffectiveDateSource.Session receives UTC-midnight date markers of that New
// York calendar date. For each timestamp it fetches the New York date's
// session and, when the timestamp is after that session's close or the date
// is not a trading day, sessions forward day by day until the next trading
// day (or the forward window ends). Successful sessions are deduplicated
// across timestamps.
//
// Prefetch performs all calendar I/O and must be called before any tracker
// row lock is acquired; the returned func does no I/O and is safe inside a
// transaction. Prefetch never returns an error: every date encountered in a
// walk that was not successfully fetched is recorded as missing, and a
// forward walk truncated at effectiveDateCalendarForwardDays records its
// first uncertified date beyond the window as missing. NextTradingDay rejects
// any jump past a missing or unfetched calendar date.
// That makes the returned func fall back to the New York calendar date with a
// warning instead of resolving a later (unsafe) effective date. The fallback
// NY date is always on or before the true effective date (§6.1 only moves
// events forward), so the dirty marker's LEAST semantics remain safe.
func (c *CachedEffectiveDate) Prefetch(ctx context.Context, timestamps ...time.Time) EffectiveDateFunc {
	if c == nil || c.source == nil {
		var logger *slog.Logger
		if c != nil {
			logger = c.logger
		}
		return CalendarEffectiveDate(nil, logger)
	}

	sessions := make(map[core.Date]clients.Session)
	missing := make(map[core.Date]struct{})
	fetch := func(date core.Date) (clients.Session, bool) {
		if sess, ok := sessions[date]; ok {
			return sess, true
		}
		if _, bad := missing[date]; bad {
			return clients.Session{}, false
		}
		marker, err := time.Parse(core.DateLayout, string(date))
		if err != nil {
			missing[date] = struct{}{}
			return clients.Session{}, false
		}
		sess, err := c.source.Session(ctx, marker)
		if err != nil {
			missing[date] = struct{}{}
			return clients.Session{}, false
		}
		// Normalize to the requested date so cache hits/misses and callers
		// keying by core.Date agree (matching clients.CachedSource.sessionDate).
		sess.Date = date
		sessions[date] = sess
		return sess, true
	}

	for _, ts := range timestamps {
		if ts.IsZero() {
			continue
		}
		date := nyDateOf(ts)
		if !date.Valid() {
			continue
		}
		sess, ok := fetch(date)
		if !ok {
			continue
		}
		if sess.IsTradingDay && sess.SessionCloseUTC != nil && !ts.After(*sess.SessionCloseUTC) {
			continue
		}
		found, failed := false, false
		for i := 1; i <= effectiveDateCalendarForwardDays; i++ {
			next := addCalendarDays(date, i)
			nextSess, ok := fetch(next)
			if !ok {
				failed = true
				break
			}
			if nextSess.IsTradingDay {
				found = true
				break
			}
		}
		if !found && !failed {
			// The forward walk hit the truncation window without certifying a
			// next trading day. Mark the first date past the window missing so
			// a later timestamp's session cannot make NextTradingDay jump over
			// dates this walk never certified.
			missing[addCalendarDays(date, effectiveDateCalendarForwardDays+1)] = struct{}{}
		}
	}

	cal := newPrefetchedCalendar(sessions, missing)
	return CalendarEffectiveDate(cal, c.logger)
}

// prefetchedCalendar is the pure core.TradingCalendar built from one
// Prefetch call. Session answers only for successfully fetched dates;
// NextTradingDay walks calendar days forward and fails if any intervening
// date was missing or never fetched, so a partial fetch can never skip over
// a gap to a later trading day.
type prefetchedCalendar struct {
	sessions map[core.Date]clients.Session
	missing  map[core.Date]struct{}
	maxDate  core.Date
}

func newPrefetchedCalendar(sessions map[core.Date]clients.Session, missing map[core.Date]struct{}) *prefetchedCalendar {
	c := &prefetchedCalendar{
		sessions: sessions,
		missing:  missing,
	}
	for date := range sessions {
		if !c.maxDate.Valid() || date > c.maxDate {
			c.maxDate = date
		}
	}
	return c
}

var _ core.TradingCalendar = (*prefetchedCalendar)(nil)

func (c *prefetchedCalendar) Session(date core.Date) (core.CalendarDay, bool) {
	sess, ok := c.sessions[date]
	if !ok {
		return core.CalendarDay{}, false
	}
	day := core.CalendarDay{Date: date, IsTradingDay: sess.IsTradingDay}
	if sess.SessionCloseUTC != nil {
		closeUTC := sess.SessionCloseUTC.UTC()
		day.SessionCloseUTC = &closeUTC
	}
	return day, true
}

func (c *prefetchedCalendar) NextTradingDay(date core.Date) (core.Date, bool) {
	if !c.maxDate.Valid() {
		return "", false
	}
	for cur := addCalendarDays(date, 1); cur <= c.maxDate; cur = addCalendarDays(cur, 1) {
		if _, bad := c.missing[cur]; bad {
			return "", false
		}
		sess, ok := c.sessions[cur]
		if !ok {
			return "", false
		}
		if sess.IsTradingDay {
			return cur, true
		}
	}
	return "", false
}
