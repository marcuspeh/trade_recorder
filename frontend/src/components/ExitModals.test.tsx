import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import type { ReactElement } from "react";
import type { InternalAxiosRequestConfig } from "axios";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Exit } from "../api/types";
import {
  installMockApiAdapter,
  mockRequests,
  restoreMockApiAdapter,
  type MockApiResponse,
} from "../test/mockAxios";
import {
  DeleteExitModal,
  ExitCreateModal,
  ExitEditModal,
  ExitReasonModal,
  type ExitLot,
} from "./ExitModals";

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

function makeExit(overrides: Partial<Exit> = {}): Exit {
  return {
    id: "x1",
    tracker_id: "t1",
    entry_id: "e1",
    external_id: null,
    quantity: 10,
    price: 150,
    exit_time: "2026-01-15T14:30:00Z",
    commission: 2,
    reason: "TP",
    reason_source: "INFERRED",
    source: "manual",
    realized_pnl: 498,
    realized_r: 2.49,
    notes: "target hit",
    created_at: "2026-01-15T14:30:00Z",
    updated_at: "2026-01-15T14:30:00Z",
    ...overrides,
  };
}

const LOTS: ExitLot[] = [
  {
    entry_id: "e1",
    symbol: "AAPL",
    side: "LONG",
    quantity: 10,
    remaining_quantity: 6,
    entry_time: "2026-01-02T15:00:00Z",
  },
  {
    entry_id: "e2",
    symbol: "AAPL",
    side: "LONG",
    quantity: 5,
    remaining_quantity: 4,
    entry_time: "2026-01-03T15:00:00Z",
  },
  {
    entry_id: "e3",
    symbol: "TSLA",
    side: "SHORT",
    quantity: 5,
    remaining_quantity: 5,
    entry_time: "2026-01-04T15:00:00Z",
  },
];

function method(config: InternalAxiosRequestConfig): string {
  return (config.method ?? "get").toLowerCase();
}

function bodyOf(config: InternalAxiosRequestConfig): unknown {
  return JSON.parse(String(config.data));
}

function renderModal(element: ReactElement): QueryClient {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>{element}</QueryClientProvider>,
  );
  return queryClient;
}

function ExitCreateHarness({
  preselectedEntryId = "e1",
}: {
  preselectedEntryId?: string;
}): ReactElement {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open add exit
      </button>
      {open ? (
        <ExitCreateModal
          trackerId="t1"
          lots={LOTS}
          preselectedEntryId={preselectedEntryId}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </>
  );
}

describe("ExitCreateModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("uses the lot picker with preselected remaining quantity and posts entry_id payload", async () => {
    let postedBody: unknown = null;
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        postedBody = bodyOf(config);
        return {
          status: 201,
          data: {
            allocations: [
              makeExit({ id: "x-new", entry_id: "e1", quantity: 4 }),
            ],
            created: true,
          },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal
        trackerId="t1"
        lots={LOTS}
        preselectedEntryId="e1"
        onClose={onClose}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("lot");
    const lotSelect = within(dialog).getByLabelText("Lot");
    expect(lotSelect).toHaveValue("e1");
    expect(
      within(lotSelect).getByRole("option", {
        name: /AAPL Long · 6 of 10 remaining · e1/,
      }),
    ).toBeInTheDocument();
    expect(dialog).toHaveTextContent(
      "Remaining quantity: 6 of 10 · AAPL LONG",
    );

    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "4" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "150" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "2" },
    });
    fireEvent.change(within(dialog).getByLabelText("Reason"), {
      target: { value: "TP" },
    });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: " scale out " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(postedBody).toEqual({
      quantity: 4,
      price: 150,
      executed_at: "2026-01-15T14:30:00Z",
      commission: 2,
      reason: "TP",
      notes: "scale out",
      entry_id: "e1",
    });
    const post = mockRequests.find((r) => method(r) === "post");
    expect(post?.url).toBe("/v1/trackers/t1/exits");
    expect(String(post?.headers.get("Idempotency-Key"))).toMatch(ULID_PATTERN);
    expect(post?.headers.get("X-Actor")).toBe("ui");
    expect(toastSuccess).toHaveBeenCalledWith("Exit added");
  });

  it("defaults to FIFO by symbol, updates available quantity and posts symbol payload without reason", async () => {
    let postedBody: unknown = null;
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        postedBody = bodyOf(config);
        return {
          status: 201,
          data: {
            allocations: [
              makeExit({ id: "x1", entry_id: "e1", quantity: 6 }),
              makeExit({ id: "x2", entry_id: "e2", quantity: 2 }),
            ],
            created: true,
          },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal trackerId="t1" lots={LOTS} onClose={onClose} />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("fifo");
    const symbolSelect = within(dialog).getByLabelText("Symbol");
    expect(symbolSelect).toHaveValue("AAPL");
    expect(dialog).toHaveTextContent(
      "Available across 2 open lots for AAPL: 10. FIFO closes oldest lots first.",
    );

    fireEvent.change(symbolSelect, { target: { value: "TSLA" } });
    expect(dialog).toHaveTextContent(
      "Available across 1 open lot for TSLA: 5. FIFO closes oldest lots first.",
    );
    fireEvent.change(symbolSelect, { target: { value: "AAPL" } });

    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "8" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "160" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "1.2" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(postedBody).toEqual({
      quantity: 8,
      price: 160,
      executed_at: "2026-01-15T14:30:00Z",
      commission: 1.2,
      symbol: "AAPL",
    });
    expect(toastSuccess).toHaveBeenCalledWith(
      "Exit added across 2 lots (8 total)",
    );
  });

  it("allows switching FIFO to a specific lot and updates the availability text", async () => {
    let postedBody: unknown = null;
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        postedBody = bodyOf(config);
        return {
          status: 201,
          data: {
            allocations: [makeExit({ id: "x-new", entry_id: "e2" })],
            created: true,
          },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal trackerId="t1" lots={LOTS} onClose={onClose} />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    fireEvent.change(within(dialog).getByLabelText("Match mode"), {
      target: { value: "lot" },
    });
    const lotSelect = within(dialog).getByLabelText("Lot");
    expect(lotSelect).toHaveValue("e1");
    fireEvent.change(lotSelect, { target: { value: "e2" } });
    expect(dialog).toHaveTextContent(
      "Remaining quantity: 4 of 5 · AAPL LONG",
    );

    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "2" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "150" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(postedBody).toEqual({
      quantity: 2,
      price: 150,
      executed_at: "2026-01-15T14:30:00Z",
      commission: 0,
      entry_id: "e2",
    });
  });

  it("validates required fields and blocks quantities above the selected available quantity", () => {
    installMockApiAdapter();
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal
        trackerId="t1"
        lots={LOTS}
        preselectedEntryId="e1"
        onClose={onClose}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);
    expect(within(dialog).getByText("Quantity is required")).toBeInTheDocument();
    expect(within(dialog).getByText("Price is required")).toBeInTheDocument();

    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "7" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "150" },
    });
    fireEvent.click(save);
    expect(
      within(dialog).getByText(
        "Requested quantity 7 exceeds available quantity 6.",
      ),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Quantity")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(0);

    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "6" },
    });
    expect(
      within(dialog).queryByText(
        "Requested quantity 7 exceeds available quantity 6.",
      ),
    ).not.toBeInTheDocument();
  });

  it("syncs mode/selection when preselected lots arrive after mount", async () => {
    let postedBody: unknown = null;
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        postedBody = bodyOf(config);
        return {
          status: 201,
          data: {
            allocations: [makeExit({ id: "x-new", entry_id: "e2", quantity: 2 })],
            created: true,
          },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    const { rerender } = render(
      <QueryClientProvider client={queryClient}>
        <ExitCreateModal
          trackerId="t1"
          lots={[]}
          preselectedEntryId="e2"
          onClose={onClose}
        />
      </QueryClientProvider>,
    );
    let dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("fifo");

    rerender(
      <QueryClientProvider client={queryClient}>
        <ExitCreateModal
          trackerId="t1"
          lots={LOTS}
          preselectedEntryId="e2"
          onClose={onClose}
        />
      </QueryClientProvider>,
    );
    dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("lot");
    expect(within(dialog).getByLabelText("Lot")).toHaveValue("e2");
    expect(dialog).toHaveTextContent("Remaining quantity: 4 of 5");

    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "2" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "150" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(postedBody).toMatchObject({ entry_id: "e2", quantity: 2 });
  });

  it("preselects a lot that only appears in a later lots update", () => {
    const onClose = vi.fn();
    const queryClient = makeClient();
    const initialLots = LOTS.filter((lot) => lot.entry_id !== "e2");
    const { rerender } = render(
      <QueryClientProvider client={queryClient}>
        <ExitCreateModal
          trackerId="t1"
          lots={initialLots}
          preselectedEntryId="e2"
          onClose={onClose}
        />
      </QueryClientProvider>,
    );
    let dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("fifo");

    rerender(
      <QueryClientProvider client={queryClient}>
        <ExitCreateModal
          trackerId="t1"
          lots={LOTS}
          preselectedEntryId="e2"
          onClose={onClose}
        />
      </QueryClientProvider>,
    );
    dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("lot");
    expect(within(dialog).getByLabelText("Lot")).toHaveValue("e2");
  });

  it("defaults FIFO symbol and lot picker once lots arrive", () => {
    const queryClient = makeClient();
    const { rerender } = render(
      <QueryClientProvider client={queryClient}>
        <ExitCreateModal trackerId="t1" lots={[]} onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    let dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("fifo");
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("");

    rerender(
      <QueryClientProvider client={queryClient}>
        <ExitCreateModal trackerId="t1" lots={LOTS} onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Match mode")).toHaveValue("fifo");
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("AAPL");
    fireEvent.change(within(dialog).getByLabelText("Match mode"), {
      target: { value: "lot" },
    });
    expect(within(dialog).getByLabelText("Lot")).toHaveValue("e1");
  });

  it("requires a matcher when no open lots exist", () => {
    installMockApiAdapter();
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal trackerId="t1" lots={[]} onClose={onClose} />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(dialog).toHaveTextContent("No open lots available.");
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "1" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "10" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    const alert = within(dialog).getByRole("alert");
    expect(alert).toHaveTextContent(
      "Provide an entry ID, order reference, or symbol to match an entry",
    );
    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(0);
  });

  it("surfaces 422 over-closing details inline on quantity with available quantity", async () => {
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        return {
          status: 422,
          data: {
            error: "over_closing",
            message: "over-closing: requested 5, available 2",
            details: {
              requested_quantity: "5",
              available_quantity: "2",
              entries: [],
            },
          },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal
        trackerId="t1"
        lots={LOTS}
        preselectedEntryId="e1"
        onClose={onClose}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    const quantity = within(dialog).getByLabelText("Quantity");
    fireEvent.change(quantity, { target: { value: "5" } });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "150" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(
      await within(dialog).findByText(
        "Requested quantity 5 exceeds available quantity 2.",
      ),
    ).toBeInTheDocument();
    expect(quantity).toHaveAttribute("aria-invalid", "true");
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Add exit" })).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.change(quantity, { target: { value: "4" } });
    expect(
      within(dialog).queryByText(
        "Requested quantity 5 exceeds available quantity 2.",
      ),
    ).not.toBeInTheDocument();
  });

  it("surfaces 400 field errors inline and general errors in a banner", async () => {
    let response: MockApiResponse = {
      status: 400,
      data: {
        error: "validation_error",
        message: "price must be > 0",
        details: { field: "price" },
      },
    };
    installMockApiAdapter((config) => {
      if (method(config) === "post") return response;
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal
        trackerId="t1"
        lots={LOTS}
        preselectedEntryId="e1"
        onClose={onClose}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    const price = within(dialog).getByLabelText("Price");
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "2" },
    });
    fireEvent.change(price, { target: { value: "150" } });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(
      await within(dialog).findByText("price must be > 0"),
    ).toBeInTheDocument();
    expect(price).toHaveAttribute("aria-invalid", "true");
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.change(price, { target: { value: "151" } });
    expect(within(dialog).queryByText("price must be > 0")).not.toBeInTheDocument();

    response = {
      status: 409,
      data: {
        error: "idempotency_conflict",
        message: "Idempotency-Key was already used with a different request",
      },
    };
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent(
      "Idempotency-Key was already used with a different request",
    );
    expect(within(dialog).getByLabelText("Price")).toHaveValue("151");
  });

  it("reuses the Idempotency-Key on retries and generates a fresh key on reopen", async () => {
    let attempts = 0;
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        attempts++;
        if (attempts === 1) {
          return {
            status: 500,
            data: { error: "internal_error", message: "Temporary failure" },
          };
        }
        return {
          status: 201,
          data: {
            allocations: [makeExit({ id: "x-new", entry_id: "e1" })],
            created: true,
          },
        };
      }
      return { data: {} };
    });
    renderModal(<ExitCreateHarness />);

    fireEvent.click(screen.getByRole("button", { name: "Open add exit" }));
    let dialog = screen.getByRole("dialog", { name: "Add exit" });
    const fill = (scope: HTMLElement): void => {
      fireEvent.change(within(scope).getByLabelText("Quantity"), {
        target: { value: "2" },
      });
      fireEvent.change(within(scope).getByLabelText("Price"), {
        target: { value: "150" },
      });
      fireEvent.change(within(scope).getByLabelText("Executed at"), {
        target: { value: "2026-01-15T09:30" },
      });
    };
    fill(dialog);
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Temporary failure");
    expect(within(dialog).getByLabelText("Price")).toHaveValue("150");

    fireEvent.click(save);
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    let posts = mockRequests.filter((r) => method(r) === "post");
    expect(posts).toHaveLength(2);
    const firstKey = posts[0].headers.get("Idempotency-Key");
    expect(String(firstKey)).toMatch(ULID_PATTERN);
    expect(posts[1].headers.get("Idempotency-Key")).toBe(firstKey);
    expect(toastSuccess).toHaveBeenCalledWith("Exit added");

    fireEvent.click(screen.getByRole("button", { name: "Open add exit" }));
    dialog = screen.getByRole("dialog", { name: "Add exit" });
    expect(within(dialog).getByLabelText("Quantity")).toHaveValue("");
    fill(dialog);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    posts = mockRequests.filter((r) => method(r) === "post");
    expect(posts).toHaveLength(3);
    const thirdKey = posts[2].headers.get("Idempotency-Key");
    expect(String(thirdKey)).toMatch(ULID_PATTERN);
    expect(thirdKey).not.toBe(firstKey);
  });

  it("disables Save while pending and prevents double submission", async () => {
    let resolvePost!: (value: MockApiResponse) => void;
    const pendingPost = new Promise<MockApiResponse>((resolve) => {
      resolvePost = resolve;
    });
    installMockApiAdapter((config) => {
      if (method(config) === "post") return pendingPost;
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitCreateModal
        trackerId="t1"
        lots={LOTS}
        preselectedEntryId="e1"
        onClose={onClose}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Add exit" });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "2" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "150" },
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);
    fireEvent.click(save);
    await waitFor(() => expect(save).toBeDisabled());
    expect(save).toHaveAttribute("aria-busy", "true");
    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(1);

    await act(async () => {
      resolvePost({
        status: 201,
        data: {
          allocations: [makeExit({ id: "x-new", entry_id: "e1" })],
          created: true,
        },
      });
      await pendingPost;
    });
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(1);
    expect(toastSuccess).toHaveBeenCalledTimes(1);
  });
});

describe("ExitReasonModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("prefills the enum reason and patches only the reason payload", async () => {
    let postedBody: unknown = null;
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        postedBody = bodyOf(config);
        return { data: makeExit({ reason: "SL", reason_source: "MANUAL" }) };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const exit = makeExit({ reason: "TP", reason_source: "BROKER" });
    renderModal(<ExitReasonModal exit={exit} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", {
      name: "Correct exit reason",
    });
    expect(dialog).toHaveTextContent("TP (Broker)");
    const select = within(dialog).getByLabelText("Exit reason");
    expect(select).toHaveValue("TP");
    expect(
      Array.from(select.querySelectorAll("option")).map((o) => o.value),
    ).toEqual(["SL", "TP", "MANUAL", "UNKNOWN"]);
    expect(dialog).toHaveTextContent("does not accept resetting a reason");

    fireEvent.change(select, { target: { value: "SL" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(postedBody).toEqual({ reason: "SL" });
    const patch = mockRequests.find((r) => method(r) === "patch");
    expect(patch?.url).toBe("/v1/exits/x1");
    expect(patch?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("Exit reason updated");
  });

  it("surfaces field and general server errors inline", async () => {
    let response: MockApiResponse = {
      status: 400,
      data: {
        error: "validation_error",
        message: "reason must be SL, TP, MANUAL or UNKNOWN",
        details: { field: "reason" },
      },
    };
    installMockApiAdapter((config) => {
      if (method(config) === "patch") return response;
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(
      <ExitReasonModal exit={makeExit()} onClose={onClose} />,
    );
    const dialog = screen.getByRole("dialog", {
      name: "Correct exit reason",
    });
    const select = within(dialog).getByLabelText("Exit reason");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText(
        "reason must be SL, TP, MANUAL or UNKNOWN",
      ),
    ).toBeInTheDocument();
    expect(select).toHaveAttribute("aria-invalid", "true");
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.change(select, { target: { value: "MANUAL" } });
    expect(
      within(dialog).queryByText("reason must be SL, TP, MANUAL or UNKNOWN"),
    ).not.toBeInTheDocument();

    response = {
      status: 500,
      data: { error: "internal_error", message: "Reason update failed" },
    };
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Reason update failed");
    expect(dialog).toBeInTheDocument();
  });
});

describe("ExitEditModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("prefills fields and patches only changed fields with NY conversions", async () => {
    const exit = makeExit();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: makeExit({ price: 155.5, quantity: 8 }) };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(<ExitEditModal exit={exit} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "Edit exit" });
    expect(within(dialog).getByLabelText("Price")).toHaveValue("150");
    expect(within(dialog).getByLabelText("Quantity")).toHaveValue("10");
    expect(within(dialog).getByLabelText("Commission")).toHaveValue("2");
    expect(within(dialog).getByLabelText("Executed at")).toHaveValue(
      "2026-01-15T09:30",
    );
    expect(within(dialog).getByLabelText("Reason")).toHaveValue("TP");
    expect(within(dialog).getByLabelText("Notes")).toHaveValue("target hit");

    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "155.5" },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "8" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "1.25" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-07-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Reason"), {
      target: { value: "MANUAL" },
    });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: " updated " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([
      {
        price: 155.5,
        quantity: 8,
        commission: 1.25,
        executed_at: "2026-07-15T13:30:00Z",
        reason: "MANUAL",
        notes: "updated",
      },
    ]);
    const patch = mockRequests.find((r) => method(r) === "patch");
    expect(patch?.url).toBe("/v1/exits/x1");
    expect(patch?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("Exit updated");
  });

  it("clears notes with null and sends no patch for unchanged fields", async () => {
    const exit = makeExit();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: exit };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(<ExitEditModal exit={exit} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "Edit exit" });
    const save = within(dialog).getByRole("button", { name: "Save" });

    fireEvent.click(save);
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchBodies).toHaveLength(0);

    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "   " },
    });
    fireEvent.click(save);
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([{ notes: null }]);
  });

  it("validates invalid values without sending a request", () => {
    installMockApiAdapter();
    const onClose = vi.fn();
    renderModal(<ExitEditModal exit={makeExit()} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "Edit exit" });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "abc" },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "0" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "-2" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-03-08T02:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(within(dialog).getByText("Price must be a number")).toBeInTheDocument();
    expect(
      within(dialog).getByText("Quantity must be greater than 0"),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByText("Commission must be 0 or greater"),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByText("Enter a valid date and time"),
    ).toBeInTheDocument();
    expect(mockRequests.filter((r) => method(r) === "patch")).toHaveLength(0);
  });

  it("surfaces 422 quantity errors with available quantity and 400/409 errors inline", async () => {
    let response: MockApiResponse = {
      status: 422,
      data: {
        error: "exit_quantity_exceeds_entry",
        message: "exit quantity 20 exceeds available 5 for entry e1",
        details: {
          exit_id: "x1",
          entry_id: "e1",
          requested_quantity: "20",
          available_quantity: "5",
        },
      },
    };
    installMockApiAdapter((config) => {
      if (method(config) === "patch") return response;
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(<ExitEditModal exit={makeExit()} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "Edit exit" });
    const quantity = within(dialog).getByLabelText("Quantity");
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.change(quantity, { target: { value: "20" } });
    fireEvent.click(save);
    expect(
      await within(dialog).findByText(
        "Exit quantity 20 exceeds available quantity 5 for this entry.",
      ),
    ).toBeInTheDocument();
    expect(quantity).toHaveAttribute("aria-invalid", "true");
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Edit exit" })).toBeInTheDocument();
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.change(quantity, { target: { value: "5" } });
    expect(
      within(dialog).queryByText(
        "Exit quantity 20 exceeds available quantity 5 for this entry.",
      ),
    ).not.toBeInTheDocument();

    response = {
      status: 400,
      data: {
        error: "validation_error",
        message: "price must be > 0",
        details: { field: "price" },
      },
    };
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "151" },
    });
    fireEvent.click(save);
    expect(
      await within(dialog).findByText("price must be > 0"),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Price")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "152" },
    });
    expect(within(dialog).queryByText("price must be > 0")).not.toBeInTheDocument();

    response = {
      status: 409,
      data: { error: "conflict", message: "Exit conflict" },
    };
    fireEvent.click(save);
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Exit conflict");
    expect(quantity).toHaveValue("5");
  });
});

describe("DeleteExitModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("confirms delete with pending guard, sends DELETE and toasts success", async () => {
    let resolveDelete!: (value: MockApiResponse) => void;
    const pendingDelete = new Promise<MockApiResponse>((resolve) => {
      resolveDelete = resolve;
    });
    installMockApiAdapter((config) => {
      if (method(config) === "delete") return pendingDelete;
      return { data: {} };
    });
    const onClose = vi.fn();
    const exit = makeExit();
    renderModal(<DeleteExitModal exit={exit} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "Delete exit" });
    expect(dialog).toHaveTextContent("10");
    expect(dialog).toHaveTextContent("$150.00");
    expect(dialog).toHaveTextContent("Jan 15, 2026, 9:30 AM ET");
    expect(dialog).toHaveTextContent("TP");
    expect(dialog).toHaveTextContent("restored to the entry's remaining quantity");
    expect(dialog).toHaveTextContent("audit history");

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mockRequests.filter((r) => method(r) === "delete")).toHaveLength(0);

    const confirm = within(dialog).getByRole("button", { name: "Delete" });
    fireEvent.click(confirm);
    fireEvent.click(confirm);
    await waitFor(() => expect(confirm).toBeDisabled());
    expect(confirm).toHaveAttribute("aria-busy", "true");
    expect(mockRequests.filter((r) => method(r) === "delete")).toHaveLength(1);

    await act(async () => {
      resolveDelete({ status: 204, data: undefined });
      await pendingDelete;
    });
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(2));
    const del = mockRequests.find((r) => method(r) === "delete");
    expect(del?.url).toBe("/v1/exits/x1");
    expect(del?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("Exit deleted");
  });

  it("keeps the modal open with an inline error when deletion fails", async () => {
    installMockApiAdapter((config) => {
      if (method(config) === "delete") {
        return {
          status: 500,
          data: { error: "internal_error", message: "Delete failed" },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(<DeleteExitModal exit={makeExit()} onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "Delete exit" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Delete failed");
    expect(screen.getByRole("dialog", { name: "Delete exit" })).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).not.toBeDisabled();
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();
  });
});
