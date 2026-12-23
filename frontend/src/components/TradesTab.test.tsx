import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { Exit, SLTPHistory, Trade } from "../api/types";
import {
  installMockApiAdapter,
  lastRequest,
  mockRequests,
  restoreMockApiAdapter,
  setMockApiResponder,
} from "../test/mockAxios";
import { TradesTab } from "./TradesTab";

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
      mutations: { retry: false },
    },
  });
}

function renderTradesTab(trackerId = "t1"): QueryClient {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>
      <TradesTab trackerId={trackerId} />
    </QueryClientProvider>,
  );
  return queryClient;
}

function makeExit(overrides: Partial<Exit> = {}): Exit {
  return {
    id: "x1",
    tracker_id: "t1",
    entry_id: "e1",
    external_id: "XEXT-1",
    quantity: 10,
    price: 150,
    exit_time: "2026-01-04T16:00:00Z",
    commission: 2,
    reason: "TP",
    reason_source: "BROKER",
    source: "live",
    realized_pnl: 500,
    realized_r: 2.5,
    notes: "target hit",
    created_at: "2026-01-04T16:00:00Z",
    updated_at: "2026-01-04T16:00:00Z",
    ...overrides,
  };
}

function makeHistory(overrides: Partial<SLTPHistory> = {}): SLTPHistory {
  return {
    id: "h1",
    entry_id: "e1",
    field: "SL",
    old_price: 90,
    new_price: 95,
    changed_at: "2026-01-03T15:00:00Z",
    source: "user",
    ...overrides,
  };
}

function makeTrade(overrides: Partial<Trade> = {}): Trade {
  return {
    entry_id: "e1",
    tracker_id: "t1",
    external_id: "EXT-1",
    order_ref: "ORD-1",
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
    notes: "Breakout entry",
    tags: ["momentum", "swing"],
    exits: [
      makeExit({
        id: "x1",
        entry_id: "e1",
        quantity: 10,
        price: 150,
        exit_time: "2026-01-04T16:00:00Z",
        commission: 2,
        reason: "TP",
        realized_pnl: 500,
        realized_r: 2.5,
        notes: "target hit",
      }),
    ],
    history: [
      makeHistory({
        id: "h1",
        field: "SL",
        old_price: 90,
        new_price: 95,
        changed_at: "2026-01-03T15:00:00Z",
        source: "user",
      }),
      makeHistory({
        id: "h2",
        field: "TP",
        old_price: null,
        new_price: 120,
        changed_at: "2026-01-02T15:00:00Z",
        source: "framework",
      }),
    ],
    realized_pnl: 500,
    realized_r: 2.5,
    planned_rr: 3,
    close_time: "2026-01-05T21:00:00Z",
    close_date: "2026-01-05",
    holding_duration_seconds: 183300,
    ...overrides,
  };
}

function makeOpenTrade(overrides: Partial<Trade> = {}): Trade {
  return makeTrade({
    entry_id: "e2",
    external_id: null,
    order_ref: null,
    symbol: "TSLA",
    side: "SHORT",
    status: "PARTIALLY_CLOSED",
    kind: "open",
    quantity: 5,
    remaining_quantity: 2,
    entry_price: 250,
    entry_time: "2026-01-03T14:30:00Z",
    entry_commission: 0.5,
    exit_commission: 1,
    total_commission: 1.5,
    initial_sl: null,
    initial_tp: null,
    current_sl: null,
    current_tp: null,
    source: "live",
    notes: null,
    tags: [],
    exits: [
      makeExit({
        id: "x2",
        entry_id: "e2",
        quantity: 3,
        price: 240,
        exit_time: "2026-01-04T15:00:00Z",
        commission: 1,
        reason: "MANUAL",
        reason_source: "MANUAL",
        realized_pnl: -50,
        realized_r: -0.5,
        notes: null,
      }),
    ],
    history: [],
    realized_pnl: -50,
    realized_r: -0.5,
    planned_rr: null,
    close_time: null,
    close_date: null,
    holding_duration_seconds: null,
    ...overrides,
  });
}

function matchesQuery(trade: Trade, params: URLSearchParams): boolean {
  const symbol = params.get("symbol");
  if (symbol && trade.symbol.toUpperCase() !== symbol.toUpperCase()) {
    return false;
  }
  const side = params.get("side");
  if (side && trade.side !== side) return false;
  const status = params.get("status");
  if (status && !status.split(",").includes(trade.status)) return false;
  const reason = params.get("reason");
  if (
    reason &&
    !(trade.exits ?? []).some((exit) => exit.reason === reason)
  ) {
    return false;
  }
  const from = params.get("from");
  const to = params.get("to");
  const tradeDate = trade.close_date ?? trade.entry_time.slice(0, 10);
  if (from && tradeDate < from) return false;
  if (to && tradeDate > to) return false;
  return true;
}

function installTradesApi(trades: Trade[] | (() => Trade[])): void {
  installMockApiAdapter((config) => {
    const url = config.url ?? "";
    if (url.startsWith("/v1/trackers/t1/trades")) {
      const queryIndex = url.indexOf("?");
      const params = new URLSearchParams(
        queryIndex >= 0 ? url.slice(queryIndex + 1) : "",
      );
      const list = typeof trades === "function" ? trades() : trades;
      return {
        data: { trades: list.filter((trade) => matchesQuery(trade, params)) },
      };
    }
    return { data: {} };
  });
}

function detailField(
  scope: HTMLElement,
  label: string,
): HTMLElement {
  const labelElement = within(scope).getByText(label, { selector: "dt" });
  return labelElement.parentElement as HTMLElement;
}

describe("TradesTab", () => {
  beforeEach(() => {
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("renders closed and open trades with key columns", async () => {
    const closed = makeTrade();
    const open = makeOpenTrade();
    installTradesApi([closed, open]);
    renderTradesTab();

    const table = await screen.findByRole("table", { name: "Trades" });
    const aaplRow = within(table).getByText("AAPL").closest("tr") as HTMLElement;
    expect(within(aaplRow).getByText("Long")).toBeInTheDocument();
    expect(within(aaplRow).getByText("Closed")).toBeInTheDocument();
    expect(within(aaplRow).getByText("10")).toBeInTheDocument();
    expect(within(table).getAllByText("$100.00").length).toBeGreaterThanOrEqual(1);
    expect(within(aaplRow).getByText("$95.00")).toBeInTheDocument();
    expect(within(aaplRow).getByText("init $90.00")).toBeInTheDocument();
    expect(within(aaplRow).getByText("$120.00")).toBeInTheDocument();
    expect(
      within(aaplRow).getByText("Jan 2, 2026, 10:00 AM ET"),
    ).toBeInTheDocument();
    const pnl = within(aaplRow).getByText("+$500.00");
    expect(pnl.className).toContain("text-emerald-600");
    const r = within(aaplRow).getByText("+2.50R");
    expect(r.className).toContain("text-emerald-600");
    expect(within(aaplRow).getByText("3.00")).toBeInTheDocument();
    expect(within(aaplRow).getByText("TP")).toBeInTheDocument();
    expect(
      within(aaplRow).getByText("Jan 5, 2026, 4:00 PM ET"),
    ).toBeInTheDocument();
    expect(within(aaplRow).getByText("held 2d 2h 55m")).toBeInTheDocument();

    const tslaRow = within(table).getByText("TSLA").closest("tr") as HTMLElement;
    expect(within(tslaRow).getByText("Short")).toBeInTheDocument();
    expect(within(tslaRow).getByText("Partially closed")).toBeInTheDocument();
    expect(within(tslaRow).getByText("2 / 5")).toBeInTheDocument();
    expect(within(tslaRow).getByText("$250.00")).toBeInTheDocument();
    expect(
      within(tslaRow).getByText("Jan 3, 2026, 9:30 AM ET"),
    ).toBeInTheDocument();
    expect(within(tslaRow).getByText("-$50.00").className).toContain(
      "text-red-600",
    );
    expect(within(tslaRow).getByText("-0.50R").className).toContain(
      "text-red-600",
    );
    expect(within(tslaRow).getByText("Manual")).toBeInTheDocument();
    expect(within(tslaRow).getAllByText("—").length).toBeGreaterThanOrEqual(3);
  });

  it("applies symbol, side, status, reason and date filters via query params", async () => {
    installTradesApi([makeTrade(), makeOpenTrade()]);
    renderTradesTab();
    await screen.findByRole("table", { name: "Trades" });

    fireEvent.change(screen.getByLabelText("Symbol"), {
      target: { value: " aapl " },
    });
    fireEvent.change(screen.getByLabelText("Side"), {
      target: { value: "LONG" },
    });
    fireEvent.change(screen.getByLabelText("Status"), {
      target: { value: "CLOSED" },
    });
    fireEvent.change(screen.getByLabelText("Reason"), {
      target: { value: "TP" },
    });
    fireEvent.change(screen.getByLabelText("From date"), {
      target: { value: "2026-01-01" },
    });
    fireEvent.change(screen.getByLabelText("To date"), {
      target: { value: "2026-01-31" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(lastRequest().url?.startsWith("/v1/trackers/t1/trades?")).toBe(true);
    });
    const url = lastRequest().url ?? "";
    const params = new URLSearchParams(url.slice(url.indexOf("?") + 1));
    expect(params.get("symbol")).toBe("AAPL");
    expect(params.get("side")).toBe("LONG");
    expect(params.get("status")).toBe("CLOSED");
    expect(params.get("reason")).toBe("TP");
    expect(params.get("from")).toBe("2026-01-01");
    expect(params.get("to")).toBe("2026-01-31");
    expect(screen.getByText("6 active filters")).toBeInTheDocument();

    const table = await screen.findByRole("table", { name: "Trades" });
    await waitFor(() => {
      expect(within(table).queryByText("TSLA")).not.toBeInTheDocument();
    });
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
  });

  it("resets filters and draft inputs to the unfiltered query", async () => {
    installTradesApi([makeTrade(), makeOpenTrade()]);
    renderTradesTab();
    await screen.findByRole("table", { name: "Trades" });

    fireEvent.change(screen.getByLabelText("Symbol"), {
      target: { value: "TSLA" },
    });
    fireEvent.change(screen.getByLabelText("Status"), {
      target: { value: "PARTIALLY_CLOSED" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(lastRequest().url).toBe(
        "/v1/trackers/t1/trades?symbol=TSLA&status=PARTIALLY_CLOSED",
      );
    });
    expect(screen.getByText("2 active filters")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(screen.getByLabelText("Symbol")).toHaveValue("");
    expect(screen.getByLabelText("Status")).toHaveValue("");
    expect(screen.queryByText(/active filter/)).not.toBeInTheDocument();

    const table = await screen.findByRole("table", { name: "Trades" });
    await waitFor(() => {
      expect(within(table).getByText("TSLA")).toBeInTheDocument();
    });
    expect(within(table).getByText("AAPL")).toBeInTheDocument();

    // Applying a new filter after reset sends only the new parameter.
    fireEvent.change(screen.getByLabelText("Side"), {
      target: { value: "SHORT" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(lastRequest().url).toBe("/v1/trackers/t1/trades?side=SHORT");
    });
  });

  it("shows empty states for no trades and for filters with no matches", async () => {
    installTradesApi([]);
    renderTradesTab();
    await screen.findByText("No trades yet.");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Symbol"), {
      target: { value: "ZZZZ" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await screen.findByText("No trades match the current filters.");
    expect(screen.queryByText("No trades yet.")).not.toBeInTheDocument();
  });

  it("opens the drawer from a row button and shows entry, history, exits and fees", async () => {
    installTradesApi([makeTrade(), makeOpenTrade()]);
    renderTradesTab();

    const table = await screen.findByRole("table", { name: "Trades" });
    const aaplRow = within(table).getByText("AAPL").closest("tr") as HTMLElement;
    const viewButton = within(aaplRow).getByRole("button", {
      name: "View details for AAPL trade e1",
    });
    expect(viewButton.tagName).toBe("BUTTON");
    expect(viewButton.className).toContain("min-h-10");
    viewButton.focus();
    fireEvent.click(viewButton);

    const dialog = await screen.findByRole("dialog", {
      name: "AAPL trade details",
    });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(document.body.style.overflow).toBe("hidden");
    expect(mockRequests.some((request) =>
      (request.url ?? "").startsWith("/v1/entries/"),
    )).toBe(false);

    const summary = within(dialog).getByRole("region", {
      name: "Trade summary",
    });
    expect(detailField(summary, "Symbol")).toHaveTextContent("AAPL");
    expect(detailField(summary, "Side")).toHaveTextContent("Long");
    expect(detailField(summary, "Status")).toHaveTextContent("Closed");
    expect(detailField(summary, "Quantity")).toHaveTextContent("10");
    expect(detailField(summary, "Remaining")).toHaveTextContent("0");
    expect(detailField(summary, "Entry price")).toHaveTextContent("$100.00");
    expect(detailField(summary, "Entry time")).toHaveTextContent(
      "Jan 2, 2026, 10:00 AM ET",
    );
    expect(detailField(summary, "Source")).toHaveTextContent("Manual");
    expect(detailField(summary, "Initial SL")).toHaveTextContent("$90.00");
    expect(detailField(summary, "Current SL")).toHaveTextContent("$95.00");
    expect(detailField(summary, "Initial TP")).toHaveTextContent("$120.00");
    expect(detailField(summary, "Current TP")).toHaveTextContent("$120.00");
    expect(detailField(summary, "Planned R:R")).toHaveTextContent("3.00");
    const realizedPnl = detailField(summary, "Realized PnL");
    expect(realizedPnl).toHaveTextContent("+$500.00");
    expect(realizedPnl.querySelector(".text-emerald-600")).not.toBeNull();
    expect(detailField(summary, "Realized R")).toHaveTextContent("+2.50R");
    expect(detailField(summary, "Close time")).toHaveTextContent(
      "Jan 5, 2026, 4:00 PM ET",
    );
    expect(detailField(summary, "Holding duration")).toHaveTextContent(
      "2d 2h 55m",
    );
    expect(detailField(summary, "External ID")).toHaveTextContent("EXT-1");
    expect(detailField(summary, "Order ref")).toHaveTextContent("ORD-1");
    expect(detailField(summary, "Notes")).toHaveTextContent("Breakout entry");
    const tagList = within(summary).getByRole("list", { name: "Trade tags" });
    expect(within(tagList).getByText("momentum")).toBeInTheDocument();
    expect(within(tagList).getByText("swing")).toBeInTheDocument();
    expect(
      within(dialog).queryByRole("region", { name: "Trade warnings" }),
    ).not.toBeInTheDocument();

    const historyRegion = within(dialog).getByRole("region", {
      name: "SL/TP history",
    });
    const historyList = within(historyRegion).getByRole("list", {
      name: "SL/TP history changes",
    });
    const changes = within(historyList).getAllByRole("listitem");
    expect(changes).toHaveLength(2);
    expect(changes[0]).toHaveTextContent("SL");
    expect(changes[0]).toHaveTextContent("$90.00 → $95.00");
    expect(changes[0]).toHaveTextContent("Jan 3, 2026, 10:00 AM ET");
    expect(changes[0]).toHaveTextContent("User");
    expect(changes[1]).toHaveTextContent("TP");
    expect(changes[1]).toHaveTextContent("— → $120.00");
    expect(changes[1]).toHaveTextContent("Framework");

    const exitsRegion = within(dialog).getByRole("region", { name: "Exits" });
    const exitsTable = within(exitsRegion).getByRole("table", {
      name: "Exits",
    });
    const exitRow = within(exitsTable)
      .getByText("$150.00")
      .closest("tr") as HTMLElement;
    expect(within(exitRow).getByText("10")).toBeInTheDocument();
    expect(
      within(exitRow).getByText("Jan 4, 2026, 11:00 AM ET"),
    ).toBeInTheDocument();
    expect(within(exitRow).getByText("$2.00")).toBeInTheDocument();
    expect(within(exitRow).getByText("TP")).toBeInTheDocument();
    expect(within(exitRow).getByText("+$500.00")).toBeInTheDocument();
    expect(within(exitRow).getByText("+2.50R")).toBeInTheDocument();
    expect(within(exitRow).getByText("target hit")).toBeInTheDocument();

    const fees = within(dialog).getByRole("region", {
      name: "Fee breakdown",
    });
    expect(detailField(fees, "Entry commission")).toHaveTextContent("$1.00");
    expect(detailField(fees, "Exit commissions")).toHaveTextContent("$2.00");
    expect(detailField(fees, "Total commission")).toHaveTextContent("$3.00");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.body.style.overflow).toBe("");
    expect(viewButton).toHaveFocus();
  });

  it("closes the drawer via backdrop, close button and keyboard, and shows warnings/empty sections", async () => {
    installTradesApi([makeTrade(), makeOpenTrade()]);
    renderTradesTab();

    const table = await screen.findByRole("table", { name: "Trades" });
    const tslaRow = within(table).getByText("TSLA").closest("tr") as HTMLElement;
    const tslaView = within(tslaRow).getByRole("button", {
      name: "View details for TSLA trade e2",
    });

    // Keyboard-focusable row action opens the drawer.
    tslaView.focus();
    expect(tslaView).toHaveFocus();
    fireEvent.click(tslaView);
    let dialog = await screen.findByRole("dialog", {
      name: "TSLA trade details",
    });
    const warnings = within(dialog).getByRole("region", {
      name: "Trade warnings",
    });
    expect(warnings).toHaveTextContent("No stop loss set.");
    expect(warnings).toHaveTextContent("No take profit set.");
    expect(
      within(dialog).getByRole("region", { name: "SL/TP history" }),
    ).toHaveTextContent("No SL/TP changes.");
    expect(
      within(dialog).getByRole("region", { name: "Fee breakdown" }),
    ).toHaveTextContent("$1.50");

    fireEvent.click(screen.getByTestId("drawer-backdrop"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(tslaView).toHaveFocus();

    // Close button.
    fireEvent.click(tslaView);
    dialog = await screen.findByRole("dialog", { name: "TSLA trade details" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    // Escape key.
    fireEvent.click(tslaView);
    await screen.findByRole("dialog", { name: "TSLA trade details" });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("shows a loading state while trades are pending", async () => {
    let resolveTrades!: (value: { data: { trades: Trade[] } }) => void;
    const pending = new Promise<{ data: { trades: Trade[] } }>((resolve) => {
      resolveTrades = resolve;
    });
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url.startsWith("/v1/trackers/t1/trades")) return pending;
      return { data: {} };
    });
    renderTradesTab();

    expect(screen.getByRole("status")).toHaveTextContent("Loading trades…");
    await act(async () => {
      resolveTrades({ data: { trades: [makeTrade()] } });
      await pending;
    });
    const table = await screen.findByRole("table", { name: "Trades" });
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
  });

  it("shows an error banner and retries loading trades", async () => {
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      if (url.startsWith("/v1/trackers/t1/trades")) {
        return {
          status: 500,
          data: { error: "internal_error", message: "Trades unavailable" },
        };
      }
      return { data: {} };
    });
    renderTradesTab();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Trades unavailable");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    const before = mockRequests.length;
    setMockApiResponder((config) => {
      const url = config.url ?? "";
      if (url.startsWith("/v1/trackers/t1/trades")) {
        return { data: { trades: [makeTrade()] } };
      }
      return { data: {} };
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    const table = await screen.findByRole("table", { name: "Trades" });
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
    expect(mockRequests.length).toBeGreaterThan(before);
  });

  it("shows a cleared current SL as empty with the initial level labelled, matching warnings", async () => {
    installTradesApi([
      makeTrade({ initial_sl: 90, current_sl: null, initial_tp: 120, current_tp: 120 }),
    ]);
    renderTradesTab();

    const table = await screen.findByRole("table", { name: "Trades" });
    const aaplRow = within(table).getByText("AAPL").closest("tr") as HTMLElement;
    expect(within(aaplRow).getByText("—")).toBeInTheDocument();
    expect(within(aaplRow).getByText("init $90.00")).toBeInTheDocument();
    expect(within(aaplRow).queryByText("$90.00")).not.toBeInTheDocument();

    fireEvent.click(
      within(aaplRow).getByRole("button", {
        name: "View details for AAPL trade e1",
      }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "AAPL trade details",
    });
    const summary = within(dialog).getByRole("region", {
      name: "Trade summary",
    });
    expect(detailField(summary, "Initial SL")).toHaveTextContent("$90.00");
    expect(detailField(summary, "Current SL")).toHaveTextContent("—");
    const warnings = within(dialog).getByRole("region", {
      name: "Trade warnings",
    });
    expect(warnings).toHaveTextContent("No stop loss set.");
    expect(warnings).not.toHaveTextContent("No take profit set.");
  });

  it("validates the date range inline and blocks applying an inverted range", async () => {
    installTradesApi([makeTrade(), makeOpenTrade()]);
    renderTradesTab();
    await screen.findByRole("table", { name: "Trades" });

    fireEvent.change(screen.getByLabelText("From date"), {
      target: { value: "2026-02-01" },
    });
    fireEvent.change(screen.getByLabelText("To date"), {
      target: { value: "2026-01-01" },
    });

    expect(
      screen.getByText("To date must be on or after from date"),
    ).toBeInTheDocument();
    const toInput = screen.getByLabelText("To date");
    expect(toInput).toHaveAttribute("aria-invalid", "true");
    const applyButton = screen.getByRole("button", { name: "Apply filters" });
    expect(applyButton).toBeDisabled();

    const before = mockRequests.length;
    fireEvent.click(applyButton);
    expect(mockRequests.length).toBe(before);
    expect(screen.queryByText(/active filter/)).not.toBeInTheDocument();

    // Editing to a valid range clears the error and allows applying.
    fireEvent.change(toInput, { target: { value: "2026-02-28" } });
    expect(
      screen.queryByText("To date must be on or after from date"),
    ).not.toBeInTheDocument();
    expect(toInput).not.toHaveAttribute("aria-invalid");
    expect(applyButton).not.toBeDisabled();
    fireEvent.click(applyButton);
    await waitFor(() => {
      expect(lastRequest().url).toContain("from=2026-02-01");
    });
    expect(lastRequest().url).toContain("to=2026-02-28");

    // Reset clears an invalid draft and its error.
    fireEvent.change(screen.getByLabelText("From date"), {
      target: { value: "2026-03-01" },
    });
    expect(
      screen.getByText("To date must be on or after from date"),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(
      screen.queryByText("To date must be on or after from date"),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Apply filters" })).not.toBeDisabled();
  });

  it("derives the open drawer from query data on refetch and closes when the trade disappears", async () => {
    let trades = [makeTrade(), makeOpenTrade()];
    installTradesApi(() => trades);
    const queryClient = renderTradesTab();

    const table = await screen.findByRole("table", { name: "Trades" });
    const aaplRow = within(table).getByText("AAPL").closest("tr") as HTMLElement;
    fireEvent.click(
      within(aaplRow).getByRole("button", {
        name: "View details for AAPL trade e1",
      }),
    );
    let dialog = await screen.findByRole("dialog", {
      name: "AAPL trade details",
    });
    let summary = within(dialog).getByRole("region", {
      name: "Trade summary",
    });
    expect(detailField(summary, "Current SL")).toHaveTextContent("$95.00");

    trades = [makeTrade({ current_sl: 97 }), makeOpenTrade()];
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["trades"] });
    });
    await waitFor(() => {
      dialog = screen.getByRole("dialog", { name: "AAPL trade details" });
      summary = within(dialog).getByRole("region", {
        name: "Trade summary",
      });
      expect(detailField(summary, "Current SL")).toHaveTextContent("$97.00");
    });

    trades = [makeOpenTrade()];
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["trades"] });
    });
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
  });

  it("opens the SL/TP modal from a trade row and patches only changed current levels", async () => {
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      const method = (config.method ?? "get").toLowerCase();
      if (url.startsWith("/v1/trackers/t1/trades")) {
        return { data: { trades: [makeTrade()] } };
      }
      if (url === "/v1/entries/e1" && method === "patch") {
        patchBodies.push(JSON.parse(String(config.data)));
        return { data: { id: "e1", warnings: [] } };
      }
      return { data: {} };
    });
    renderTradesTab();
    const table = await screen.findByRole("table", { name: "Trades" });
    const levelsButton = within(table).getByRole("button", {
      name: "Update SL/TP for AAPL trade e1",
    });
    expect(levelsButton.className).toContain("min-h-10");
    fireEvent.click(levelsButton);

    const modal = await screen.findByRole("dialog", { name: "Update SL/TP" });
    expect(within(modal).getByLabelText("Stop loss")).toHaveValue("95");
    expect(within(modal).getByLabelText("Take profit")).toHaveValue("120");
    expect(within(modal).getByLabelText("Initial stop loss")).toHaveValue("90");
    expect(within(modal).getByLabelText("Initial take profit")).toHaveValue(
      "120",
    );
    fireEvent.change(within(modal).getByLabelText("Stop loss"), {
      target: { value: "97" },
    });
    fireEvent.click(within(modal).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    expect(patchBodies).toEqual([{ stop_loss: 97 }]);
    const patch = mockRequests.find(
      (request) => (request.method ?? "get").toLowerCase() === "patch",
    );
    expect(patch?.url).toBe("/v1/entries/e1");
  });

  it("opens entry action modals from the trade drawer and keeps the drawer on nested Escape", async () => {
    installTradesApi([makeTrade()]);
    renderTradesTab();
    const table = await screen.findByRole("table", { name: "Trades" });
    fireEvent.click(
      within(table).getByRole("button", {
        name: "View details for AAPL trade e1",
      }),
    );
    let drawer = await screen.findByRole("dialog", {
      name: "AAPL trade details",
    });

    fireEvent.click(within(drawer).getByRole("button", { name: "Update SL/TP" }));
    const levelsModal = await screen.findByRole("dialog", {
      name: "Update SL/TP",
    });
    expect(within(levelsModal).getByLabelText("Stop loss")).toHaveValue("95");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => {
      expect(
        screen.queryByRole("dialog", { name: "Update SL/TP" }),
      ).not.toBeInTheDocument();
    });
    // Nested modal Escape must not close the underlying drawer.
    drawer = screen.getByRole("dialog", { name: "AAPL trade details" });
    expect(drawer).toBeInTheDocument();

    fireEvent.click(within(drawer).getByRole("button", { name: "Edit entry" }));
    let modal = await screen.findByRole("dialog", { name: "Edit entry" });
    expect(within(modal).getByLabelText("Symbol")).toHaveValue("AAPL");
    expect(within(modal).getByLabelText("Commission")).toHaveValue("1");
    fireEvent.click(within(modal).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog", { name: "Edit entry" })).not.toBeInTheDocument();

    fireEvent.click(within(drawer).getByRole("button", { name: "Delete entry" }));
    modal = await screen.findByRole("dialog", { name: "Delete entry" });
    expect(modal).toHaveTextContent("AAPL");
    fireEvent.click(within(modal).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog", { name: "Delete entry" })).not.toBeInTheDocument();
    expect(
      screen.getByRole("dialog", { name: "AAPL trade details" }),
    ).toBeInTheDocument();
  });

  it("corrects exit reason, edits an exit and deletes it from the trade drawer", async () => {
    let trades = [makeTrade()];
    const patchBodies: unknown[] = [];
    const deleteUrls: string[] = [];
    installMockApiAdapter((config) => {
      const url = config.url ?? "";
      const method = (config.method ?? "get").toLowerCase();
      if (url.startsWith("/v1/trackers/t1/trades")) {
        return { data: { trades } };
      }
      if (url === "/v1/exits/x1" && method === "patch") {
        const body = JSON.parse(String(config.data)) as Partial<Exit>;
        patchBodies.push(body);
        trades = trades.map((trade) => ({
          ...trade,
          exits: (trade.exits ?? []).map((exit) =>
            exit.id === "x1"
              ? {
                  ...exit,
                  ...(body.price !== undefined ? { price: body.price } : {}),
                  ...(body.reason !== undefined
                    ? { reason: body.reason, reason_source: "MANUAL" as const }
                    : {}),
                }
              : exit,
          ),
        }));
        return { data: trades[0].exits[0] };
      }
      if (url === "/v1/exits/x1" && method === "delete") {
        deleteUrls.push(url);
        trades = trades.map((trade) => ({
          ...trade,
          exits: (trade.exits ?? []).filter((exit) => exit.id !== "x1"),
        }));
        return { status: 204, data: undefined };
      }
      return { data: {} };
    });
    renderTradesTab();
    const table = await screen.findByRole("table", { name: "Trades" });
    fireEvent.click(
      within(table).getByRole("button", {
        name: "View details for AAPL trade e1",
      }),
    );
    let drawer = await screen.findByRole("dialog", {
      name: "AAPL trade details",
    });

    const exitTable = (): HTMLElement =>
      within(screen.getByRole("dialog", { name: "AAPL trade details" })).getByRole(
        "table",
        { name: "Exits" },
      );
    fireEvent.click(
      within(exitTable()).getByRole("button", {
        name: "Correct reason for exit x1",
      }),
    );
    let modal = await screen.findByRole("dialog", {
      name: "Correct exit reason",
    });
    fireEvent.change(within(modal).getByLabelText("Exit reason"), {
      target: { value: "SL" },
    });
    fireEvent.click(within(modal).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(
        screen.queryByRole("dialog", { name: "Correct exit reason" }),
      ).not.toBeInTheDocument();
    });
    expect(patchBodies).toEqual([{ reason: "SL" }]);
    drawer = screen.getByRole("dialog", { name: "AAPL trade details" });
    await waitFor(() => {
      expect(within(exitTable()).getByText("SL")).toBeInTheDocument();
    });

    fireEvent.click(
      within(exitTable()).getByRole("button", { name: "Edit exit x1" }),
    );
    modal = await screen.findByRole("dialog", { name: "Edit exit" });
    expect(within(modal).getByLabelText("Price")).toHaveValue("150");
    expect(within(modal).getByLabelText("Reason")).toHaveValue("SL");
    fireEvent.change(within(modal).getByLabelText("Price"), {
      target: { value: "155" },
    });
    fireEvent.click(within(modal).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(
        screen.queryByRole("dialog", { name: "Edit exit" }),
      ).not.toBeInTheDocument();
    });
    expect(patchBodies).toEqual([{ reason: "SL" }, { price: 155 }]);
    drawer = screen.getByRole("dialog", { name: "AAPL trade details" });
    await waitFor(() => {
      expect(within(exitTable()).getByText("$155.00")).toBeInTheDocument();
    });

    fireEvent.click(
      within(exitTable()).getByRole("button", { name: "Delete exit x1" }),
    );
    modal = await screen.findByRole("dialog", { name: "Delete exit" });
    expect(modal).toHaveTextContent("restored to the entry's remaining quantity");
    fireEvent.click(within(modal).getByRole("button", { name: "Delete" }));
    await waitFor(() => {
      expect(
        screen.queryByRole("dialog", { name: "Delete exit" }),
      ).not.toBeInTheDocument();
    });
    expect(deleteUrls).toEqual(["/v1/exits/x1"]);
    drawer = screen.getByRole("dialog", { name: "AAPL trade details" });
    await waitFor(() => {
      const exitsRegion = within(drawer).getByRole("region", { name: "Exits" });
      expect(within(exitsRegion).getByText("No exits recorded.")).toBeInTheDocument();
    });
  });
});
