package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// Pinger is the readiness check dependency; *sql.DB satisfies it.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// LastSessionProvider supplies the expected live valuation horizon (the last
// completed trading session) for the tracker stale-data indicator. It is
// optional: when nil, or when the call fails (for example market-data is
// unavailable), expected_last_session is null and the detail/list request
// still succeeds; stale then reflects recompute_pending only.
// *services.ValuationService satisfies it.
type LastSessionProvider interface {
	LastCompletedSession(ctx context.Context) (core.Date, error)
}

// Deps are the router's dependencies. Service, Analytics and Idempotency are
// required; Logger defaults to slog.Default; DB may be nil in tests that do
// not exercise /readyz (which then responds 503).
type Deps struct {
	Service     *services.LedgerService
	Analytics   *services.AnalyticsService
	LastSession LastSessionProvider
	DB          Pinger
	Logger      *slog.Logger
	Idempotency middleware.IdempotencyStore
}

type handler struct {
	svc         *services.LedgerService
	analytics   *services.AnalyticsService
	lastSession LastSessionProvider
	db          Pinger
	logger      *slog.Logger
}

// NewRouter builds the full API handler chain:
//
//	RequestID → Actor → Idempotency → RequestLogging → mux
//
// with all /api/v1 routes plus /healthz and /readyz. It panics if a required
// dependency is nil.
func NewRouter(deps Deps) http.Handler {
	if deps.Service == nil {
		panic("api: nil LedgerService")
	}
	if deps.Idempotency == nil {
		panic("api: nil IdempotencyStore")
	}
	if deps.Analytics == nil {
		panic("api: nil AnalyticsService")
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	h := &handler{
		svc:         deps.Service,
		analytics:   deps.Analytics,
		lastSession: deps.LastSession,
		db:          deps.DB,
		logger:      logger,
	}
	mux := http.NewServeMux()
	h.register(mux)

	var chain http.Handler = mux
	chain = middleware.RequestLogging(logger)(chain)
	chain = middleware.NewIdempotencyMiddleware(deps.Idempotency,
		middleware.WithIdempotencyLogger(logger))(chain)
	chain = middleware.Actor(chain)
	chain = middleware.RequestID(chain)
	return chain
}

func (h *handler) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.HandleFunc("GET /readyz", h.readyz)

	mux.HandleFunc("PUT /api/v1/trackers/{key}", h.upsertTracker)
	mux.HandleFunc("GET /api/v1/trackers", h.listTrackers)
	mux.HandleFunc("GET /api/v1/trackers/{id}", h.getTracker)
	mux.HandleFunc("PATCH /api/v1/trackers/{id}", h.patchTracker)

	mux.HandleFunc("POST /api/v1/trackers/{id}/cash-flows", h.createCashFlow)
	mux.HandleFunc("GET /api/v1/trackers/{id}/cash-flows", h.listCashFlows)
	mux.HandleFunc("PATCH /api/v1/cash-flows/{id}", h.patchCashFlow)
	mux.HandleFunc("DELETE /api/v1/cash-flows/{id}", h.deleteCashFlow)

	mux.HandleFunc("POST /api/v1/trackers/{id}/entries", h.createEntry)
	mux.HandleFunc("GET /api/v1/trackers/{id}/entries", h.listEntries)
	mux.HandleFunc("GET /api/v1/entries/{id}", h.getEntry)
	mux.HandleFunc("PATCH /api/v1/entries/{id}", h.patchEntry)
	mux.HandleFunc("DELETE /api/v1/entries/{id}", h.deleteEntry)

	mux.HandleFunc("POST /api/v1/trackers/{id}/exits", h.createExit)
	mux.HandleFunc("GET /api/v1/exits/{id}", h.getExit)
	mux.HandleFunc("PATCH /api/v1/exits/{id}", h.patchExit)
	mux.HandleFunc("DELETE /api/v1/exits/{id}", h.deleteExit)

	mux.HandleFunc("GET /api/v1/trackers/{id}/positions", h.positions)
	mux.HandleFunc("GET /api/v1/trackers/{id}/trades", h.trades)
	mux.HandleFunc("GET /api/v1/trackers/{id}/equity", h.equity)
	mux.HandleFunc("GET /api/v1/trackers/{id}/stats", h.stats)
	mux.HandleFunc("GET /api/v1/overview", h.overview)

	mux.HandleFunc("GET /api/v1/audit", h.listAudit)

	// Catch-all so unknown routes return the JSON error envelope.
	mux.HandleFunc("/", h.notFound)
}

// --- health ---

func (h *handler) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *handler) readyz(w http.ResponseWriter, r *http.Request) {
	if h.db == nil {
		writeErrorEnvelope(w, http.StatusServiceUnavailable, "not_ready", "database is not configured", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.db.PingContext(ctx); err != nil {
		h.logger.WarnContext(r.Context(), "readiness ping failed",
			"request_id", middleware.RequestIDFromContext(r.Context()), "err", err)
		writeErrorEnvelope(w, http.StatusServiceUnavailable, "not_ready", "database is unavailable", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (h *handler) notFound(w http.ResponseWriter, r *http.Request) {
	writeErrorEnvelope(w, http.StatusNotFound, "not_found", "route not found", nil)
}

// --- trackers ---

// lastSessionCache resolves the expected session at most once per request,
// and only when the request includes a live, non-archived tracker.
type lastSessionCache struct {
	resolved bool
	date     *core.Date
}

// expectedLastSessionFor returns the expected live session for t. Backtest
// trackers are valued to ended_at and archived trackers are frozen (the daily
// job skips them), so comparing them to the latest session would report stale
// forever; those trackers get nil and stale reflects recompute_pending only.
// Provider failures are non-fatal (logged, nil returned) so detail/list keeps
// working when market-data is down.
//
// A live tracker that has not started yet (started_at after the last completed
// session) has last_valued_date == null and therefore reports stale=true until
// its first valuation; this accepted simplification is safe because clients
// can compare started_at against expected_last_session.
func (h *handler) expectedLastSessionFor(ctx context.Context, t core.Tracker, cache *lastSessionCache) *core.Date {
	if h.lastSession == nil || t.Mode != core.ModeLive || t.Archived {
		return nil
	}
	if !cache.resolved {
		cache.resolved = true
		d, err := h.lastSession.LastCompletedSession(ctx)
		if err != nil {
			h.logger.WarnContext(ctx, "expected last session unavailable",
				"request_id", middleware.RequestIDFromContext(ctx), "err", err)
		} else if d.Valid() {
			cache.date = &d
		}
	}
	return cache.date
}

// trackerDetail builds the tracker detail response from metadata plus the
// analytics summary (latest tracker_daily row, TWR, open lots, realized PnL,
// win rate). Without daily rows cash, equity and TWR are null, never 0.
func (h *handler) trackerDetail(ctx context.Context, t core.Tracker) (trackerDetailJSON, error) {
	summary, err := h.analytics.TrackerSummary(ctx, t)
	if err != nil {
		return trackerDetailJSON{}, err
	}
	var cache lastSessionCache
	expected := h.expectedLastSessionFor(ctx, t, &cache)
	return trackerDetailJSON{
		trackerJSON: toTrackerJSON(t, summary.LatestDate, expected),
		Cash:        moneyPtr(summary.LatestCash),
		Equity:      moneyPtr(summary.LatestEquity),
		TWR:         returnPtr(summary.TWR),
		OpenLots:    summary.OpenLots,
		RealizedPnL: core.MoneyJSON(summary.RealizedPnL),
		WinRate:     returnPtr(summary.WinRate),
	}, nil
}

func (h *handler) upsertTracker(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	body, err := decodeBody(w, r, trackerUpsertFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	in, err := parseTrackerUpsert(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	tr, created, err := h.svc.UpsertTracker(r.Context(), key, in, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	detail, err := h.trackerDetail(r.Context(), *tr)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, detail)
}

func (h *handler) listTrackers(w http.ResponseWriter, r *http.Request) {
	filter := services.TrackerFilter{}
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get("mode")); raw != "" {
		m := core.Mode(strings.ToLower(raw))
		if !m.Valid() {
			h.writeError(w, r, fieldError("mode", "mode must be live or backtest"))
			return
		}
		filter.Mode = &m
	}
	if raw := strings.TrimSpace(q.Get("archived")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			h.writeError(w, r, fieldError("archived", "archived must be true or false"))
			return
		}
		filter.Archived = &b
	}
	trackers, err := h.svc.ListTrackers(r.Context(), filter)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	var sessionCache lastSessionCache
	out := make([]trackerSummaryJSON, 0, len(trackers))
	for _, t := range trackers {
		summary, err := h.analytics.TrackerSummary(r.Context(), t)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		out = append(out, trackerSummaryFromAnalytics(summary, h.expectedLastSessionFor(r.Context(), t, &sessionCache)))
	}
	writeJSON(w, http.StatusOK, trackersListJSON{Trackers: out})
}

// trackerSummaryFromAnalytics converts an analytics TrackerSummary to the list
// wire shape.
func trackerSummaryFromAnalytics(s services.TrackerSummary, expected *core.Date) trackerSummaryJSON {
	return trackerSummaryJSON{
		trackerJSON: toTrackerJSON(s.Tracker, s.LatestDate, expected),
		Equity:      moneyPtr(s.LatestEquity),
		TWR:         returnPtr(s.TWR),
		OpenLots:    s.OpenLots,
		RealizedPnL: core.MoneyJSON(s.RealizedPnL),
		WinRate:     returnPtr(s.WinRate),
	}
}

func (h *handler) getTracker(w http.ResponseWriter, r *http.Request) {
	t, err := h.svc.GetTracker(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	detail, err := h.trackerDetail(r.Context(), *t)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (h *handler) patchTracker(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBody(w, r, trackerPatchFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	patch, err := parseTrackerPatch(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	tr, err := h.svc.PatchTracker(r.Context(), r.PathValue("id"), patch, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	detail, err := h.trackerDetail(r.Context(), *tr)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// --- cash flows ---

func (h *handler) createCashFlow(w http.ResponseWriter, r *http.Request) {
	trackerID := r.PathValue("id")
	body, err := decodeBody(w, r, cashFlowCreateFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	in, err := parseCashFlowCreate(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	cf, created, err := h.svc.CreateCashFlow(r.Context(), trackerID, in, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, toCashFlowJSON(*cf))
}

func parseTimeQuery(r *http.Request, name string) (*time.Time, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}
	t, err := parseTimestamp(raw, name)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (h *handler) listCashFlows(w http.ResponseWriter, r *http.Request) {
	trackerID := r.PathValue("id")
	from, err := parseTimeQuery(r, "from")
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	to, err := parseTimeQuery(r, "to")
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	cfs, err := h.svc.ListCashFlows(r.Context(), trackerID, from, to)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cashFlowsListJSON{CashFlows: cashFlowsToJSON(cfs)})
}

func (h *handler) patchCashFlow(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBody(w, r, cashFlowPatchFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	patch, err := parseCashFlowPatch(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	cf, err := h.svc.PatchCashFlow(r.Context(), r.PathValue("id"), patch, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toCashFlowJSON(*cf))
}

func (h *handler) deleteCashFlow(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteCashFlow(r.Context(), r.PathValue("id"), middleware.ActorFromContext(r.Context())); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- entries ---

// mapEntryCreateError reports create-time SL/TP validation errors using the
// PRD request field names (stop_loss/take_profit) rather than the domain's
// initial_sl/initial_tp naming.
func mapEntryCreateError(err error) error {
	var ve *services.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	switch ve.Field {
	case "initial_sl":
		msg := strings.ReplaceAll(ve.Message, "stop loss", "stop_loss")
		return &services.ValidationError{Field: "stop_loss", Message: msg}
	case "initial_tp":
		msg := strings.ReplaceAll(ve.Message, "take profit", "take_profit")
		return &services.ValidationError{Field: "take_profit", Message: msg}
	}
	return err
}

func (h *handler) createEntry(w http.ResponseWriter, r *http.Request) {
	trackerID := r.PathValue("id")
	body, err := decodeBody(w, r, entryCreateFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	in, err := parseEntryCreate(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	entry, warnings, created, err := h.svc.CreateEntry(r.Context(), trackerID, in, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, mapEntryCreateError(err))
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, entryMutationJSON{
		entryJSON: toEntryJSON(*entry),
		Warnings:  warningsJSON(warnings),
	})
}

func (h *handler) listEntries(w http.ResponseWriter, r *http.Request) {
	trackerID := r.PathValue("id")
	filter, err := parseEntryFilter(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	entries, err := h.svc.ListEntries(r.Context(), trackerID, filter)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entriesListJSON{Entries: entriesToJSON(entries)})
}

func parseEntryFilter(r *http.Request) (services.EntryFilter, error) {
	var filter services.EntryFilter
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get("status")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			p := strings.ToUpper(strings.TrimSpace(part))
			if p == "" {
				continue
			}
			st := core.EntryStatus(p)
			if !st.Valid() {
				return filter, fieldError("status", "status must be OPEN, PARTIALLY_CLOSED or CLOSED")
			}
			filter.Statuses = append(filter.Statuses, st)
		}
	}
	if raw := strings.TrimSpace(q.Get("symbol")); raw != "" {
		filter.Symbol = raw
	}
	from, err := parseTimeQuery(r, "from")
	if err != nil {
		return filter, err
	}
	to, err := parseTimeQuery(r, "to")
	if err != nil {
		return filter, err
	}
	filter.From = from
	filter.To = to
	return filter, nil
}

func (h *handler) getEntry(w http.ResponseWriter, r *http.Request) {
	detail, err := h.svc.GetEntry(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toEntryDetailJSON(detail))
}

func (h *handler) patchEntry(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBody(w, r, entryPatchFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	patch, err := parseEntryPatch(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	entry, warnings, err := h.svc.PatchEntry(r.Context(), r.PathValue("id"), patch, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entryMutationJSON{
		entryJSON: toEntryJSON(*entry),
		Warnings:  warningsJSON(warnings),
	})
}

func (h *handler) deleteEntry(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteEntry(r.Context(), r.PathValue("id"), middleware.ActorFromContext(r.Context())); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- exits ---

func (h *handler) createExit(w http.ResponseWriter, r *http.Request) {
	trackerID := r.PathValue("id")
	body, err := decodeBody(w, r, exitCreateFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	in, err := parseExitCreate(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	allocations, created, err := h.svc.CreateExit(r.Context(), trackerID, in, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, exitsCreateJSON{
		Allocations: exitsToJSON(allocations),
		Created:     created,
	})
}

func (h *handler) getExit(w http.ResponseWriter, r *http.Request) {
	exit, err := h.svc.GetExit(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toExitJSON(*exit))
}

func (h *handler) patchExit(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBody(w, r, exitPatchFields...)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	patch, err := parseExitPatch(body)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	exit, err := h.svc.PatchExit(r.Context(), r.PathValue("id"), patch, middleware.ActorFromContext(r.Context()))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toExitJSON(*exit))
}

func (h *handler) deleteExit(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteExit(r.Context(), r.PathValue("id"), middleware.ActorFromContext(r.Context())); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- audit ---

func (h *handler) listAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rows, err := h.svc.GetAudit(r.Context(), services.AuditFilter{
		TrackerID:  strings.TrimSpace(q.Get("tracker_id")),
		EntityType: strings.TrimSpace(q.Get("entity_type")),
		EntityID:   strings.TrimSpace(q.Get("entity_id")),
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditListJSON{Audit: auditsToJSON(rows)})
}

// --- analytics reads ---

func (h *handler) positions(w http.ResponseWriter, r *http.Request) {
	positions, err := h.analytics.Positions(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, positionsListJSON{Positions: openPositionsToJSON(positions)})
}

func (h *handler) trades(w http.ResponseWriter, r *http.Request) {
	filter, err := parseTradeFilter(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	trades, err := h.analytics.Trades(r.Context(), r.PathValue("id"), filter)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tradesListJSON{Trades: tradesToJSON(trades)})
}

func (h *handler) equity(w http.ResponseWriter, r *http.Request) {
	rng, err := parseDateRangeQuery(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	series, err := h.analytics.Equity(r.Context(), r.PathValue("id"), rng)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, equitySeriesJSON{
		RangeReturnBasis: series.RangeReturnBasis,
		Rows:             equityRowsFromAligned(series.Rows, series.Points),
	})
}

func (h *handler) stats(w http.ResponseWriter, r *http.Request) {
	rng, err := parseDateRangeQuery(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	result, err := h.analytics.Stats(r.Context(), r.PathValue("id"), rng)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, statsJSON{
		Performance: toPerformanceJSON(result.Performance),
		TradeStats:  toTradeStatsJSON(result.TradeStats),
	})
}

func (h *handler) overview(w http.ResponseWriter, r *http.Request) {
	mode := core.ModeLive
	if raw := strings.TrimSpace(r.URL.Query().Get("mode")); raw != "" {
		mode = core.Mode(strings.ToLower(raw))
		if !mode.Valid() {
			h.writeError(w, r, fieldError("mode", "mode must be live or backtest"))
			return
		}
	}
	rng, err := parseDateRangeQuery(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	result, err := h.analytics.Overview(r.Context(), mode, rng)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	var sessionCache lastSessionCache
	trackers := make([]overviewTrackerJSON, 0, len(result.Trackers))
	for _, ot := range result.Trackers {
		expected := h.expectedLastSessionFor(r.Context(), ot.Tracker, &sessionCache)
		base := trackerSummaryFromAnalytics(ot.Summary, expected)
		status := overviewStatusActive
		if base.Stale {
			status = overviewStatusStale
		}
		trackers = append(trackers, overviewTrackerJSON{
			trackerSummaryJSON: base,
			Status:             status,
			Cash:               moneyPtr(ot.Summary.LatestCash),
		})
	}
	writeJSON(w, http.StatusOK, overviewJSON{
		Mode:          result.Mode,
		Performance:   toPerformanceJSON(result.Combined.Performance),
		TradeStats:    toTradeStatsJSON(result.Combined.TradeStats),
		OpenLots:      result.Combined.OpenLotCount,
		OpenPositions: openPositionsToJSON(result.Combined.OpenPositions),
		EquitySeries:  combinedEquityRowsJSON(result.Combined.CombinedRows, result.Range),
		Trackers:      trackers,
	})
}
