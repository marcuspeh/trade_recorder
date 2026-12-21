package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// Pinger is the readiness check dependency; *sql.DB satisfies it.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// DailyReader supplies a tracker's stored tracker_daily rows for list
// summaries and detail (ordered by trade_date ascending). It is optional:
// when nil, or when a tracker has no rows yet (valuation is M2), valuation
// fields degrade to null rather than 0.
type DailyReader interface {
	List(ctx context.Context, trackerID string) ([]core.DailyRow, error)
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

// SQLDailyReader adapts repositories.DailyRepo to DailyReader for production.
type SQLDailyReader struct {
	repo *repositories.DailyRepo
}

// NewSQLDailyReader returns a DailyReader backed by q (*sql.DB).
func NewSQLDailyReader(q repositories.Querier) *SQLDailyReader {
	return &SQLDailyReader{repo: repositories.NewDailyRepo(q)}
}

// List returns all tracker_daily rows for trackerID in trade_date order.
func (r *SQLDailyReader) List(ctx context.Context, trackerID string) ([]core.DailyRow, error) {
	return r.repo.List(ctx, trackerID, nil, nil)
}

// Deps are the router's dependencies. Service, Store and Idempotency are
// required; Logger defaults to slog.Default; Daily may be nil (no valuation
// rows yet); DB may be nil in tests that do not exercise /readyz (which then
// responds 503).
type Deps struct {
	Service     *services.LedgerService
	Store       services.Store
	Daily       DailyReader
	LastSession LastSessionProvider
	DB          Pinger
	Logger      *slog.Logger
	Idempotency middleware.IdempotencyStore
}

type handler struct {
	svc         *services.LedgerService
	store       services.Store
	daily       DailyReader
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
	if deps.Store == nil {
		panic("api: nil Store")
	}
	if deps.Idempotency == nil {
		panic("api: nil IdempotencyStore")
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	h := &handler{
		svc:         deps.Service,
		store:       deps.Store,
		daily:       deps.Daily,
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

func sortedDailyRows(rows []core.DailyRow) []core.DailyRow {
	if len(rows) < 2 {
		return rows
	}
	out := make([]core.DailyRow, len(rows))
	copy(out, rows)
	sort.SliceStable(out, func(i, j int) bool { return out[i].TradeDate < out[j].TradeDate })
	return out
}

func latestDailyRow(rows []core.DailyRow) *core.DailyRow {
	if len(rows) == 0 {
		return nil
	}
	row := rows[len(rows)-1]
	return &row
}

// chainDailyReturns derives cumulative TWR from stored tracker_daily rows by
// chaining daily_return: Π(1 + r) − 1, rounded to 12 dp. M2-07 replaces this
// provisional derivation with the analytics service; M1 only exposes it when
// daily rows exist.
func chainDailyReturns(rows []core.DailyRow) decimal.Decimal {
	one := decimal.NewFromInt(1)
	index := one
	for _, row := range rows {
		index = index.Mul(one.Add(row.DailyReturn))
	}
	return core.RoundReturn(index.Sub(one))
}

func (h *handler) dailyRows(ctx context.Context, trackerID string) ([]core.DailyRow, error) {
	if h.daily == nil {
		return nil, nil
	}
	rows, err := h.daily.List(ctx, trackerID)
	if err != nil {
		return nil, err
	}
	return sortedDailyRows(rows), nil
}

// trackerAggregates returns the open-lot count (entries with remaining
// quantity > 0) and the tracker's realized PnL aggregate (sum of active exit
// allocation PnLs) from the ledger store.
func (h *handler) trackerAggregates(ctx context.Context, trackerID string) (int, decimal.Decimal, error) {
	entries, err := h.store.ListEntriesByTracker(ctx, trackerID, services.EntryFilter{})
	if err != nil {
		return 0, decimal.Zero, err
	}
	openLots := 0
	realized := decimal.Zero
	for _, e := range entries {
		if e.RemainingQuantity.IsPositive() {
			openLots++
		}
		exits, err := h.store.ListActiveExitsByEntry(ctx, e.ID)
		if err != nil {
			return 0, decimal.Zero, err
		}
		for _, ex := range exits {
			realized = realized.Add(ex.RealizedPnL)
		}
	}
	return openLots, core.RoundMoney(realized), nil
}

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
// latest tracker_daily row when one exists. Without daily rows (M1 before
// valuation) cash and equity are null, never 0.
func (h *handler) trackerDetail(ctx context.Context, t core.Tracker) (trackerDetailJSON, error) {
	rows, err := h.dailyRows(ctx, t.ID)
	if err != nil {
		return trackerDetailJSON{}, err
	}
	var lastDate *core.Date
	var cash, equity *json.Number
	if last := latestDailyRow(rows); last != nil {
		d := last.TradeDate
		lastDate = &d
		c := core.MoneyJSON(last.Cash)
		cash = &c
		e := core.MoneyJSON(last.Equity)
		equity = &e
	}
	var cache lastSessionCache
	expected := h.expectedLastSessionFor(ctx, t, &cache)
	return trackerDetailJSON{
		trackerJSON: toTrackerJSON(t, lastDate, expected),
		Cash:        cash,
		Equity:      equity,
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
		rows, err := h.dailyRows(r.Context(), t.ID)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		var lastDate *core.Date
		var equity, twr *json.Number
		if last := latestDailyRow(rows); last != nil {
			d := last.TradeDate
			lastDate = &d
			eq := core.MoneyJSON(last.Equity)
			equity = &eq
			n := core.ReturnJSON(chainDailyReturns(rows))
			twr = &n
		}
		openLots, realized, err := h.trackerAggregates(r.Context(), t.ID)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		out = append(out, trackerSummaryJSON{
			trackerJSON: toTrackerJSON(t, lastDate, h.expectedLastSessionFor(r.Context(), t, &sessionCache)),
			Equity:      equity,
			TWR:         twr,
			OpenLots:    openLots,
			RealizedPnL: core.MoneyJSON(realized),
		})
	}
	writeJSON(w, http.StatusOK, trackersListJSON{Trackers: out})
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
