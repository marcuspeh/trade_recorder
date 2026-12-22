import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { InternalAxiosRequestConfig } from "axios";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { CashFlow } from "../api/types";
import {
  installMockApiAdapter,
  mockRequests,
  restoreMockApiAdapter,
  setMockApiResponder,
  type MockApiResponse,
} from "../test/mockAxios";
import {
  CASH_FLOW_TYPE_LABELS,
  CashLedgerTab,
  computeRunningBalances,
} from "./CashLedgerTab";

const { toastSuccess } = vi.hoisted(() => ({ toastSuccess: vi.fn() }));

vi.mock("sonner", () => ({
  toast: { success: toastSuccess, error: vi.fn() },
}));

const ULID_PATTERN = /^[0-9A-HJKMNP-TV-Z]{26}$/;

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
      mutations: { retry: false },
    },
  });
}

function renderLedger(trackerId = "t1"): QueryClient {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>
      <CashLedgerTab trackerId={trackerId} />
    </QueryClientProvider>,
  );
  return queryClient;
}

function makeCashFlow(overrides: Partial<CashFlow> = {}): CashFlow {
  const type = overrides.type ?? "DEPOSIT";
  return {
    id: "cf1",
    tracker_id: "t1",
    type,
    amount: 1000,
    occurred_at: "2025-01-15T14:30:00Z",
    symbol: null,
    external_id: null,
    external: type === "DEPOSIT" || type === "WITHDRAWAL",
    note: null,
    created_at: "2025-01-15T14:30:00Z",
    updated_at: "2025-01-15T14:30:00Z",
    ...overrides,
  };
}

function isCashFlowList(config: InternalAxiosRequestConfig): boolean {
  return (
    (config.method ?? "get").toLowerCase() === "get" &&
    (config.url ?? "").startsWith("/v1/trackers/t1/cash-flows")
  );
}

function isPost(config: InternalAxiosRequestConfig): boolean {
  return (config.method ?? "get").toLowerCase() === "post";
}

function bodyOf(config: InternalAxiosRequestConfig): unknown {
  return JSON.parse(String(config.data));
}

function installFlows(flows: CashFlow[] | (() => CashFlow[])): void {
  installMockApiAdapter((config) => {
    if (isCashFlowList(config)) {
      return {
        data: {
          cash_flows: typeof flows === "function" ? flows() : flows,
        },
      };
    }
    return { data: {} };
  });
}

function cashFlowRows(table: HTMLElement): HTMLElement[] {
  const rows = within(table).getAllByRole("row");
  return rows.slice(1);
}

describe("computeRunningBalances", () => {
  it("sorts chronologically (occurred_at, created_at, id) and accumulates exactly", () => {
    const flows = [
      makeCashFlow({
        id: "c",
        amount: -0.05,
        occurred_at: "2025-01-03T15:00:00Z",
        created_at: "2025-01-03T15:00:00Z",
      }),
      makeCashFlow({
        id: "b",
        amount: 0.2,
        occurred_at: "2025-01-02T15:00:00Z",
        created_at: "2025-01-02T15:00:00Z",
      }),
      makeCashFlow({
        id: "a",
        amount: 0.1,
        occurred_at: "2025-01-01T15:00:00Z",
        created_at: "2025-01-01T15:00:00Z",
      }),
    ];
    const rows = computeRunningBalances(flows);
    expect(rows.map((row) => row.flow.id)).toEqual(["a", "b", "c"]);
    expect(rows.map((row) => row.balance)).toEqual([0.1, 0.3, 0.25]);
    expect(rows[1].balance).toBe(0.3);
  });

  it("keeps 6dp precision in integer micro-units and avoids float drift", () => {
    const rows = computeRunningBalances([
      makeCashFlow({ id: "m1", amount: 0.1, occurred_at: "2025-01-01T15:00:00Z" }),
      makeCashFlow({ id: "m2", amount: 0.2, occurred_at: "2025-01-02T15:00:00Z" }),
      makeCashFlow({
        id: "m3",
        type: "WITHDRAWAL",
        amount: -0.3,
        occurred_at: "2025-01-03T15:00:00Z",
      }),
      makeCashFlow({ id: "m4", amount: 0.000001, occurred_at: "2025-01-04T15:00:00Z" }),
      makeCashFlow({ id: "m5", amount: 0.000002, occurred_at: "2025-01-05T15:00:00Z" }),
    ]);
    expect(rows.map((row) => row.balance)).toEqual([
      0.1,
      0.3,
      0,
      0.000001,
      0.000003,
    ]);
    expect(rows[2].balance).toBe(0);
    expect(rows[4].balance).toBe(0.000003);
  });

  it("breaks ties by occurred_at, then created_at, then id", () => {
    const occurred = "2025-02-01T15:00:00Z";
    const rows = computeRunningBalances([
      makeCashFlow({
        id: "z",
        occurred_at: occurred,
        created_at: "2025-02-01T15:00:02Z",
      }),
      makeCashFlow({
        id: "y",
        occurred_at: occurred,
        created_at: "2025-02-01T15:00:01Z",
      }),
      makeCashFlow({
        id: "b",
        occurred_at: occurred,
        created_at: "2025-02-01T15:00:00Z",
      }),
      makeCashFlow({
        id: "a",
        occurred_at: occurred,
        created_at: "2025-02-01T15:00:00Z",
      }),
    ]);
    expect(rows.map((row) => row.flow.id)).toEqual(["a", "b", "y", "z"]);
  });
});

describe("CashLedgerTab", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("orders flows chronologically and shows running balances and current balance", async () => {
    installFlows([
      makeCashFlow({
        id: "c",
        type: "WITHDRAWAL",
        amount: -0.05,
        symbol: "CCC",
        occurred_at: "2025-01-03T15:00:00Z",
        created_at: "2025-01-03T15:00:00Z",
      }),
      makeCashFlow({
        id: "b",
        type: "DEPOSIT",
        amount: 0.2,
        symbol: "BBB",
        occurred_at: "2025-01-02T15:00:00Z",
        created_at: "2025-01-02T15:00:00Z",
      }),
      makeCashFlow({
        id: "a",
        type: "DEPOSIT",
        amount: 0.1,
        symbol: "AAA",
        occurred_at: "2025-01-01T15:00:00Z",
        created_at: "2025-01-01T15:00:00Z",
      }),
    ]);
    renderLedger();

    const table = await screen.findByRole("table", { name: "Cash ledger" });
    const rows = cashFlowRows(table);
    expect(rows).toHaveLength(3);
    expect(rows[0]).toHaveTextContent("AAA");
    expect(rows[0]).toHaveTextContent("+$0.10");
    expect(rows[0]).toHaveTextContent("$0.10");
    expect(rows[1]).toHaveTextContent("BBB");
    expect(rows[1]).toHaveTextContent("+$0.20");
    expect(rows[1]).toHaveTextContent("$0.30");
    expect(rows[2]).toHaveTextContent("CCC");
    expect(rows[2]).toHaveTextContent("-$0.05");
    expect(rows[2]).toHaveTextContent("$0.25");

    expect(screen.getByText("Current balance").parentElement).toHaveTextContent(
      "$0.25",
    );
    expect(screen.getByText("3 cash flows")).toBeInTheDocument();
  });

  it("formats 6-decimal amounts and balances in the table", async () => {
    installFlows([
      makeCashFlow({
        id: "m1",
        amount: 0.000001,
        occurred_at: "2025-01-01T15:00:00Z",
      }),
      makeCashFlow({
        id: "m2",
        type: "DIVIDEND",
        amount: 0.000002,
        occurred_at: "2025-01-02T15:00:00Z",
      }),
    ]);
    renderLedger();

    const table = await screen.findByRole("table", { name: "Cash ledger" });
    const rows = cashFlowRows(table);
    expect(rows[0]).toHaveTextContent("+$0.000001");
    expect(rows[0]).toHaveTextContent("$0.000001");
    expect(rows[1]).toHaveTextContent("+$0.000002");
    expect(rows[1]).toHaveTextContent("$0.000003");
    expect(screen.getByText("Current balance").parentElement).toHaveTextContent(
      "$0.000003",
    );
  });

  it("renders type, external indicator, symbol, note, occurred_at and actions for every type", async () => {
    const deposit = makeCashFlow({
      id: "cf-dep",
      type: "DEPOSIT",
      amount: 1500,
      symbol: "AAPL",
      note: "Initial funding",
      occurred_at: "2025-01-10T15:00:00Z",
    });
    const withdrawal = makeCashFlow({
      id: "cf-wd",
      type: "WITHDRAWAL",
      amount: -200,
      occurred_at: "2025-01-11T15:00:00Z",
    });
    const dividend = makeCashFlow({
      id: "cf-div",
      type: "DIVIDEND",
      amount: 25.5,
      symbol: "MSFT",
      occurred_at: "2025-01-12T15:00:00Z",
    });
    const adjustment = makeCashFlow({
      id: "cf-adj",
      type: "ADJUSTMENT",
      amount: -10.25,
      note: "Fee correction",
      occurred_at: "2025-01-13T15:00:00Z",
    });
    installFlows([deposit, withdrawal, dividend, adjustment]);
    renderLedger();

    const table = await screen.findByRole("table", { name: "Cash ledger" });
    expect(within(table).getAllByText("External")).toHaveLength(2);

    const depositRow = within(table)
      .getByText("AAPL")
      .closest("tr") as HTMLElement;
    expect(
      within(depositRow).getByText(CASH_FLOW_TYPE_LABELS.DEPOSIT),
    ).toBeInTheDocument();
    expect(within(depositRow).getByText("External")).toHaveAttribute(
      "title",
      "External flow (deposit or withdrawal)",
    );
    expect(within(depositRow).getByText("Initial funding")).toBeInTheDocument();
    expect(within(depositRow).getByText("Jan 10, 2025, 10:00 AM ET")).toBeInTheDocument();
    const depositAmount = within(depositRow).getByText("+$1,500.00");
    expect(depositAmount.className).toContain("text-emerald-600");
    expect(within(depositRow).getByText("$1,500.00")).toBeInTheDocument();
    // External flows remain editable/deletable (backend allows it).
    expect(
      within(depositRow).getByRole("button", {
        name: "Edit cash flow cf-dep",
      }),
    ).not.toBeDisabled();
    expect(
      within(depositRow).getByRole("button", {
        name: "Delete cash flow cf-dep",
      }),
    ).not.toBeDisabled();

    const withdrawalRow = within(table)
      .getByText(CASH_FLOW_TYPE_LABELS.WITHDRAWAL)
      .closest("tr") as HTMLElement;
    expect(within(withdrawalRow).getByText("External")).toBeInTheDocument();
    expect(within(withdrawalRow).getByText("-$200.00").className).toContain(
      "text-red-600",
    );
    expect(within(withdrawalRow).getByText("$1,300.00")).toBeInTheDocument();
    expect(within(withdrawalRow).getAllByText("—").length).toBeGreaterThanOrEqual(
      2,
    );

    const dividendRow = within(table)
      .getByText(CASH_FLOW_TYPE_LABELS.DIVIDEND)
      .closest("tr") as HTMLElement;
    expect(within(dividendRow).queryByText("External")).not.toBeInTheDocument();
    expect(within(dividendRow).getByText("MSFT")).toBeInTheDocument();
    expect(within(dividendRow).getByText("$1,325.50")).toBeInTheDocument();

    const adjustmentRow = within(table)
      .getByText(CASH_FLOW_TYPE_LABELS.ADJUSTMENT)
      .closest("tr") as HTMLElement;
    expect(within(adjustmentRow).queryByText("External")).not.toBeInTheDocument();
    expect(within(adjustmentRow).getByText("Fee correction")).toBeInTheDocument();
    expect(within(adjustmentRow).getByText("-$10.25").className).toContain(
      "text-red-600",
    );
    expect(within(adjustmentRow).getByText("$1,315.25")).toBeInTheDocument();
    expect(
      within(adjustmentRow).getByRole("button", {
        name: "Edit cash flow cf-adj",
      }),
    ).toBeInTheDocument();
  });

  it("shows a loading state while cash flows are pending", async () => {
    let resolveFlows!: (value: { data: { cash_flows: CashFlow[] } }) => void;
    const pending = new Promise<{ data: { cash_flows: CashFlow[] } }>(
      (resolve) => {
        resolveFlows = resolve;
      },
    );
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return pending;
      return { data: {} };
    });
    renderLedger();

    expect(screen.getByRole("status")).toHaveTextContent(
      "Loading cash ledger…",
    );
    await act(async () => {
      resolveFlows({ data: { cash_flows: [makeCashFlow()] } });
      await pending;
    });
    const table = await screen.findByRole("table", { name: "Cash ledger" });
    expect(within(table).getByText("Deposit")).toBeInTheDocument();
  });

  it("shows an empty state with zero current balance", async () => {
    installFlows([]);
    renderLedger();

    await screen.findByText("No cash flows yet.");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.getByText("Current balance").parentElement).toHaveTextContent(
      "$0.00",
    );
    expect(screen.getByText("0 cash flows")).toBeInTheDocument();
  });

  it("shows an error banner and retries loading cash flows", async () => {
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) {
        return {
          status: 500,
          data: { error: "internal_error", message: "Cash ledger unavailable" },
        };
      }
      return { data: {} };
    });
    renderLedger();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Cash ledger unavailable");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    const before = mockRequests.length;
    setMockApiResponder((config) => {
      if (isCashFlowList(config)) {
        return { data: { cash_flows: [makeCashFlow()] } };
      }
      return { data: {} };
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    const table = await screen.findByRole("table", { name: "Cash ledger" });
    expect(within(table).getByText("Deposit")).toBeInTheDocument();
    expect(mockRequests.length).toBeGreaterThan(before);
  });

  it("opens an accessible create modal, prefills NY time, locks scroll and resets on close", async () => {
    installFlows([]);
    renderLedger();
    await screen.findByText("No cash flows yet.");

    const trigger = screen.getByRole("button", { name: "Add cash flow" });
    trigger.focus();
    fireEvent.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveFocus();
    expect(document.body.style.overflow).toBe("hidden");
    expect(dialog).toHaveAccessibleDescription(
      "Record a deposit, withdrawal, dividend or adjustment.",
    );

    const type = within(dialog).getByLabelText("Type");
    const amount = within(dialog).getByLabelText("Amount");
    const occurred = within(dialog).getByLabelText("Occurred at");
    const symbol = within(dialog).getByLabelText("Symbol");
    const note = within(dialog).getByLabelText("Note");
    expect(type).toHaveValue("DEPOSIT");
    expect(amount).toHaveValue("");
    expect(occurred.getAttribute("value") ?? "").toMatch(
      /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/,
    );
    expect(symbol).toHaveValue("");
    expect(note).toHaveValue("");

    fireEvent.change(amount, { target: { value: "123" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.body.style.overflow).toBe("");
    expect(trigger).toHaveFocus();

    // Reopening resets entered values; Escape closes and restores focus.
    fireEvent.click(trigger);
    let reopened = await screen.findByRole("dialog", { name: "Add cash flow" });
    expect(within(reopened).getByLabelText("Amount")).toHaveValue("");
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();

    fireEvent.click(trigger);
    reopened = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.click(screen.getByTestId("modal-backdrop"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("validates create fields inline, including DST gap times, without sending a request", async () => {
    installFlows([]);
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    const save = within(dialog).getByRole("button", { name: "Save" });
    const amount = within(dialog).getByLabelText("Amount");
    const type = within(dialog).getByLabelText("Type");
    const occurred = within(dialog).getByLabelText("Occurred at");

    fireEvent.click(save);
    expect(within(dialog).getByText("Amount is required")).toBeInTheDocument();
    expect(amount).toHaveAttribute("aria-invalid", "true");

    fireEvent.change(amount, { target: { value: "-5" } });
    fireEvent.click(save);
    expect(
      within(dialog).getByText("Deposit amount must be greater than 0"),
    ).toBeInTheDocument();

    fireEvent.change(type, { target: { value: "WITHDRAWAL" } });
    fireEvent.change(amount, { target: { value: "0" } });
    fireEvent.click(save);
    expect(
      within(dialog).getByText("Withdrawal amount must be non-zero"),
    ).toBeInTheDocument();

    fireEvent.change(type, { target: { value: "DIVIDEND" } });
    fireEvent.change(amount, { target: { value: "-1" } });
    fireEvent.click(save);
    expect(
      within(dialog).getByText("Dividend amount must be greater than 0"),
    ).toBeInTheDocument();

    fireEvent.change(type, { target: { value: "ADJUSTMENT" } });
    fireEvent.change(amount, { target: { value: "abc" } });
    fireEvent.click(save);
    expect(
      within(dialog).getByText("Amount must be a number"),
    ).toBeInTheDocument();

    // 02:30 on the 2026 spring-forward date does not exist in New York.
    fireEvent.change(amount, { target: { value: "10" } });
    fireEvent.change(occurred, { target: { value: "2026-03-08T02:30" } });
    fireEvent.click(save);
    expect(
      within(dialog).getByText("Enter a valid date and time"),
    ).toBeInTheDocument();
    expect(occurred).toHaveAttribute("aria-invalid", "true");

    // Editing a field clears its inline error.
    fireEvent.change(occurred, { target: { value: "2025-01-15T09:30" } });
    expect(
      within(dialog).queryByText("Enter a valid date and time"),
    ).not.toBeInTheDocument();
    expect(occurred).not.toHaveAttribute("aria-invalid");

    expect(mockRequests.filter(isPost)).toHaveLength(0);
  });

  it("creates a cash flow with normalized payload, ULID idempotency key and success toast", async () => {
    const created = makeCashFlow({
      id: "cf-new",
      type: "WITHDRAWAL",
      amount: -250,
      occurred_at: "2025-01-15T14:30:00Z",
      symbol: "SPY",
      note: "cash out",
    });
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) {
        return { data: { cash_flows: [] } };
      }
      if (isPost(config)) {
        return { status: 201, data: created };
      }
      return { data: {} };
    });
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Type"), {
      target: { value: "WITHDRAWAL" },
    });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "250" },
    });
    fireEvent.change(within(dialog).getByLabelText("Occurred at"), {
      target: { value: "2025-01-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: " spy " },
    });
    fireEvent.change(within(dialog).getByLabelText("Note"), {
      target: { value: " cash out " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    const post = mockRequests.find(isPost);
    expect(post).toBeDefined();
    expect(post?.url).toBe("/v1/trackers/t1/cash-flows");
    expect(bodyOf(post!)).toEqual({
      type: "WITHDRAWAL",
      amount: -250,
      occurred_at: "2025-01-15T14:30:00Z",
      symbol: "SPY",
      note: "cash out",
    });
    const key = post?.headers.get("Idempotency-Key");
    expect(String(key)).toMatch(ULID_PATTERN);
    expect(post?.headers.get("X-Actor")).toBe("ui");
    expect(toastSuccess).toHaveBeenCalledWith("Cash flow added");
  });

  it("reuses the same Idempotency-Key when retrying a failed create", async () => {
    let attempts = 0;
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [] } };
      if (isPost(config)) {
        attempts++;
        if (attempts === 1) {
          return {
            status: 500,
            data: { error: "internal_error", message: "Temporary failure" },
          };
        }
        return {
          status: 201,
          data: makeCashFlow({ id: "cf-new", amount: 10 }),
        };
      }
      return { data: {} };
    });
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "10" },
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);

    await within(dialog).findByRole("alert");
    expect(screen.getByRole("dialog")).toBeInTheDocument();

    fireEvent.click(save);
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    const posts = mockRequests.filter(isPost);
    expect(posts).toHaveLength(2);
    const firstKey = posts[0].headers.get("Idempotency-Key");
    const secondKey = posts[1].headers.get("Idempotency-Key");
    expect(String(firstKey)).toMatch(ULID_PATTERN);
    expect(secondKey).toBe(firstKey);
    expect(toastSuccess).toHaveBeenCalledWith("Cash flow added");
  });

  it("generates a new Idempotency-Key after closing and reopening the create modal", async () => {
    let attempts = 0;
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [] } };
      if (isPost(config)) {
        attempts++;
        if (attempts === 1) {
          return {
            status: 500,
            data: { error: "internal_error", message: "Temporary failure" },
          };
        }
        return {
          status: 201,
          data: makeCashFlow({ id: "cf-new", amount: 10 }),
        };
      }
      return { data: {} };
    });
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    let dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "10" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await within(dialog).findByRole("alert");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "10" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    const posts = mockRequests.filter(isPost);
    expect(posts).toHaveLength(2);
    const firstKey = posts[0].headers.get("Idempotency-Key");
    const secondKey = posts[1].headers.get("Idempotency-Key");
    expect(String(firstKey)).toMatch(ULID_PATTERN);
    expect(String(secondKey)).toMatch(ULID_PATTERN);
    expect(secondKey).not.toBe(firstKey);
  });

  it("disables Save while pending and prevents double submission", async () => {
    let resolvePost!: (value: MockApiResponse) => void;
    const pendingPost = new Promise<MockApiResponse>((resolve) => {
      resolvePost = resolve;
    });
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [] } };
      if (isPost(config)) return pendingPost;
      return { data: {} };
    });
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "10" },
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);
    fireEvent.click(save);

    await waitFor(() => {
      expect(save).toBeDisabled();
    });
    expect(save).toHaveAttribute("aria-busy", "true");
    expect(mockRequests.filter(isPost)).toHaveLength(1);

    await act(async () => {
      resolvePost({ status: 201, data: makeCashFlow({ id: "cf-new", amount: 10 }) });
      await pendingPost;
    });
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    expect(mockRequests.filter(isPost)).toHaveLength(1);
    expect(toastSuccess).toHaveBeenCalledTimes(1);
  });

  it("surfaces a 400 validation field error inline and keeps the modal open", async () => {
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [] } };
      if (isPost(config)) {
        return {
          status: 400,
          data: {
            error: "validation_error",
            message: "deposit amount must be > 0",
            details: { field: "amount" },
          },
        };
      }
      return { data: {} };
    });
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "10" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await within(dialog).findByText("deposit amount must be > 0");
    expect(within(dialog).getByLabelText("Amount")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Save" })).not.toBeDisabled();
    expect(toastSuccess).not.toHaveBeenCalled();

    // Editing the field clears the server error inline.
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "11" },
    });
    expect(
      within(dialog).queryByText("deposit amount must be > 0"),
    ).not.toBeInTheDocument();
  });

  it("surfaces 409 and 422 server errors as a general inline banner", async () => {
    let nextError: MockApiResponse = {
      status: 409,
      data: {
        error: "idempotency_conflict",
        message: "external_id was already used with a different request",
      },
    };
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [] } };
      if (isPost(config)) return nextError;
      return { data: {} };
    });
    renderLedger();
    await screen.findByText("No cash flows yet.");

    fireEvent.click(screen.getByRole("button", { name: "Add cash flow" }));
    const dialog = await screen.findByRole("dialog", { name: "Add cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: "10" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    let alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent(
      "external_id was already used with a different request",
    );
    expect(screen.getByRole("dialog")).toBeInTheDocument();

    nextError = {
      status: 422,
      data: {
        error: "over_closing",
        message: "over-closing: requested 10, available 2",
        details: { requested_quantity: "10", available_quantity: "2" },
      },
    };
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      alert = within(dialog).getByRole("alert");
      expect(alert).toHaveTextContent(
        "over-closing: requested 10, available 2",
      );
    });
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("prefills edit fields and patches only changed fields with null clears and NY conversions", async () => {
    const flow = makeCashFlow({
      id: "cf1",
      type: "DEPOSIT",
      amount: 1000,
      occurred_at: "2025-01-15T14:30:00Z",
      symbol: "SPY",
      note: "initial",
    });
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [flow] } };
      if (
        (config.method ?? "get").toLowerCase() === "patch" &&
        config.url === "/v1/cash-flows/cf1"
      ) {
        patchBodies.push(bodyOf(config));
        return {
          data: {
            ...flow,
            occurred_at: "2025-07-15T13:30:00Z",
            symbol: null,
            note: "updated",
          },
        };
      }
      return { data: {} };
    });
    renderLedger();
    const table = await screen.findByRole("table", { name: "Cash ledger" });

    fireEvent.click(
      within(table).getByRole("button", { name: "Edit cash flow cf1" }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Edit cash flow" });
    expect(within(dialog).getByLabelText("Type")).toHaveValue("DEPOSIT");
    expect(within(dialog).getByLabelText("Amount")).toHaveValue("1000");
    // 14:30 UTC in January is 09:30 EST.
    expect(within(dialog).getByLabelText("Occurred at")).toHaveValue(
      "2025-01-15T09:30",
    );
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("SPY");
    expect(within(dialog).getByLabelText("Note")).toHaveValue("initial");

    // July 09:30 is EDT (UTC-4) -> 13:30Z; clearing symbol sends null.
    fireEvent.change(within(dialog).getByLabelText("Occurred at"), {
      target: { value: "2025-07-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: "" },
    });
    fireEvent.change(within(dialog).getByLabelText("Note"), {
      target: { value: " updated " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    expect(patchBodies).toEqual([
      {
        occurred_at: "2025-07-15T13:30:00Z",
        symbol: null,
        note: "updated",
      },
    ]);
    const patchRequest = mockRequests.find(
      (request) => (request.method ?? "get").toLowerCase() === "patch",
    );
    expect(patchRequest?.url).toBe("/v1/cash-flows/cf1");
    expect(patchRequest?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("Cash flow updated");
  });

  it("treats whitespace/case-only edit changes as no-ops and sends no patch", async () => {
    const flow = makeCashFlow({
      id: "cf1",
      type: "DEPOSIT",
      amount: 1000,
      occurred_at: "2025-01-15T14:30:00Z",
      symbol: "SPY",
      note: "initial",
    });
    let patchCount = 0;
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [flow] } };
      if ((config.method ?? "get").toLowerCase() === "patch") {
        patchCount++;
        return { data: flow };
      }
      return { data: {} };
    });
    renderLedger();
    const table = await screen.findByRole("table", { name: "Cash ledger" });

    fireEvent.click(
      within(table).getByRole("button", { name: "Edit cash flow cf1" }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Edit cash flow" });
    fireEvent.change(within(dialog).getByLabelText("Amount"), {
      target: { value: " 1000.000000 " },
    });
    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: " spy " },
    });
    fireEvent.change(within(dialog).getByLabelText("Note"), {
      target: { value: " initial " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchCount).toBe(0);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("validates edit patches against merged current state and sends only changed values", async () => {
    const flow = makeCashFlow({
      id: "cf-wd",
      type: "WITHDRAWAL",
      amount: -250,
      occurred_at: "2025-01-15T14:30:00Z",
    });
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [flow] } };
      if ((config.method ?? "get").toLowerCase() === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: { ...flow, amount: -300 } };
      }
      return { data: {} };
    });
    renderLedger();
    const table = await screen.findByRole("table", { name: "Cash ledger" });

    fireEvent.click(
      within(table).getByRole("button", { name: "Edit cash flow cf-wd" }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Edit cash flow" });
    const type = within(dialog).getByLabelText("Type");
    const amount = within(dialog).getByLabelText("Amount");
    const save = within(dialog).getByRole("button", { name: "Save" });

    // No changes -> form-level error, no request.
    fireEvent.click(save);
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchBodies).toHaveLength(0);

    // Changing only type re-validates the stored negative amount against DEPOSIT.
    fireEvent.change(type, { target: { value: "DEPOSIT" } });
    fireEvent.click(save);
    expect(
      await within(dialog).findByText("Deposit amount must be greater than 0"),
    ).toBeInTheDocument();
    expect(amount).toHaveAttribute("aria-invalid", "true");
    expect(patchBodies).toHaveLength(0);

    // Revert type; positive magnitude is normalized negative for WITHDRAWAL.
    fireEvent.change(type, { target: { value: "WITHDRAWAL" } });
    fireEvent.change(amount, { target: { value: "300" } });
    fireEvent.click(save);
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    expect(patchBodies).toEqual([{ amount: -300 }]);
  });

  it("confirms delete, disables while pending, deletes and toasts success", async () => {
    const flow = makeCashFlow({
      id: "cf1",
      type: "DEPOSIT",
      amount: 1000,
      occurred_at: "2025-01-15T14:30:00Z",
      symbol: "SPY",
      note: "Initial funding",
    });
    let resolveDelete!: (value: MockApiResponse) => void;
    const pendingDelete = new Promise<MockApiResponse>((resolve) => {
      resolveDelete = resolve;
    });
    let deleteMethod = "delete";
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [flow] } };
      if ((config.method ?? "get").toLowerCase() === "delete") {
        deleteMethod = "delete-called";
        return pendingDelete;
      }
      return { data: {} };
    });
    renderLedger();
    const table = await screen.findByRole("table", { name: "Cash ledger" });

    fireEvent.click(
      within(table).getByRole("button", { name: "Delete cash flow cf1" }),
    );
    let dialog = await screen.findByRole("dialog", { name: "Delete cash flow" });
    expect(dialog).toHaveTextContent("Deposit");
    expect(dialog).toHaveTextContent("+$1,000.00");
    expect(dialog).toHaveTextContent("Jan 15, 2025, 9:30 AM ET");
    expect(dialog).toHaveTextContent("SPY");
    expect(dialog).toHaveTextContent("Initial funding");
    expect(dialog).toHaveTextContent("soft-deleted");

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(deleteMethod).toBe("delete");
    expect(
      mockRequests.some(
        (request) => (request.method ?? "get").toLowerCase() === "delete",
      ),
    ).toBe(false);

    fireEvent.click(
      within(table).getByRole("button", { name: "Delete cash flow cf1" }),
    );
    dialog = await screen.findByRole("dialog", { name: "Delete cash flow" });
    const confirm = within(dialog).getByRole("button", { name: "Delete" });
    fireEvent.click(confirm);
    fireEvent.click(confirm);
    await waitFor(() => {
      expect(confirm).toBeDisabled();
    });
    expect(confirm).toHaveAttribute("aria-busy", "true");
    expect(
      mockRequests.filter(
        (request) => (request.method ?? "get").toLowerCase() === "delete",
      ),
    ).toHaveLength(1);

    await act(async () => {
      resolveDelete({ status: 204, data: undefined });
      await pendingDelete;
    });
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    const deleteRequest = mockRequests.find(
      (request) => (request.method ?? "get").toLowerCase() === "delete",
    );
    expect(deleteRequest?.url).toBe("/v1/cash-flows/cf1");
    expect(deleteRequest?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("Cash flow deleted");
  });

  it("keeps the delete modal open with an inline error when deletion fails", async () => {
    const flow = makeCashFlow({ id: "cf1" });
    installMockApiAdapter((config) => {
      if (isCashFlowList(config)) return { data: { cash_flows: [flow] } };
      if ((config.method ?? "get").toLowerCase() === "delete") {
        return {
          status: 500,
          data: { error: "internal_error", message: "Delete failed" },
        };
      }
      return { data: {} };
    });
    renderLedger();
    const table = await screen.findByRole("table", { name: "Cash ledger" });

    fireEvent.click(
      within(table).getByRole("button", { name: "Delete cash flow cf1" }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Delete cash flow" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Delete failed");
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).not.toBeDisabled();
    expect(toastSuccess).not.toHaveBeenCalled();
  });
});
