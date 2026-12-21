// Package clients contains outbound clients for external services, such as the
// market-data-service adapter used for valuation marks and the trading
// calendar.
package clients

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	marketdata "github.com/marcuspeh/market-data-service/sdk/go"
	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// defaultChunkSize is how many symbols are sent in one batch request when no
// WithChunkSize option overrides it.
const defaultChunkSize = 100

// Bar is one raw (unadjusted) daily close. Raw closes are required so
// dividends, entered as ledger cash flows, are not double-counted and marks do
// not jump across splits (PRD §6.2).
type Bar struct {
	// TradeDate is the America/New_York calendar date of the bar.
	TradeDate core.Date
	// Close is the exact raw closing price; decimal.Decimal keeps float noise
	// out of stored marks.
	Close decimal.Decimal
	// Source is the upstream source reported by market-data-service (e.g.
	// "polygon").
	Source string
}

// Session is the exchange session for one America/New_York calendar date,
// mirroring market-data-service's /market-calendar answer.
type Session struct {
	// Date is the calendar date the session belongs to.
	Date core.Date
	// Status is "regular", "early_close", "holiday", or "weekend".
	Status string
	// IsTradingDay is true exactly when the exchange held a session.
	IsTradingDay bool
	// IsEarlyClose is true for a shortened session (13:00 ET close).
	IsEarlyClose bool
	// SessionCloseUTC is the session close as a UTC instant (16:00 ET, or
	// 13:00 ET on an early close, converted using the payload's US/Eastern
	// offset). It is nil on non-trading days.
	SessionCloseUTC *time.Time
}

// PriceSource is the market-data port used by valuation and recomputation
// (design §6.5). It isolates the upstream source so an intraday quote endpoint
// can be added later without changing accounting code.
//
// Error semantics:
//   - DailyBars' third return is a request, transport, or malformed-response
//     failure; both per-symbol maps are nil alongside it.
//   - Per-symbol failures (e.g. the upstream could not serve a ticker) are
//     returned in the error map with a nil third return, so one bad ticker
//     does not fail a whole recompute.
//   - Session returns any calendar failure as an error; calendar failures fail
//     the recompute.
type PriceSource interface {
	DailyBars(ctx context.Context, symbols []string, from, to time.Time) (map[string][]Bar, map[string]error, error)
	Session(ctx context.Context, date time.Time) (Session, error)
}

// MDSSource is the PriceSource backed by market-data-service's Go SDK.
type MDSSource struct {
	client    *marketdata.Client
	chunkSize int
}

// Option configures an MDSSource.
type Option func(*MDSSource)

// WithChunkSize sets how many symbols are sent per batch request. Values <= 0
// leave the default (100) in place.
func WithChunkSize(n int) Option {
	return func(s *MDSSource) {
		if n > 0 {
			s.chunkSize = n
		}
	}
}

// NewMDSSource returns a market-data-service price source targeting baseURL
// (MARKETDATA_URL). An empty baseURL uses the SDK's default
// (http://localhost:8001).
func NewMDSSource(baseURL string, opts ...Option) *MDSSource {
	s := &MDSSource{
		client:    marketdata.NewClient(baseURL),
		chunkSize: defaultChunkSize,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

var _ PriceSource = (*MDSSource)(nil)

// DailyBars fetches raw daily closes for symbols between from and to
// (inclusive). from and to are date markers: they are formatted as
// YYYY-MM-DD in their own Location (the SDK sends that string), so pass
// UTC-midnight or NY-midnight date values (e.g. parsed from a core.Date),
// not arbitrary instants — a UTC instant at 00:00–04:59Z formats as the
// next calendar day. Symbols are trimmed, uppercased, de-duplicated preserving
// order, and empty strings dropped; with no symbols left it returns empty
// maps and a nil error. Symbols are requested in batches of the configured
// chunk size.
//
// The returned map contains one entry per symbol served (including symbols
// with no bars in the window), with bars sorted by TradeDate ascending. The
// error map holds per-symbol upstream failures. Any failed batch request
// fails the whole call and returns nil maps.
func (s *MDSSource) DailyBars(ctx context.Context, symbols []string, from, to time.Time) (map[string][]Bar, map[string]error, error) {
	normalized := normalizeSymbols(symbols)
	bars := make(map[string][]Bar, len(normalized))
	errs := make(map[string]error)
	if len(normalized) == 0 {
		return bars, errs, nil
	}

	for start := 0; start < len(normalized); start += s.chunkSize {
		end := start + s.chunkSize
		if end > len(normalized) {
			end = len(normalized)
		}
		chunk := normalized[start:end]

		// Unadjusted requests the raw closes: dividends are entered as ledger
		// cash flows, and back-adjusted prices would double-count them.
		resp, err := s.client.GetBarsBatchWithOptions(ctx, chunk, from, to, marketdata.BarsOptions{Unadjusted: true})
		if err != nil {
			return nil, nil, fmt.Errorf("marketdata: batch bars (%d symbols): %w", len(chunk), err)
		}
		if err := collectBatch(resp, bars, errs); err != nil {
			return nil, nil, err
		}
	}
	return bars, errs, nil
}

func collectBatch(resp *marketdata.BatchBarsResponse, out map[string][]Bar, errs map[string]error) error {
	for _, r := range resp.Results {
		if r.Truncated {
			// The window reaches into more than one issuer's history; only the
			// served segment's bars are returned. v1 logs it and does not
			// handle symbol reuse specially.
			slog.Default().Warn("marketdata: bars truncated at symbol-era boundary",
				"symbol", r.Ticker, "from", r.From, "to", r.To)
		}
		bars := make([]Bar, 0, len(r.Bars))
		for _, b := range r.Bars {
			closePrice, err := floatToDecimal(b.Close)
			if err != nil {
				return fmt.Errorf("marketdata: symbol %s: %w", r.Ticker, err)
			}
			bars = append(bars, Bar{
				// Daily bars carry NY-midnight epoch ms; the trade date is the
				// America/New_York calendar day.
				TradeDate: core.Date(time.UnixMilli(b.Timestamp).In(newYork()).Format(core.DateLayout)),
				Close:     closePrice,
				Source:    b.Source,
			})
		}
		sort.SliceStable(bars, func(i, j int) bool {
			return bars[i].TradeDate < bars[j].TradeDate
		})
		out[r.Ticker] = bars
	}
	for _, e := range resp.Errors {
		errs[e.Ticker] = fmt.Errorf("market data service returned status %d: %s", e.StatusCode, e.Detail)
	}
	return nil
}

// Session fetches the exchange session for the calendar date carried by date.
// date is a date marker formatted as YYYY-MM-DD in its own Location (the SDK
// sends that string), so pass UTC-midnight or NY-midnight date values parsed
// from a core.Date, not an arbitrary instant — a UTC instant at 00:00–04:59Z
// formats as the next calendar day while New York is still on the previous
// evening. Session.Date is the day the service actually answered for.
// Calendar failures and malformed responses return an error. A non-trading
// day has IsTradingDay false and SessionCloseUTC nil.
func (s *MDSSource) Session(ctx context.Context, date time.Time) (Session, error) {
	cal, err := s.client.GetMarketCalendar(ctx, date)
	if err != nil {
		return Session{}, fmt.Errorf("marketdata: market calendar: %w", err)
	}
	sess := Session{
		Date:         core.Date(cal.DateOnly()),
		Status:       cal.Status,
		IsTradingDay: cal.IsTradingDay,
		IsEarlyClose: cal.IsEarlyClose,
	}
	if !cal.IsTradingDay {
		return sess, nil
	}
	if cal.Close == nil {
		return Session{}, fmt.Errorf("marketdata: market calendar for %s: trading day has no close", sess.Date)
	}
	// market-data-service emits session times as RFC3339 with the US/Eastern
	// offset (e.g. "2025-11-28T13:00:00-05:00"), so parsing yields the true
	// UTC instant with the correct EST/EDT offset baked in.
	closeTime, err := time.Parse(time.RFC3339, *cal.Close)
	if err != nil {
		return Session{}, fmt.Errorf("marketdata: market calendar for %s: invalid close %q: %w", sess.Date, *cal.Close, err)
	}
	closeUTC := closeTime.UTC()
	sess.SessionCloseUTC = &closeUTC
	return sess, nil
}

func normalizeSymbols(symbols []string) []string {
	seen := make(map[string]struct{}, len(symbols))
	out := make([]string, 0, len(symbols))
	for _, raw := range symbols {
		symbol := strings.ToUpper(strings.TrimSpace(raw))
		if symbol == "" {
			continue
		}
		if _, ok := seen[symbol]; ok {
			continue
		}
		seen[symbol] = struct{}{}
		out = append(out, symbol)
	}
	return out
}

// floatToDecimal converts an SDK float64 price into an exact decimal. With
// precision -1 FormatFloat emits the shortest decimal string that round-trips
// to the same float64, so JSON 123.45 (float64 123.45) converts to decimal
// 123.45 without binary-float noise such as 123.44999999999999.
func floatToDecimal(v float64) (decimal.Decimal, error) {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	d, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Decimal{}, fmt.Errorf("invalid close %s: %w", s, err)
	}
	return d, nil
}

var (
	newYorkOnce sync.Once
	newYorkLoc  *time.Location
)

// newYork returns America/New_York. time/tzdata is embedded in this package so
// the location resolves even in containers without a system tz database; UTC
// is a defensive DST-independent fallback that should be unreachable.
func newYork() *time.Location {
	newYorkOnce.Do(func() {
		loc, err := time.LoadLocation("America/New_York")
		if err != nil {
			loc = time.UTC
		}
		newYorkLoc = loc
	})
	return newYorkLoc
}
