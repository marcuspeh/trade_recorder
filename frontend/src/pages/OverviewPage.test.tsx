import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type {
  EquityRow,
  OverviewResponse,
  OverviewTracker,
  PerformanceMetrics,
  TrackerSummary,
  TradeStats,
} from "../api/types";
import {
  installMockApiAdapter,
  lastRequest,
  mockRequests,
  restoreMockApiAdapter,
  setMockApiResponder,
} from "../test/mockAxios";
import { OverviewPage } from "./OverviewPage";

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
      mutations: { retry: false },
    },
  });
}

function renderPage(): void {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/"]}>
        <OverviewPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function metricCard(label: string): HTMLElement {
  const metrics = screen.getByRole("region", { name: "Aggregate metrics" });
  const labelElement = within(metrics).getByText(label, { selector: "dt" });
  return labelElement.parentElement as HTMLElement;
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

function makeTrackerSummary(
  overrides: Partial<TrackerSummary> = {},
): TrackerSummary {
  return {
    id: "t1",
    key: "alpha",
    mode: "live",
    name: "Alpha",
    strategy_name: "momentum",
    run_id: null,
    broker_account: null,
    base_currency: "USD",
    started_at: "2026-01-01T00:00:00Z",
    ended_at: null,
    meta: {},
    notes: null,
    tags: [],
    archived: false,
    recompute_pending: false,
    last_valued_date: "2026-01-05",
    expected_last_session: "2026-01-05",
    stale: false,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-05T21:30:00Z",
    last_seen_at: "2026-01-05T21:30:00Z",
    equity: 50000,
    twr: 0.125,
    open_lots: 2,
    realized_pnl: 1250.5,
    win_rate: 0.55,
    ...overrides,
  };
}

function makeOverviewTracker(
  overrides: Partial<OverviewTracker> = {},
): OverviewTracker {
  return {
    ...makeTrackerSummary(),
    status: "active",
    cash: 10000,
    ...overrides,
  };
}

function makeOverview(
  overrides: Partial<OverviewResponse> = {},
): OverviewResponse {
  return {
    mode: "live",
    performance: makePerformance(),
    trade_stats: makeTradeStats(),
    open_lots: 3,
    open_positions: [],
    equity_series: [
      makeEquityRow({
        trade_date: "2026-01-02",
        equity: 100000,
        external_flow: 10000,
        cumulative_twr: 0,
      }),
      makeEquityRow({
        trade_date: "2026-01-03",
        equity: 102000,
        cumulative_twr: 0.02,
      }),
      makeEquityRow({
        trade_date: "2026-01-04",
        equity: 125000,
        external_flow: -5000,
        cumulative_twr: 0.25,
      }),
    ],
    trackers: [makeOverviewTracker()],
    ...overrides,
  };
}

function makeTwoTrackerOverview(): OverviewResponse {
  return makeOverview({
    trackers: [
      makeOverviewTracker({
        id: "t1",
        key: "alpha",
        name: "Alpha",
        equity: 50000,
        twr: 0.125,
        open_lots: 2,
        realized_pnl: 1250.5,
        win_rate: 0.55,
        last_valued_date: "2026-01-05",
      }),
      makeOverviewTracker({
        id: "t2",
        key: "beta",
        name: "Beta",
        equity: 25000.25,
        twr: -0.05,
        open_lots: 1,
        realized_pnl: -250,
        win_rate: null,
        last_valued_date: null,
        updated_at: "2026-01-06T21:30:00Z",
      }),
    ],
  });
}

describe("OverviewPage", () => {
  beforeEach(() => {
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("renders aggregate cards, the equity chart with flow markers and the tracker table", async () => {
    installMockApiAdapter((config) => {
      if ((config.url ?? "").startsWith("/v1/overview")) {
        return { data: makeTwoTrackerOverview() };
      }
      return { data: {} };
    });
    renderPage();

    await screen.findByText("Live equity");
    expect(lastRequest().url).toBe("/v1/overview?mode=live");

    expect(metricCard("Live equity")).toHaveTextContent("$125,000.00");
    const twrCard = metricCard("TWR");
    expect(twrCard).toHaveTextContent("+25.00%");
    expect(twrCard.querySelector(".text-emerald-600")).not.toBeNull();
    const pnlCard = metricCard("Net PnL");
    expect(pnlCard).toHaveTextContent("+$5,000.00");
    expect(pnlCard.querySelector(".text-emerald-600")).not.toBeNull();
    expect(metricCard("Open positions")).toHaveTextContent("3");
    expect(metricCard("Win rate")).toHaveTextContent("60.00%");
    expect(metricCard("Profit factor")).toHaveTextContent("2.50");
    const drawdownCard = metricCard("Max drawdown");
    expect(drawdownCard).toHaveTextContent("-10.00%");
    expect(drawdownCard.querySelector(".text-red-600")).not.toBeNull();

    expect(screen.getByRole("figure")).toBeInTheDocument();
    expect(screen.getByText("Cumulative TWR")).toBeInTheDocument();
    const markers = screen.getAllByTestId("equity-flow-marker");
    expect(markers).toHaveLength(2);
    expect(markers[0]).toHaveAttribute("data-flow", "deposit");
    expect(markers[1]).toHaveAttribute("data-flow", "withdrawal");

    const table = screen.getByRole("table", { name: "Live trackers" });
    expect(within(table).getByRole("link", { name: "Alpha" })).toHaveAttribute(
      "href",
      "/trackers/t1",
    );
    expect(within(table).getByRole("link", { name: "Beta" })).toHaveAttribute(
      "href",
      "/trackers/t2",
    );
    expect(within(table).getAllByText("Live")).toHaveLength(2);
    expect(within(table).getAllByText("Active")).toHaveLength(2);

    const alphaRow = within(table)
      .getByRole("link", { name: "Alpha" })
      .closest("tr") as HTMLElement;
    expect(within(alphaRow).getByText("$50,000.00")).toBeInTheDocument();
    expect(within(alphaRow).getByText("+12.50%")).toBeInTheDocument();
    expect(within(alphaRow).getByText("+$1,250.50")).toBeInTheDocument();
    expect(within(alphaRow).getByText("55.00%")).toBeInTheDocument();
    expect(within(alphaRow).getByText("2026-01-05")).toBeInTheDocument();

    const betaRow = within(table)
      .getByRole("link", { name: "Beta" })
      .closest("tr") as HTMLElement;
    expect(within(betaRow).getByText("$25,000.25")).toBeInTheDocument();
    expect(within(betaRow).getByText("-5.00%")).toBeInTheDocument();
    expect(within(betaRow).getByText("-$250.00")).toBeInTheDocument();
    // Null analytics render the empty placeholder; missing last_valued_date
    // falls back to the NY-formatted updated_at timestamp.
    expect(within(betaRow).getByText("—")).toBeInTheDocument();
    expect(
      within(betaRow).getByText("Jan 6, 2026, 4:30 PM ET"),
    ).toBeInTheDocument();
  });

  it("falls back to the last equity row when performance values are null", async () => {
    installMockApiAdapter(() => ({
      data: makeOverview({
        performance: makePerformance({ ending_value: null, total_return: null }),
        equity_series: [
          makeEquityRow({
            trade_date: "2026-03-01",
            equity: 80000,
            cumulative_twr: 0,
          }),
          makeEquityRow({
            trade_date: "2026-03-02",
            equity: 88000,
            cumulative_twr: 0.1,
          }),
        ],
      }),
    }));
    renderPage();

    await screen.findByText("Live equity");
    expect(metricCard("Live equity")).toHaveTextContent("$88,000.00");
    expect(metricCard("TWR")).toHaveTextContent("+10.00%");
  });

  it("shows stale indicators from the overview status and recompute flag", async () => {
    installMockApiAdapter(() => ({
      data: makeOverview({
        trackers: [
          makeOverviewTracker({
            id: "t1",
            name: "Alpha",
            status: "stale",
            stale: true,
            recompute_pending: true,
          }),
          makeOverviewTracker({
            id: "t2",
            name: "Beta",
            status: "active",
            stale: false,
          }),
        ],
      }),
    }));
    renderPage();

    await screen.findByText("Live equity");
    const staleNotice = screen.getByRole("status");
    expect(staleNotice).toHaveTextContent("Stale data");
    expect(staleNotice).toHaveTextContent(
      "Alpha is behind the expected session or waiting for a recompute.",
    );

    const table = screen.getByRole("table", { name: "Live trackers" });
    const alphaRow = within(table)
      .getByRole("link", { name: "Alpha" })
      .closest("tr") as HTMLElement;
    const staleBadge = within(alphaRow).getByText("Stale");
    expect(staleBadge).toHaveAttribute("title", "Recompute pending");

    const betaRow = within(table)
      .getByRole("link", { name: "Beta" })
      .closest("tr") as HTMLElement;
    expect(within(betaRow).getByText("Active")).toBeInTheDocument();
    expect(within(betaRow).queryByText("Stale")).not.toBeInTheDocument();
  });

  it("switches between live, backtest and archived views using backend filters", async () => {
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url.startsWith("/v1/overview")) {
        const params = new URLSearchParams(
          url.includes("?") ? url.slice(url.indexOf("?") + 1) : "",
        );
        if (params.get("mode") === "backtest") {
          return {
            data: makeOverview({
              mode: "backtest",
              performance: makePerformance({
                ending_value: 50000,
                total_return: 0.1,
                max_drawdown: 0.05,
              }),

              trade_stats: makeTradeStats({ net_realized_pnl: -1000 }),
              equity_series: [
                makeEquityRow({
                  trade_date: "2026-02-02",
                  equity: 50000,
                  cumulative_twr: 0.1,
                }),
              ],
              trackers: [
                makeOverviewTracker({
                  id: "bt1",
                  key: "bt",
                  name: "Backtest One",
                  mode: "backtest",
                  equity: 50000,
                  twr: 0.1,
                  open_lots: 0,
                  realized_pnl: 0,
                  win_rate: null,
                }),
              ],
            }),
          };
        }
        return { data: makeTwoTrackerOverview() };
      }
      if (url.startsWith("/v1/trackers")) {
        return {
          data: {
            trackers: [
              makeTrackerSummary({
                id: "arch1",
                key: "arch",
                name: "Old Strategy",
                mode: "backtest",
                archived: true,
                equity: 12345.67,
                twr: -0.02,
                open_lots: 0,
                realized_pnl: -100,
                win_rate: null,
                last_valued_date: "2025-12-31",
              }),
            ],
          },
        };
      }
      return { data: {} };
    });
    renderPage();

    await screen.findByText("Live equity");
    expect(within(screen.getByRole("table", { name: "Live trackers" })).getByRole("link", { name: "Alpha" })).toBeInTheDocument();

    const liveButton = screen.getByRole("button", { name: "Live" });
    const backtestButton = screen.getByRole("button", { name: "Backtest" });
    expect(liveButton).toHaveAttribute("aria-pressed", "true");
    expect(backtestButton).toHaveAttribute("aria-pressed", "false");

    fireEvent.click(backtestButton);
    await screen.findByText("Backtest equity");
    expect(backtestButton).toHaveAttribute("aria-pressed", "true");
    expect(liveButton).toHaveAttribute("aria-pressed", "false");
    expect(metricCard("Backtest equity")).toHaveTextContent("$50,000.00");
    expect(metricCard("Net PnL")).toHaveTextContent("-$1,000.00");
    expect(screen.queryByText("Alpha")).not.toBeInTheDocument();
    const backtestTable = screen.getByRole("table", {
      name: "Backtest trackers",
    });
    expect(
      within(backtestTable).getByRole("link", { name: "Backtest One" }),
    ).toHaveAttribute("href", "/trackers/bt1");

    fireEvent.click(screen.getByRole("button", { name: "Archived" }));
    await screen.findByRole("heading", { name: "Archived trackers" });
    const archivedTable = await screen.findByRole("table", {
      name: "Archived trackers",
    });
    expect(lastRequest().url).toBe("/v1/trackers?archived=true");

    const urls = mockRequests.map((request) => request.url);
    expect(urls).toContain("/v1/overview?mode=live");
    expect(urls).toContain("/v1/overview?mode=backtest");
    expect(urls).toContain("/v1/trackers?archived=true");

    // Aggregate cards and the aggregate equity curve are not fabricated for
    // archived trackers (the backend overview excludes them).
    expect(screen.queryByText("Live equity", { selector: "dt" })).not.toBeInTheDocument();
    expect(screen.queryByRole("figure")).not.toBeInTheDocument();
    expect(
      screen.getByText(
        "Archived trackers are excluded from the aggregate metrics and equity curve.",
      ),
    ).toBeInTheDocument();

    expect(
      within(archivedTable).getByRole("link", { name: "Old Strategy" }),
    ).toHaveAttribute("href", "/trackers/arch1");
    expect(within(archivedTable).getByText("Backtest")).toBeInTheDocument();
    expect(within(archivedTable).getByText("Archived")).toBeInTheDocument();
    expect(within(archivedTable).getByText("$12,345.67")).toBeInTheDocument();
    expect(within(archivedTable).getByText("-2.00%")).toBeInTheDocument();
    expect(within(archivedTable).getByText("-$100.00")).toBeInTheDocument();
    expect(within(archivedTable).getByText("—")).toBeInTheDocument();
    expect(within(archivedTable).getByText("2025-12-31")).toBeInTheDocument();
  });

  it("shows a loading state while the overview is pending", async () => {
    let resolveOverview!: (value: { data: unknown }) => void;
    const overviewPending = new Promise<{ data: unknown }>((resolve) => {
      resolveOverview = resolve;
    });
    installMockApiAdapter(() => overviewPending);
    renderPage();

    expect(screen.getByRole("status")).toHaveTextContent("Loading overview…");
    await act(async () => {
      resolveOverview({ data: makeOverview() });
      await overviewPending;
    });
    await screen.findByText("Live equity");
  });

  it("shows a loading state while archived trackers are pending", async () => {
    let resolveArchived!: (value: { data: unknown }) => void;
    const archivedPending = new Promise<{ data: unknown }>((resolve) => {
      resolveArchived = resolve;
    });
    installMockApiAdapter((config) => {
      if ((config.url ?? "").startsWith("/v1/overview")) {
        return { data: makeOverview() };
      }
      return archivedPending;
    });
    renderPage();

    await screen.findByText("Live equity");
    fireEvent.click(screen.getByRole("button", { name: "Archived" }));
    expect(screen.getByRole("status")).toHaveTextContent(
      "Loading archived trackers…",
    );
    await act(async () => {
      resolveArchived({
        data: {
          trackers: [
            makeTrackerSummary({
              id: "arch1",
              name: "Old Strategy",
              archived: true,
            }),
          ],
        },
      });
      await archivedPending;
    });
    await screen.findByRole("heading", { name: "Archived trackers" });
  });

  it("shows an error banner and retries via refetch", async () => {
    installMockApiAdapter((config) => {
      if ((config.url ?? "").startsWith("/v1/overview")) {
        return {
          status: 500,
          data: { error: "internal_error", message: "Overview unavailable" },
        };
      }
      return { data: {} };
    });
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Overview unavailable");
    expect(
      screen.queryByText("Live equity", { selector: "dt" }),
    ).not.toBeInTheDocument();

    const before = mockRequests.length;
    setMockApiResponder((config) => {
      if ((config.url ?? "").startsWith("/v1/overview")) {
        return { data: makeOverview() };
      }
      return { data: {} };
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByText("Live equity");
    expect(mockRequests.length).toBe(before + 1);
  });

  it("shows empty states for empty overview data and archived lists", async () => {
    installMockApiAdapter((config) => {
      if ((config.url ?? "").startsWith("/v1/overview")) {
        return {
          data: makeOverview({
            performance: makePerformance({
              starting_value: null,
              ending_value: null,
              net_deposits: 0,
              trading_days: 0,
              total_return: null,
              max_drawdown: 0,
              max_drawdown_peak_date: null,
              max_drawdown_trough_date: null,
              exposure: 0,
              avg_fraction_invested: null,
            }),
            trade_stats: makeTradeStats({
              total_trades: 0,
              wins: 0,
              losses: 0,
              scratches: 0,
              win_rate: null,
              gross_profit: 0,
              gross_loss: 0,
              net_realized_pnl: 0,
              profit_factor: null,
              average_win: null,
              average_loss: null,
              payoff_ratio: null,
              expectancy: null,
              expectancy_r: null,
              average_realized_r: null,
              average_planned_rr: null,
              max_consecutive_wins: 0,
              max_consecutive_losses: 0,
              average_holding_duration_seconds: null,
            }),
            open_lots: 0,
            open_positions: [],
            equity_series: [],
            trackers: [],
          }),
        };
      }
      return { data: { trackers: [] } };
    });
    renderPage();

    await screen.findByText("Live equity");
    expect(metricCard("Live equity")).toHaveTextContent("—");
    expect(metricCard("TWR")).toHaveTextContent("—");
    expect(metricCard("Net PnL")).toHaveTextContent("$0.00");
    expect(metricCard("Open positions")).toHaveTextContent("0");
    expect(metricCard("Win rate")).toHaveTextContent("—");
    expect(metricCard("Profit factor")).toHaveTextContent("—");
    expect(metricCard("Max drawdown")).toHaveTextContent("0.00%");

    expect(screen.getByText("No equity data yet.")).toBeInTheDocument();
    expect(screen.getByText("No live trackers yet.")).toBeInTheDocument();
    expect(screen.queryByRole("figure")).not.toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Archived" }));
    expect(await screen.findByText("No archived trackers.")).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });
});
