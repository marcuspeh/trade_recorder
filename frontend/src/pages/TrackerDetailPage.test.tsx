import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactElement } from "react";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type {
  AuditEntry,
  CashFlow,
  EquityRow,
  OpenPosition,
  PerformanceMetrics,
  StatsResponse,
  Trade,
  TrackerDetail,
  TradeStats,
} from "../api/types";
import {
  installMockApiAdapter,
  mockRequests,
  restoreMockApiAdapter,
  setMockApiResponder,
} from "../test/mockAxios";
import { TrackerDetailPage } from "./TrackerDetailPage";

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
      mutations: { retry: false },
    },
  });
}

function LocationProbe(): ReactElement {
  const location = useLocation();
  return (
    <div data-testid="location">
      {location.pathname}
      {location.search}
    </div>
  );
}

function renderPage(entry = "/trackers/t1"): void {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route
            path="/trackers/:id"
            element={
              <>
                <TrackerDetailPage />
                <LocationProbe />
              </>
            }
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function makePerformance(
  overrides: Partial<PerformanceMetrics> = {},
): PerformanceMetrics {
  return {
    starting_value: 100000,
    ending_value: 125000,
    net_deposits: 10000,
    trading_days: 20,
    total_return: 0.25,
    range_return_basis: "full_history",
    cagr: 0.5,
    volatility: 0.1,
    sharpe: 1.2,
    sortino: 1.5,
    max_drawdown: 0.1,
    max_drawdown_peak_date: "2026-01-10",
    max_drawdown_trough_date: "2026-01-12",
    monthly_returns: [],
    exposure: 0.5,
    avg_fraction_invested: 0.4,
    ...overrides,
  };
}

function makeTradeStats(overrides: Partial<TradeStats> = {}): TradeStats {
  return {
    total_trades: 10,
    wins: 6,
    losses: 3,
    scratches: 1,
    win_rate: 0.6,
    gross_profit: 8000,
    gross_loss: -3000,
    net_realized_pnl: 5000,
    profit_factor: 2.5,
    average_win: 1333.33,
    average_loss: -1000,
    payoff_ratio: 1.33,
    expectancy: 500,
    expectancy_r: 0.5,
    average_realized_r: 0.5,
    average_planned_rr: 2,
    r_distribution: {
      below_neg_2: 0,
      neg_2_to_neg_1: 1,
      neg_1_to_0: 2,
      zero_to_1: 2,
      one_to_2: 3,
      two_to_3: 1,
      three_and_up: 1,
    },
    max_consecutive_wins: 2,
    max_consecutive_losses: 1,
    average_holding_duration_seconds: 3600,
    long: { count: 6, win_rate: 0.6666, net_pnl: 3500 },
    short: { count: 4, win_rate: 0.5, net_pnl: 1500 },
    exit_reasons: {
      SL: { count: 3, net_pnl: -3000 },
      TP: { count: 5, net_pnl: 8000 },
      MANUAL: { count: 1, net_pnl: 0 },
      UNKNOWN: { count: 1, net_pnl: 0 },
    },
    ...overrides,
  };
}

function makeStats(overrides: Partial<StatsResponse> = {}): StatsResponse {
  return {
    performance: makePerformance(),
    trade_stats: makeTradeStats(),
    ...overrides,
  };
}

function makeEquityRow(overrides: Partial<EquityRow> = {}): EquityRow {
  return {
    trade_date: "2026-01-02",
    cash: 100000,
    positions_value: 0,
    equity: 100000,
    external_flow: 0,
    daily_return: 0,
    cumulative_twr: 0,
    drawdown: 0,
    flags: [],
    ...overrides,
  };
}

function makeTrackerDetail(
  overrides: Partial<TrackerDetail> = {},
): TrackerDetail {
  return {
    id: "t1",
    key: "alpha",
    mode: "live",
    name: "Alpha Momentum",
    strategy_name: "momentum",
    run_id: "run-42",
    broker_account: "IBKR-U123",
    base_currency: "USD",
    started_at: "2026-01-02T14:30:00Z",
    ended_at: null,
    meta: { params: { lookback: 20 }, enabled: true },
    notes: "Watch CPI prints.",
    tags: ["momentum", "swing"],
    archived: false,
    recompute_pending: false,
    last_valued_date: "2026-01-08",
    expected_last_session: "2026-01-08",
    stale: false,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-08T21:30:00Z",
    last_seen_at: "2026-01-08T21:30:00Z",
    cash: 50000,
    equity: 125000,
    twr: 0.25,
    open_lots: 1,
    realized_pnl: 5000,
    win_rate: 0.6,
    ...overrides,
  };
}

function makeOpenPosition(
  overrides: Partial<OpenPosition> = {},
): OpenPosition {
  return {
    entry_id: "e1",
    tracker_id: "t1",
    symbol: "AAPL",
    side: "LONG",
    status: "PARTIALLY_CLOSED",
    quantity: 10,
    remaining_quantity: 6,
    entry_price: 100.5,
    entry_time: "2026-01-02T15:00:00Z",
    commission: 1,
    initial_sl: 90,
    initial_tp: 120,
    current_sl: 95,
    current_tp: 120,
    source: "manual",
    notes: null,
    tags: [],
    mark: 110,
    mark_date: "2026-01-09",
    mark_as_of: "2026-01-09T21:00:00Z",
    unrealized_pnl: 57,
    unrealized_r: 1.5,
    planned_rr: 2,
    current_rr: 1.8,
    distance_to_sl: 15,
    distance_to_sl_pct: 13.636364,
    distance_to_tp: 10,
    distance_to_tp_pct: 9.090909,
    warnings: [],
    ...overrides,
  };
}

function makeTrade(overrides: Partial<Trade> = {}): Trade {
  return {
    entry_id: "e1",
    tracker_id: "t1",
    external_id: null,
    order_ref: null,
    symbol: "AAPL",
    side: "LONG",
    status: "CLOSED",
    kind: "closed",
    quantity: 10,
    remaining_quantity: 0,
    entry_price: 100,
    entry_time: "2026-01-02T15:00:00Z",
    entry_commission: 1,
    exit_commission: 2,
    total_commission: 3,
    initial_sl: 90,
    initial_tp: 120,
    current_sl: 95,
    current_tp: 120,
    source: "manual",
    notes: null,
    tags: [],
    exits: [],
    history: [],
    realized_pnl: 500,
    realized_r: 2.5,
    planned_rr: 3,
    close_time: "2026-01-05T21:00:00Z",
    close_date: "2026-01-05",
    holding_duration_seconds: 183300,
    ...overrides,
  };
}

function makeAuditEntry(overrides: Partial<AuditEntry> = {}): AuditEntry {
  return {
    id: "audit-1",
    tracker_id: "t1",
    entity_type: "entry",
    entity_id: "e1",
    action: "CREATE",
    before: null,
    after: { id: "e1", symbol: "MSFT", quantity: 5 },
    at: "2026-01-05T14:30:00Z",
    actor: "framework",
    ...overrides,
  };
}

interface TrackerApiOptions {
  tracker?: TrackerDetail;
  positions?: OpenPosition[];
  equity?: EquityRow[];
  stats?: StatsResponse;
  trades?: Trade[];
  cashFlows?: CashFlow[];
  audit?: AuditEntry[];
}

function analyticsResponse(
  url: string,
  options: TrackerApiOptions,
): { data: unknown } {
  const path = url.split("?")[0];
  if (path === "/v1/trackers/t1/positions") {
    return { data: { positions: options.positions ?? [] } };
  }
  if (path === "/v1/trackers/t1/equity") {
    return {
      data: {
        range_return_basis: "full_history",
        rows: options.equity ?? [],
      },
    };
  }
  if (path === "/v1/trackers/t1/stats") {
    return { data: options.stats ?? makeStats() };
  }
  if (path === "/v1/trackers/t1/trades") {
    return { data: { trades: options.trades ?? [] } };
  }
  if (path === "/v1/trackers/t1/cash-flows") {
    return { data: { cash_flows: options.cashFlows ?? [] } };
  }
  if (path === "/v1/audit") {
    return { data: { audit: options.audit ?? [] } };
  }
  return { data: {} };
}

function installTrackerApi(options: TrackerApiOptions = {}): void {
  const tracker = options.tracker ?? makeTrackerDetail();
  installMockApiAdapter((config) => {
    const url = config.url ?? "";
    if (url === "/v1/trackers/t1") {
      return { data: tracker };
    }
    return analyticsResponse(url, options);
  });
}

function metricCard(label: string): HTMLElement {
  const metrics = screen.getByRole("region", { name: "Performance metrics" });
  const labelElement = within(metrics).getByText(label, { selector: "dt" });
  return labelElement.parentElement as HTMLElement;
}

describe("TrackerDetailPage", () => {
  beforeEach(() => {
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("renders header metadata, notes, tags, framework meta and back link", async () => {
    const tracker = makeTrackerDetail({
      ended_at: "2026-02-01T21:00:00Z",
    });
    installTrackerApi({ tracker });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });

    const back = screen.getByRole("link", { name: "Back to overview" });
    expect(back).toHaveAttribute("href", "/");
    expect(back.className).toContain("min-h-10");

    // Mode and active status badges.
    expect(screen.getByText("Live")).toBeInTheDocument();
    expect(screen.getByText("Active")).toBeInTheDocument();
    expect(screen.queryByText("Archived")).not.toBeInTheDocument();
    expect(screen.queryByText("Stale")).not.toBeInTheDocument();

    // Metadata fields and NY-formatted timestamps.
    expect(screen.getByText("Key")).toBeInTheDocument();
    expect(screen.getByText("alpha")).toBeInTheDocument();
    expect(screen.getByText("Strategy")).toBeInTheDocument();
    expect(screen.getByText("Strategy").parentElement).toHaveTextContent(
      "momentum",
    );
    expect(screen.getByText("Run ID")).toBeInTheDocument();
    expect(screen.getByText("run-42")).toBeInTheDocument();
    expect(screen.getByText("Broker account")).toBeInTheDocument();
    expect(screen.getByText("IBKR-U123")).toBeInTheDocument();
    expect(screen.getByText("Started")).toBeInTheDocument();
    expect(screen.getAllByText("Jan 2, 2026, 9:30 AM ET").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("Ended")).toBeInTheDocument();
    expect(screen.getByText("Feb 1, 2026, 4:00 PM ET")).toBeInTheDocument();
    expect(screen.getByText("Base currency")).toBeInTheDocument();
    expect(screen.getByText("USD")).toBeInTheDocument();

    const notes = screen.getByRole("region", { name: "Notes" });
    expect(notes).toHaveTextContent("Watch CPI prints.");
    const tags = screen.getByRole("region", { name: "Tags" });
    const tagList = within(tags).getByRole("list", { name: "Tag list" });
    expect(within(tagList).getByText("momentum")).toBeInTheDocument();
    expect(within(tagList).getByText("swing")).toBeInTheDocument();

    const details = screen
      .getByText("Framework metadata")
      .closest("details") as HTMLElement;
    expect(details.querySelector("pre")?.textContent).toBe(
      JSON.stringify(tracker.meta, null, 2),
    );

    expect(screen.getByRole("button", { name: "Archive" })).toBeInTheDocument();

    // Default tab is positions and loads its analytics + positions queries.
    await waitFor(() => {
      const urls = mockRequests.map((request) => request.url);
      expect(urls).toContain("/v1/trackers/t1/positions");
      expect(urls).toContain("/v1/trackers/t1/equity");
      expect(urls).toContain("/v1/trackers/t1/stats");
    });
  });

  it("renders null header fields safely", async () => {
    installTrackerApi({
      tracker: makeTrackerDetail({
        strategy_name: null,
        run_id: null,
        broker_account: null,
        meta: null,
        notes: null,
        tags: [],
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    expect(screen.getAllByText("—").length).toBeGreaterThanOrEqual(3);
    expect(screen.getByText("No notes.")).toBeInTheDocument();
    expect(screen.getByText("No tags.")).toBeInTheDocument();
    expect(screen.getByText("No framework metadata.")).toBeInTheDocument();
    expect(
      screen.getByText("Framework metadata").closest("details")?.querySelector("pre"),
    ).toBeNull();
  });

  it("shows stale banner and badge when last_valued_date is behind expected_last_session", async () => {
    installTrackerApi({
      tracker: makeTrackerDetail({
        last_valued_date: "2026-01-05",
        expected_last_session: "2026-01-08",
        stale: true,
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    const title = await screen.findByText("Stale data");
    const banner = title.closest('[role="status"]') as HTMLElement;
    expect(banner).toHaveTextContent("behind the expected session");
    expect(banner).toHaveTextContent("last valued 2026-01-05");
    expect(banner).toHaveTextContent("expected 2026-01-08");
    expect(screen.getByText("Stale")).toBeInTheDocument();
    expect(screen.queryByText("Recompute pending")).not.toBeInTheDocument();
  });

  it("shows stale banner and badge when recompute_pending is true", async () => {
    installTrackerApi({
      tracker: makeTrackerDetail({
        recompute_pending: true,
        stale: true,
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    const title = await screen.findByText("Stale data");
    const banner = title.closest('[role="status"]') as HTMLElement;
    expect(banner).toHaveTextContent("recompute is pending");
    expect(banner).not.toHaveTextContent("behind the expected session");
    expect(screen.getByText("Recompute pending")).toBeInTheDocument();
    // Backend stale is true whenever recompute_pending is true.
    expect(screen.getByText("Stale")).toBeInTheDocument();
  });

  it("shows stale banner and badge for a backend-stale not-yet-started live tracker", async () => {
    installTrackerApi({
      tracker: makeTrackerDetail({
        started_at: "2026-01-10T14:30:00Z",
        last_valued_date: null,
        expected_last_session: "2026-01-08",
        recompute_pending: false,
        stale: true,
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    const title = await screen.findByText("Stale data");
    const banner = title.closest('[role="status"]') as HTMLElement;
    expect(banner).toHaveTextContent("marked stale");
    expect(banner).not.toHaveTextContent("behind the expected session");
    expect(banner).not.toHaveTextContent("recompute is pending");
    expect(screen.getByText("Stale")).toBeInTheDocument();
    expect(screen.queryByText("Recompute pending")).not.toBeInTheDocument();
    expect(screen.queryByText("Active")).not.toBeInTheDocument();
  });

  it("shows generic stale banner when backend marks stale without derived reason", async () => {
    installTrackerApi({
      tracker: makeTrackerDetail({
        expected_last_session: null,
        recompute_pending: false,
        stale: true,
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    const title = await screen.findByText("Stale data");
    const banner = title.closest('[role="status"]') as HTMLElement;
    expect(banner).toHaveTextContent("marked stale");
    expect(banner).not.toHaveTextContent("behind the expected session");
    expect(screen.getByText("Stale")).toBeInTheDocument();
  });

  it("does not show stale indicators when current or expected_last_session is null", async () => {
    installTrackerApi({
      tracker: makeTrackerDetail({
        expected_last_session: null,
        stale: false,
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    expect(screen.queryByText("Stale data")).not.toBeInTheDocument();
    expect(screen.queryByText("Stale")).not.toBeInTheDocument();
    expect(screen.getByText("Active")).toBeInTheDocument();
  });

  it("toggles archive via PATCH and updates the header after invalidation", async () => {
    let current = makeTrackerDetail();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      const method = (config.method ?? "get").toLowerCase();
      if (url === "/v1/trackers/t1" && method === "patch") {
        const body = JSON.parse(String(config.data)) as Record<string, unknown>;
        patchBodies.push(body);
        current = { ...current, ...body };
        return { data: current };
      }
      if (url === "/v1/trackers/t1") {
        return { data: current };
      }
      return analyticsResponse(url, {});
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    fireEvent.click(screen.getByRole("button", { name: "Archive" }));

    await screen.findByRole("button", { name: "Unarchive" });
    expect(patchBodies).toEqual([{ archived: true }]);
    expect(screen.getByText("Archived")).toBeInTheDocument();
    expect(screen.queryByText("Active")).not.toBeInTheDocument();

    const patchRequest = mockRequests.find(
      (request) => request.method?.toLowerCase() === "patch",
    );
    expect(patchRequest?.url).toBe("/v1/trackers/t1");

    fireEvent.click(screen.getByRole("button", { name: "Unarchive" }));
    await screen.findByRole("button", { name: "Archive" });
    expect(patchBodies).toEqual([{ archived: true }, { archived: false }]);
    await waitFor(() => {
      expect(screen.queryByText("Archived")).not.toBeInTheDocument();
    });
    expect(screen.getByText("Active")).toBeInTheDocument();
  });

  it("shows an error banner when the archive mutation fails", async () => {
    const tracker = makeTrackerDetail();
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      const method = (config.method ?? "get").toLowerCase();
      if (url === "/v1/trackers/t1" && method === "patch") {
        return {
          status: 500,
          data: { error: "internal_error", message: "Archive failed" },
        };
      }
      if (url === "/v1/trackers/t1") return { data: tracker };
      return analyticsResponse(url, {});
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    fireEvent.click(screen.getByRole("button", { name: "Archive" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Archive failed");
    const button = screen.getByRole("button", { name: "Archive" });
    expect(button).not.toBeDisabled();
    expect(screen.queryByRole("button", { name: "Unarchive" })).not.toBeInTheDocument();
    expect(screen.queryByText("Archived")).not.toBeInTheDocument();
  });

  it("renders positions table fields, distances, PnL/R, R:R and warnings", async () => {
    const aapl = makeOpenPosition({
      warnings: ["SL_ABOVE_ENTRY"],
    });
    const tsla = makeOpenPosition({
      entry_id: "e2",
      symbol: "TSLA",
      side: "SHORT",
      status: "OPEN",
      quantity: 5,
      remaining_quantity: 5,
      entry_price: 250,
      entry_time: "2026-01-03T14:30:00Z",
      mark: null,
      mark_date: null,
      mark_as_of: null,
      current_sl: null,
      current_tp: null,
      unrealized_pnl: null,
      unrealized_r: null,
      planned_rr: null,
      current_rr: null,
      distance_to_sl: null,
      distance_to_sl_pct: null,
      distance_to_tp: null,
      distance_to_tp_pct: null,
      warnings: ["MISSING_MARK"],
    });
    installTrackerApi({ positions: [aapl, tsla] });
    renderPage();

    const table = await screen.findByRole("table", {
      name: "Open positions",
    });
    const aaplRow = within(table).getByText("AAPL").closest("tr") as HTMLElement;
    expect(within(aaplRow).getByText("Long")).toBeInTheDocument();
    expect(within(aaplRow).getByText("Partially closed")).toBeInTheDocument();
    expect(within(aaplRow).getByText("6 / 10")).toBeInTheDocument();
    expect(within(aaplRow).getByText("$100.50")).toBeInTheDocument();
    expect(
      within(aaplRow).getByText("Jan 2, 2026, 10:00 AM ET"),
    ).toBeInTheDocument();
    expect(within(aaplRow).getByText("$110.00")).toBeInTheDocument();
    const asOf = within(aaplRow).getByText("as of 2026-01-09");
    expect(asOf).toHaveAttribute(
      "title",
      "Fetched Jan 9, 2026, 4:00 PM ET",
    );
    expect(within(aaplRow).getByText("$95.00")).toBeInTheDocument();
    expect(
      within(aaplRow).getByText("dist $15.00 (13.64%)"),
    ).toBeInTheDocument();
    expect(within(aaplRow).getByText("$120.00")).toBeInTheDocument();
    expect(
      within(aaplRow).getByText("dist $10.00 (9.09%)"),
    ).toBeInTheDocument();
    const pnl = within(aaplRow).getByText("+$57.00");
    expect(pnl.className).toContain("text-emerald-600");
    const rMultiple = within(aaplRow).getByText("+1.50R");
    expect(rMultiple.className).toContain("text-emerald-600");
    expect(aaplRow).toHaveTextContent("planned 2.00");
    expect(aaplRow).toHaveTextContent("current 1.80");
    expect(
      within(aaplRow).getByText(
        "Stop loss is at or above the entry price for a LONG position.",
      ),
    ).toBeInTheDocument();

    const tslaRow = within(table).getByText("TSLA").closest("tr") as HTMLElement;
    expect(within(tslaRow).getByText("Short")).toBeInTheDocument();
    expect(within(tslaRow).getByText("Open")).toBeInTheDocument();
    expect(within(tslaRow).getByText("5")).toBeInTheDocument();
    expect(within(tslaRow).getByText("$250.00")).toBeInTheDocument();
    expect(
      within(tslaRow).getByText("Jan 3, 2026, 9:30 AM ET"),
    ).toBeInTheDocument();
    expect(within(tslaRow).getAllByText("—").length).toBeGreaterThanOrEqual(5);
    expect(
      within(tslaRow).getByText("No current mark price available."),
    ).toBeInTheDocument();
  });

  it("renders empty states for positions and analytics with null metrics", async () => {
    installTrackerApi({
      positions: [],
      equity: [],
      stats: makeStats({
        performance: makePerformance({
          starting_value: null,
          ending_value: null,
          net_deposits: 0,
          trading_days: 0,
          total_return: null,
          cagr: null,
          volatility: null,
          sharpe: null,
          sortino: null,
          max_drawdown: 0,
          max_drawdown_peak_date: null,
          max_drawdown_trough_date: null,
          monthly_returns: [],
          exposure: 0,
          avg_fraction_invested: null,
        }),
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    await screen.findByRole("region", { name: "Performance metrics" });

    expect(screen.getByText("No open positions.")).toBeInTheDocument();
    expect(screen.getByText("No equity data yet.")).toBeInTheDocument();
    expect(screen.getByText("No drawdown data yet.")).toBeInTheDocument();
    expect(screen.getByText("No monthly returns yet.")).toBeInTheDocument();
    expect(screen.queryByRole("figure")).not.toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    expect(metricCard("Ending value")).toHaveTextContent("—");
    expect(metricCard("Starting value")).toHaveTextContent("—");
    expect(metricCard("Net deposits")).toHaveTextContent("$0.00");
    expect(metricCard("Total return")).toHaveTextContent("—");
    expect(metricCard("CAGR")).toHaveTextContent("—");
    expect(metricCard("Volatility")).toHaveTextContent("—");
    expect(metricCard("Sharpe")).toHaveTextContent("—");
    expect(metricCard("Sortino")).toHaveTextContent("—");
    expect(metricCard("Max drawdown")).toHaveTextContent("0.00%");
    expect(metricCard("Exposure")).toHaveTextContent("0.00%");
    expect(metricCard("Avg fraction invested")).toHaveTextContent("—");
    expect(metricCard("Trading days")).toHaveTextContent("0");
  });

  it("renders performance tiles, equity/drawdown charts and monthly returns", async () => {
    installTrackerApi({
      positions: [],
      equity: [
        makeEquityRow({
          trade_date: "2026-01-02",
          equity: 100000,
          external_flow: 10000,
          cumulative_twr: 0,
          drawdown: 0,
        }),
        makeEquityRow({
          trade_date: "2026-01-03",
          equity: 102000,
          cumulative_twr: 0.02,
          drawdown: 0,
        }),
        makeEquityRow({
          trade_date: "2026-01-04",
          equity: 96900,
          cumulative_twr: -0.03,
          drawdown: -0.05,
        }),
      ],
      stats: makeStats({
        performance: makePerformance({
          monthly_returns: [
            { month: "2026-01", return: 0.05 },
            { month: "2026-02", return: -0.02 },
          ],
        }),
      }),
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    await screen.findByRole("region", { name: "Performance metrics" });

    expect(metricCard("Ending value")).toHaveTextContent("$125,000.00");
    expect(metricCard("Starting value")).toHaveTextContent("$100,000.00");
    expect(metricCard("Net deposits")).toHaveTextContent("+$10,000.00");
    const totalReturn = metricCard("Total return");
    expect(totalReturn).toHaveTextContent("+25.00%");
    expect(totalReturn.querySelector(".text-emerald-600")).not.toBeNull();
    expect(metricCard("CAGR")).toHaveTextContent("+50.00%");
    expect(metricCard("Volatility")).toHaveTextContent("10.00%");
    expect(metricCard("Sharpe")).toHaveTextContent("1.20");
    expect(metricCard("Sortino")).toHaveTextContent("1.50");
    const maxDrawdown = metricCard("Max drawdown");
    expect(maxDrawdown).toHaveTextContent("-10.00%");
    expect(maxDrawdown).toHaveTextContent(
      "Peak 2026-01-10 → trough 2026-01-12",
    );
    expect(maxDrawdown.querySelector(".text-red-600")).not.toBeNull();
    expect(metricCard("Exposure")).toHaveTextContent("50.00%");
    expect(metricCard("Avg fraction invested")).toHaveTextContent("40.00%");
    expect(metricCard("Trading days")).toHaveTextContent("20");

    expect(screen.getAllByRole("figure")).toHaveLength(2);
    expect(screen.getByRole("heading", { name: "Equity curve" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Drawdown" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Monthly returns" })).toBeInTheDocument();
    expect(screen.getAllByTestId("equity-flow-marker")).toHaveLength(1);

    const monthly = screen.getByRole("list", { name: "Monthly returns" });
    expect(within(monthly).getByText("Jan 2026")).toBeInTheDocument();
    expect(within(monthly).getByText("+5.00%")).toBeInTheDocument();
    expect(within(monthly).getByText("Feb 2026")).toBeInTheDocument();
    expect(within(monthly).getByText("-2.00%")).toBeInTheDocument();
  });

  it("switches tabs and supports deep links via ?tab=", async () => {
    installTrackerApi({
      positions: [makeOpenPosition()],
      trades: [makeTrade()],
      audit: [makeAuditEntry()],
    });
    renderPage("/trackers/t1?tab=trades");

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    const positionsTab = screen.getByRole("tab", { name: "Positions" });
    const tradesTab = screen.getByRole("tab", { name: "Trades" });
    const ledgerTab = screen.getByRole("tab", { name: "Ledger" });
    const auditTab = screen.getByRole("tab", { name: "Audit" });
    expect(positionsTab.className).toContain("min-h-10");
    expect(tradesTab).toHaveAttribute("aria-selected", "true");
    expect(positionsTab).toHaveAttribute("aria-selected", "false");
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/trackers/t1?tab=trades",
    );
    expect(screen.getByRole("tabpanel")).toHaveAttribute(
      "id",
      "tracker-panel-trades",
    );
    const tradesTable = await screen.findByRole("table", { name: "Trades" });
    expect(within(tradesTable).getByText("AAPL")).toBeInTheDocument();
    // Deep-linked trades tab fetches only the trades endpoint, not the
    // positions-tab analytics.
    const initialUrls = mockRequests.map((request) => request.url);
    expect(initialUrls).toContain("/v1/trackers/t1/trades");
    expect(initialUrls).not.toContain("/v1/trackers/t1/positions");
    expect(initialUrls).not.toContain("/v1/trackers/t1/equity");
    expect(initialUrls).not.toContain("/v1/trackers/t1/stats");

    fireEvent.click(positionsTab);
    await screen.findByRole("table", { name: "Open positions" });
    expect(positionsTab).toHaveAttribute("aria-selected", "true");
    expect(tradesTab).toHaveAttribute("aria-selected", "false");
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/trackers/t1?tab=positions",
    );
    expect(
      screen.queryByRole("table", { name: "Trades" }),
    ).not.toBeInTheDocument();
    const urls = mockRequests.map((request) => request.url);
    expect(urls).toContain("/v1/trackers/t1/positions");
    expect(urls).toContain("/v1/trackers/t1/equity");
    expect(urls).toContain("/v1/trackers/t1/stats");

    fireEvent.click(ledgerTab);
    await screen.findByText("No cash flows yet.");
    expect(ledgerTab).toHaveAttribute("aria-selected", "true");
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/trackers/t1?tab=ledger",
    );
    expect(
      mockRequests.map((request) => request.url),
    ).toContain("/v1/trackers/t1/cash-flows");
    expect(
      screen.getByRole("button", { name: "Add cash flow" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    fireEvent.click(auditTab);
    const auditTable = await screen.findByRole("table", {
      name: "Audit history",
    });
    expect(auditTab).toHaveAttribute("aria-selected", "true");
    expect(
      screen.getByTestId("location"),
    ).toHaveTextContent("/trackers/t1?tab=audit");
    expect(within(auditTable).getByText("MSFT")).toBeInTheDocument();
    expect(within(auditTable).getByText("CREATE")).toBeInTheDocument();
    expect(mockRequests.map((request) => request.url)).toContain(
      "/v1/audit?tracker_id=t1",
    );
  });

  it("shows a loading panel while the tracker is pending", async () => {
    let resolveTracker!: (value: { data: TrackerDetail }) => void;
    const trackerPending = new Promise<{ data: TrackerDetail }>((resolve) => {
      resolveTracker = resolve;
    });
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") return trackerPending;
      return analyticsResponse(url, {});
    });
    renderPage();

    expect(screen.getByRole("status")).toHaveTextContent("Loading tracker…");
    expect(screen.getByRole("link", { name: "Back to overview" })).toBeInTheDocument();

    await act(async () => {
      resolveTracker({ data: makeTrackerDetail() });
      await trackerPending;
    });
    await screen.findByRole("heading", { name: "Alpha Momentum" });
  });

  it("shows an error banner and retries when loading the tracker fails", async () => {
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") {
        return {
          status: 500,
          data: { error: "internal_error", message: "Tracker unavailable" },
        };
      }
      return analyticsResponse(url, {});
    });
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Tracker unavailable");
    expect(screen.getByRole("link", { name: "Back to overview" })).toBeInTheDocument();

    const before = mockRequests.length;
    setMockApiResponder((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") return { data: makeTrackerDetail() };
      return analyticsResponse(url, {});
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByRole("heading", { name: "Alpha Momentum" });
    expect(mockRequests.length).toBeGreaterThan(before);
  });

  it("shows the not-found state for a 404 tracker response", async () => {
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") {
        return {
          status: 404,
          data: { error: "not_found", message: "tracker not found" },
        };
      }
      return analyticsResponse(url, {});
    });
    renderPage();

    await screen.findByRole("heading", { name: "Tracker not found" });
    expect(screen.getByText("tracker not found")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to overview" })).toHaveAttribute(
      "href",
      "/",
    );
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(
      mockRequests.some((request) =>
        (request.url ?? "").startsWith("/v1/trackers/t1/"),
      ),
    ).toBe(false);
  });

  it("shows a positions error banner and retries via refetch", async () => {
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") return { data: makeTrackerDetail() };
      if (url === "/v1/trackers/t1/positions") {
        return {
          status: 500,
          data: { error: "internal_error", message: "Positions unavailable" },
        };
      }
      return analyticsResponse(url, {});
    });
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Positions unavailable");
    expect(screen.queryByRole("table", { name: "Open positions" })).not.toBeInTheDocument();

    setMockApiResponder((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") return { data: makeTrackerDetail() };
      if (url === "/v1/trackers/t1/positions") {
        return { data: { positions: [makeOpenPosition()] } };
      }
      return analyticsResponse(url, {});
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    const table = await screen.findByRole("table", { name: "Open positions" });
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
  });

  it("edits tracker notes and tags from the header modal and updates the header", async () => {
    let current = makeTrackerDetail();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      const method = (config.method ?? "get").toLowerCase();
      if (url === "/v1/trackers/t1" && method === "patch") {
        const body = JSON.parse(String(config.data)) as Record<string, unknown>;
        patchBodies.push(body);
        current = { ...current, ...(body as Partial<TrackerDetail>) };
        return { data: current };
      }
      if (url === "/v1/trackers/t1") return { data: current };
      return analyticsResponse(url, {});
    });
    renderPage();

    await screen.findByRole("heading", { name: "Alpha Momentum" });
    const trigger = screen.getByRole("button", { name: "Edit notes & tags" });
    expect(trigger.className).toContain("min-h-10");
    fireEvent.click(trigger);
    const dialog = await screen.findByRole("dialog", {
      name: "Edit notes & tags",
    });
    expect(within(dialog).getByLabelText("Notes")).toHaveValue(
      "Watch CPI prints.",
    );
    expect(within(dialog).getByLabelText("Tags")).toHaveValue(
      "momentum, swing",
    );
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "Updated thesis" },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: "alpha, breakout, alpha" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    expect(patchBodies).toEqual([
      { notes: "Updated thesis", tags: ["alpha", "breakout"] },
    ]);
    await waitFor(() => {
      expect(screen.getByRole("region", { name: "Notes" })).toHaveTextContent(
        "Updated thesis",
      );
    });
    const tags = screen.getByRole("region", { name: "Tags" });
    expect(within(tags).getByText("alpha")).toBeInTheDocument();
    expect(within(tags).getByText("breakout")).toBeInTheDocument();
    expect(within(tags).queryByText("momentum")).not.toBeInTheDocument();
  });

  it("disables Add exit until positions data has loaded", async () => {
    let resolvePositions!: (value: {
      data: { positions: OpenPosition[] };
    }) => void;
    const positionsPending = new Promise<{
      data: { positions: OpenPosition[] };
    }>((resolve) => {
      resolvePositions = resolve;
    });
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url === "/v1/trackers/t1") return { data: makeTrackerDetail() };
      if (url === "/v1/trackers/t1/positions") return positionsPending;
      return analyticsResponse(url, {});
    });
    renderPage();

    const addExit = await screen.findByRole("button", { name: "Add exit" });
    expect(addExit).toBeDisabled();

    await act(async () => {
      resolvePositions({ data: { positions: [makeOpenPosition()] } });
      await positionsPending;
    });
    await screen.findByRole("table", { name: "Open positions" });
    expect(screen.getByRole("button", { name: "Add exit" })).not.toBeDisabled();
  });

  it("opens position manage actions and preselects the lot in the add exit modal", async () => {
    installTrackerApi({ positions: [makeOpenPosition()] });
    renderPage();

    const table = await screen.findByRole("table", { name: "Open positions" });
    const manage = within(table).getByRole("button", {
      name: "Manage position AAPL e1",
    });
    expect(manage.className).toContain("min-h-10");
    fireEvent.click(manage);
    let dialog = await screen.findByRole("dialog", {
      name: "Manage AAPL position",
    });
    expect(dialog).toHaveTextContent("6 of 10 remaining");
    for (const name of ["Add exit", "Update SL/TP", "Edit entry", "Delete entry"]) {
      const button = within(dialog).getByRole("button", { name });
      expect(button.className).toContain("min-h-10");
    }
    fireEvent.click(within(dialog).getByRole("button", { name: "Add exit" }));
    dialog = await screen.findByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("lot");
    expect(within(dialog).getByLabelText("Lot")).toHaveValue("e1");
    expect(dialog).toHaveTextContent("Remaining quantity: 6 of 10 · AAPL LONG");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    // Generic Add exit defaults to FIFO by symbol.
    fireEvent.click(screen.getByRole("button", { name: "Add exit" }));
    dialog = await screen.findByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("fifo");
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("AAPL");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    fireEvent.click(manage);
    dialog = await screen.findByRole("dialog", { name: "Manage AAPL position" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Update SL/TP" }));
    dialog = await screen.findByRole("dialog", { name: "Update SL/TP" });
    expect(within(dialog).getByLabelText("Stop loss")).toHaveValue("95");
    expect(within(dialog).getByLabelText("Initial stop loss")).toHaveValue("90");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    fireEvent.click(manage);
    dialog = await screen.findByRole("dialog", { name: "Manage AAPL position" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Edit entry" }));
    dialog = await screen.findByRole("dialog", { name: "Edit entry" });
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("AAPL");
    expect(within(dialog).getByLabelText("Commission")).toHaveValue("1");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    fireEvent.click(manage);
    dialog = await screen.findByRole("dialog", { name: "Manage AAPL position" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete entry" }));
    dialog = await screen.findByRole("dialog", { name: "Delete entry" });
    expect(dialog).toHaveTextContent("AAPL");
    expect(dialog).toHaveTextContent("soft-deleted");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("adds an entry from the positions header and refreshes positions", async () => {
    let positions: OpenPosition[] = [];
    const postBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      const method = (config.method ?? "get").toLowerCase();
      if (url === "/v1/trackers/t1/entries" && method === "post") {
        const body = JSON.parse(String(config.data)) as Record<string, unknown>;
        postBodies.push(body);
        positions = [
          makeOpenPosition({
            entry_id: "e-new",
            symbol: String(body.symbol),
            side: body.side as OpenPosition["side"],
            status: "OPEN",
            quantity: Number(body.quantity),
            remaining_quantity: Number(body.quantity),
            entry_price: Number(body.price),
            entry_time: String(body.executed_at),
          }),
        ];
        return { status: 201, data: { id: "e-new", tracker_id: "t1", warnings: [] } };
      }
      if (url === "/v1/trackers/t1") return { data: makeTrackerDetail() };
      return analyticsResponse(url, { positions });
    });
    renderPage();

    await screen.findByText("No open positions.");
    fireEvent.click(screen.getByRole("button", { name: "Add entry" }));
    const dialog = await screen.findByRole("dialog", { name: "Add entry" });
    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: " msft " },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "5" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "200" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    expect(postBodies).toEqual([
      {
        symbol: "MSFT",
        side: "LONG",
        quantity: 5,
        price: 200,
        executed_at: "2026-01-15T14:30:00Z",
        commission: 0,
      },
    ]);
    const post = mockRequests.find(
      (request) =>
        request.url === "/v1/trackers/t1/entries" &&
        request.method?.toLowerCase() === "post",
    );
    expect(String(post?.headers.get("Idempotency-Key"))).toMatch(
      /^[0-9A-HJKMNP-TV-Z]{26}$/,
    );
    const table = await screen.findByRole("table", { name: "Open positions" });
    expect(within(table).getByText("MSFT")).toBeInTheDocument();
  });
});
