import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import type { ReactElement } from "react";
import type { InternalAxiosRequestConfig } from "axios";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  installMockApiAdapter,
  mockRequests,
  restoreMockApiAdapter,
  type MockApiResponse,
} from "../test/mockAxios";
import {
  DeleteEntryModal,
  EntryCreateModal,
  EntryEditModal,
  EntryLevelsModal,
  type EntryActionTarget,
} from "./EntryModals";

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

function makeEntryTarget(
  overrides: Partial<EntryActionTarget> = {},
): EntryActionTarget {
  return {
    entry_id: "e1",
    symbol: "AAPL",
    side: "LONG",
    quantity: 10,
    entry_price: 100,
    entry_time: "2026-01-15T14:30:00Z",
    commission: 1,
    initial_sl: 95,
    initial_tp: 110,
    current_sl: 95,
    current_tp: 110,
    notes: null,
    tags: [],
    status: "OPEN",
    ...overrides,
  };
}

function method(config: InternalAxiosRequestConfig): string {
  return (config.method ?? "get").toLowerCase();
}

function bodyOf(config: InternalAxiosRequestConfig): unknown {
  return JSON.parse(String(config.data));
}

function entryMutationResponse(): Record<string, unknown> {
  return {
    id: "e1",
    tracker_id: "t1",
    warnings: [],
  };
}

function EntryCreateHarness(): ReactElement {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open add entry
      </button>
      {open ? (
        <EntryCreateModal trackerId="t1" onClose={() => setOpen(false)} />
      ) : null}
    </>
  );
}

function renderCreateHarness(): QueryClient {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>
      <EntryCreateHarness />
    </QueryClientProvider>,
  );
  return queryClient;
}

function fillCreateRequired(dialog: HTMLElement): void {
  fireEvent.change(within(dialog).getByLabelText("Symbol"), {
    target: { value: "AAPL" },
  });
  fireEvent.change(within(dialog).getByLabelText("Quantity"), {
    target: { value: "10" },
  });
  fireEvent.change(within(dialog).getByLabelText("Price"), {
    target: { value: "100" },
  });
}

describe("EntryCreateModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("renders an accessible modal with sensible defaults and closes on cancel/Escape", () => {
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryCreateModal trackerId="t1" onClose={onClose} />
      </QueryClientProvider>,
    );

    const dialog = screen.getByRole("dialog", { name: "Add entry" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveFocus();
    expect(dialog).toHaveAccessibleDescription(
      /Record a manual entry fill/,
    );
    expect(document.body.style.overflow).toBe("hidden");

    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("");
    expect(within(dialog).getByLabelText("Side")).toHaveValue("LONG");
    expect(within(dialog).getByLabelText("Quantity")).toHaveValue("");
    expect(within(dialog).getByLabelText("Price")).toHaveValue("");
    expect(within(dialog).getByLabelText("Commission")).toHaveValue("0");
    expect(within(dialog).getByLabelText("Stop loss")).toHaveValue("");
    expect(within(dialog).getByLabelText("Take profit")).toHaveValue("");
    expect(within(dialog).getByLabelText("Order ref")).toHaveValue("");
    expect(within(dialog).getByLabelText("Notes")).toHaveValue("");
    expect(within(dialog).getByLabelText("Tags")).toHaveValue("");
    const executed = within(dialog).getByLabelText("Executed at");
    expect(executed.getAttribute("value") ?? "").toMatch(
      /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/,
    );

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("validates required fields, DST gap times and shows live SL/TP warnings", () => {
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryCreateModal trackerId="t1" onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Add entry" });
    const save = within(dialog).getByRole("button", { name: "Save" });

    fireEvent.click(save);
    expect(within(dialog).getByText("Symbol is required")).toBeInTheDocument();
    expect(within(dialog).getByText("Quantity is required")).toBeInTheDocument();
    expect(within(dialog).getByText("Price is required")).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Symbol")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    expect(within(dialog).getByLabelText("Quantity")).toHaveAttribute(
      "aria-invalid",
      "true",
    );

    // Live warnings once price and side are present.
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "100" },
    });
    let warnings = within(dialog).getByRole("region", {
      name: "SL/TP warnings",
    });
    expect(warnings).toHaveTextContent("No stop loss set.");
    expect(warnings).toHaveTextContent("No take profit set.");

    fireEvent.change(within(dialog).getByLabelText("Stop loss"), {
      target: { value: "105" },
    });
    fireEvent.change(within(dialog).getByLabelText("Take profit"), {
      target: { value: "95" },
    });
    warnings = within(dialog).getByRole("region", {
      name: "SL/TP warnings",
    });
    expect(warnings).toHaveTextContent(
      "Stop loss is at or above the entry price for a LONG position.",
    );
    expect(warnings).toHaveTextContent(
      "Take profit is at or below the entry price for a LONG position.",
    );

    // SHORT flips orientation; valid levels clear warnings.
    fireEvent.change(within(dialog).getByLabelText("Side"), {
      target: { value: "SHORT" },
    });
    fireEvent.change(within(dialog).getByLabelText("Stop loss"), {
      target: { value: "110" },
    });
    fireEvent.change(within(dialog).getByLabelText("Take profit"), {
      target: { value: "90" },
    });
    expect(
      within(dialog).queryByRole("region", { name: "SL/TP warnings" }),
    ).not.toBeInTheDocument();

    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-03-08T02:30" },
    });
    fireEvent.click(save);
    expect(
      within(dialog).getByText("Enter a valid date and time"),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Executed at")).toHaveAttribute(
      "aria-invalid",
      "true",
    );

    // Editing a field clears its inline error.
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    expect(
      within(dialog).queryByText("Enter a valid date and time"),
    ).not.toBeInTheDocument();

    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(0);
  });

  it("creates an entry with normalized payload, ULID idempotency key and success toast", async () => {
    const onClose = vi.fn();
    installMockApiAdapter((config) => {
      if (method(config) === "post") {
        return { status: 201, data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryCreateModal trackerId="t1" onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Add entry" });

    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: " aapl " },
    });
    fireEvent.change(within(dialog).getByLabelText("Side"), {
      target: { value: "SHORT" },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "10" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "190.1234567" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-01-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "1.5" },
    });
    fireEvent.change(within(dialog).getByLabelText("Stop loss"), {
      target: { value: "200" },
    });
    fireEvent.change(within(dialog).getByLabelText("Take profit"), {
      target: { value: "180" },
    });
    fireEvent.change(within(dialog).getByLabelText("Order ref"), {
      target: { value: " ord-1 " },
    });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: " breakout " },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: "growth, tech ,growth" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    const post = mockRequests.find((r) => method(r) === "post");
    expect(post).toBeDefined();
    expect(post?.url).toBe("/v1/trackers/t1/entries");
    expect(bodyOf(post!)).toEqual({
      symbol: "AAPL",
      side: "SHORT",
      quantity: 10,
      price: 190.123457,
      executed_at: "2026-01-15T14:30:00Z",
      commission: 1.5,
      stop_loss: 200,
      take_profit: 180,
      order_ref: "ord-1",
      notes: "breakout",
      tags: ["growth", "tech"],
    });
    expect(String(post?.headers.get("Idempotency-Key"))).toMatch(ULID_PATTERN);
    expect(post?.headers.get("X-Actor")).toBe("ui");
    expect(toastSuccess).toHaveBeenCalledWith("Entry added");
  });

  it("reuses the same Idempotency-Key on retry and generates a new key after reopen", async () => {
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
        return { status: 201, data: entryMutationResponse() };
      }
      return { data: {} };
    });
    renderCreateHarness();

    fireEvent.click(screen.getByRole("button", { name: "Open add entry" }));
    let dialog = screen.getByRole("dialog", { name: "Add entry" });
    fillCreateRequired(dialog);
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "2" },
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);

    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Temporary failure");
    expect(screen.getByRole("dialog", { name: "Add entry" })).toBeInTheDocument();
    // Form is preserved on failure.
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("AAPL");
    expect(within(dialog).getByLabelText("Commission")).toHaveValue("2");

    fireEvent.click(save);
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
    let posts = mockRequests.filter((r) => method(r) === "post");
    expect(posts).toHaveLength(2);
    const firstKey = posts[0].headers.get("Idempotency-Key");
    const secondKey = posts[1].headers.get("Idempotency-Key");
    expect(String(firstKey)).toMatch(ULID_PATTERN);
    expect(secondKey).toBe(firstKey);
    expect(toastSuccess).toHaveBeenCalledWith("Entry added");

    // Reopening mounts a fresh modal with a fresh key and reset form.
    fireEvent.click(screen.getByRole("button", { name: "Open add entry" }));
    dialog = screen.getByRole("dialog", { name: "Add entry" });
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("");
    expect(within(dialog).getByLabelText("Commission")).toHaveValue("0");
    fillCreateRequired(dialog);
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
    const onClose = vi.fn();
    installMockApiAdapter((config) => {
      if (method(config) === "post") return pendingPost;
      return { data: {} };
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryCreateModal trackerId="t1" onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Add entry" });
    fillCreateRequired(dialog);
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);
    fireEvent.click(save);

    await waitFor(() => expect(save).toBeDisabled());
    expect(save).toHaveAttribute("aria-busy", "true");
    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(1);

    await act(async () => {
      resolvePost({ status: 201, data: entryMutationResponse() });
      await pendingPost;
    });
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(mockRequests.filter((r) => method(r) === "post")).toHaveLength(1);
    expect(toastSuccess).toHaveBeenCalledTimes(1);
  });

  it("surfaces 400 field errors inline and general errors in a banner", async () => {
    let response: MockApiResponse = {
      status: 400,
      data: {
        error: "validation_error",
        message: "stop loss must be > 0",
        details: { field: "stop_loss" },
      },
    };
    const onClose = vi.fn();
    installMockApiAdapter((config) => {
      if (method(config) === "post") return response;
      return { data: {} };
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryCreateModal trackerId="t1" onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Add entry" });
    fillCreateRequired(dialog);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await within(dialog).findByText("stop loss must be > 0");
    expect(within(dialog).getByLabelText("Stop loss")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Save" })).not.toBeDisabled();
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.change(within(dialog).getByLabelText("Stop loss"), {
      target: { value: "90" },
    });
    expect(
      within(dialog).queryByText("stop loss must be > 0"),
    ).not.toBeInTheDocument();

    // General 409 conflict error surfaces as a banner and keeps the form.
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
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("AAPL");
    expect(screen.getByRole("dialog", { name: "Add entry" })).toBeInTheDocument();
  });
});

describe("EntryEditModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("prefills fields and patches only changed fields with NY time conversions", async () => {
    const entry = makeEntryTarget({
      notes: "initial",
      tags: ["a", "b"],
    });
    const onClose = vi.fn();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryEditModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Edit entry" });
    expect(within(dialog).getByLabelText("Symbol")).toHaveValue("AAPL");
    expect(within(dialog).getByLabelText("Side")).toHaveValue("LONG");
    expect(within(dialog).getByLabelText("Quantity")).toHaveValue("10");
    expect(within(dialog).getByLabelText("Price")).toHaveValue("100");
    expect(within(dialog).getByLabelText("Executed at")).toHaveValue(
      "2026-01-15T09:30",
    );
    expect(within(dialog).getByLabelText("Commission")).toHaveValue("1");
    expect(within(dialog).getByLabelText("Notes")).toHaveValue("initial");
    expect(within(dialog).getByLabelText("Tags")).toHaveValue("a, b");

    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: " msft " },
    });
    fireEvent.change(within(dialog).getByLabelText("Side"), {
      target: { value: "SHORT" },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "8" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "101.5" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-07-15T09:30" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "2.5" },
    });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: " updated " },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: "x, y, x" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([
      {
        symbol: "MSFT",
        side: "SHORT",
        quantity: 8,
        price: 101.5,
        executed_at: "2026-07-15T13:30:00Z",
        commission: 2.5,
        notes: "updated",
        tags: ["x", "y"],
      },
    ]);
    const patch = mockRequests.find((r) => method(r) === "patch");
    expect(patch?.url).toBe("/v1/entries/e1");
    expect(patch?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(patch?.headers.get("X-Actor")).toBe("ui");
    expect(toastSuccess).toHaveBeenCalledWith("Entry updated");
  });

  it("clears notes and tags with null and omits unchanged fields", async () => {
    const entry = makeEntryTarget({
      notes: "old",
      tags: ["a", "b"],
    });
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryEditModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Edit entry" });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "   " },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: "" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([{ notes: null, tags: null }]);
  });

  it("treats whitespace/case-only changes as no-ops and blocks empty saves", async () => {
    const entry = makeEntryTarget({
      notes: "initial",
      tags: ["a", "b"],
    });
    let patchCount = 0;
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchCount++;
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryEditModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Edit entry" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchCount).toBe(0);

    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: " aapl " },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "10.000000" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "100.0" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "1.0" },
    });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: " initial " },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: " a , b " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchCount).toBe(0);
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("compares normalized notes/tags on both sides so stored whitespace is not a false patch", async () => {
    const entry = makeEntryTarget({
      notes: "  old notes  ",
      tags: [" momentum ", " swing "],
    });
    let patchCount = 0;
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchCount++;
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryEditModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Edit entry" });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "old notes" },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: "momentum, swing" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchCount).toBe(0);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("validates invalid field values without sending a request", () => {
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryEditModal entry={makeEntryTarget()} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Edit entry" });
    fireEvent.change(within(dialog).getByLabelText("Symbol"), {
      target: { value: "  " },
    });
    fireEvent.change(within(dialog).getByLabelText("Quantity"), {
      target: { value: "0" },
    });
    fireEvent.change(within(dialog).getByLabelText("Price"), {
      target: { value: "-1" },
    });
    fireEvent.change(within(dialog).getByLabelText("Commission"), {
      target: { value: "-2" },
    });
    fireEvent.change(within(dialog).getByLabelText("Executed at"), {
      target: { value: "2026-03-08T02:30" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(within(dialog).getByText("Symbol is required")).toBeInTheDocument();
    expect(
      within(dialog).getByText("Quantity must be greater than 0"),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByText("Price must be greater than 0"),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByText("Commission must be 0 or greater"),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByText("Enter a valid date and time"),
    ).toBeInTheDocument();
    expect(mockRequests.filter((r) => method(r) === "patch")).toHaveLength(0);
  });

  it("surfaces 422 quantity errors and 400/409 errors inline without losing the form", async () => {
    let response: MockApiResponse = {
      status: 422,
      data: {
        error: "entry_quantity_below_exits",
        message: "entry quantity 2 is below closed quantity 6",
        details: {
          entry_id: "e1",
          requested_quantity: "2",
          closed_quantity: "6",
        },
      },
    };
    const onClose = vi.fn();
    installMockApiAdapter((config) => {
      if (method(config) === "patch") return response;
      return { data: {} };
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryEditModal entry={makeEntryTarget()} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Edit entry" });
    const quantity = within(dialog).getByLabelText("Quantity");
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.change(quantity, { target: { value: "2" } });
    fireEvent.click(save);

    expect(
      await within(dialog).findByText(
        "Quantity 2 is below the already-exited quantity 6.",
      ),
    ).toBeInTheDocument();
    expect(quantity).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("dialog", { name: "Edit entry" })).toBeInTheDocument();
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.change(quantity, { target: { value: "7" } });
    expect(
      within(dialog).queryByText(
        "Quantity 2 is below the already-exited quantity 6.",
      ),
    ).not.toBeInTheDocument();

    response = {
      status: 400,
      data: {
        error: "validation_error",
        message: "notes are too long",
        details: { field: "notes" },
      },
    };
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "long" },
    });
    fireEvent.click(save);
    expect(
      await within(dialog).findByText("notes are too long"),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Notes")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "short" },
    });
    expect(
      within(dialog).queryByText("notes are too long"),
    ).not.toBeInTheDocument();

    response = {
      status: 409,
      data: { error: "conflict", message: "Entry conflict" },
    };
    fireEvent.click(save);
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Entry conflict");
    expect(quantity).toHaveValue("7");
  });
});

describe("EntryLevelsModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("prefills current/initial levels, previews warnings and sends only changed current levels", async () => {
    const entry = makeEntryTarget();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    expect(dialog).toHaveAccessibleDescription(/AAPL Long/);
    expect(dialog).toHaveAccessibleDescription(/entry \$100\.00/);
    expect(dialog).toHaveAccessibleDescription(/e1/);
    expect(within(dialog).getByLabelText("Stop loss")).toHaveValue("95");
    expect(within(dialog).getByLabelText("Take profit")).toHaveValue("110");
    expect(within(dialog).getByLabelText("Initial stop loss")).toHaveValue(
      "95",
    );
    expect(within(dialog).getByLabelText("Initial take profit")).toHaveValue(
      "110",
    );
    expect(dialog).toHaveTextContent(
      "moves the matching current level only if the current level still equals the old initial value",
    );

    fireEvent.change(within(dialog).getByLabelText("Stop loss"), {
      target: { value: "105" },
    });
    fireEvent.change(within(dialog).getByLabelText("Take profit"), {
      target: { value: "" },
    });
    const warnings = within(dialog).getByRole("region", {
      name: "SL/TP warnings",
    });
    expect(warnings).toHaveTextContent(
      "Stop loss is at or above the entry price for a LONG position.",
    );
    expect(warnings).toHaveTextContent("No take profit set.");

    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([{ stop_loss: 105, take_profit: null }]);
    const patch = mockRequests.find((r) => method(r) === "patch");
    expect(patch?.url).toBe("/v1/entries/e1");
    expect(patch?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("SL/TP updated");
  });

  it("corrects initial levels and previews the auto-move rule", async () => {
    const entry = makeEntryTarget();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    fireEvent.change(within(dialog).getByLabelText("Initial stop loss"), {
      target: { value: "105" },
    });
    // current_sl (95) equals old initial_sl (95), so the preview auto-moves it.
    expect(
      within(dialog).getByRole("region", { name: "SL/TP warnings" }),
    ).toHaveTextContent(
      "Stop loss is at or above the entry price for a LONG position.",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([{ initial_sl: 105 }]);
  });

  it("does not move a current level that already moved away from initial", () => {
    const entry = makeEntryTarget({
      current_sl: 92,
      initial_sl: 95,
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    fireEvent.change(within(dialog).getByLabelText("Initial stop loss"), {
      target: { value: "105" },
    });
    // Effective current SL stays 92, so no orientation warning is generated.
    expect(
      within(dialog).queryByRole("region", { name: "SL/TP warnings" }),
    ).not.toBeInTheDocument();
  });

  it("reflects the initial auto-move in the displayed current inputs", () => {
    const entry = makeEntryTarget();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    fireEvent.change(within(dialog).getByLabelText("Initial stop loss"), {
      target: { value: "105" },
    });
    fireEvent.change(within(dialog).getByLabelText("Initial take profit"), {
      target: { value: "115" },
    });
    expect(within(dialog).getByLabelText("Stop loss")).toHaveValue("105");
    expect(within(dialog).getByLabelText("Take profit")).toHaveValue("115");
    // Effective current levels moved with initial: warnings reflect the move.
    const warnings = within(dialog).getByRole("region", {
      name: "SL/TP warnings",
    });
    expect(warnings).toHaveTextContent(
      "Stop loss is at or above the entry price for a LONG position.",
    );
  });

  it("lets the user pin the current level to the old initial value explicitly", async () => {
    const entry = makeEntryTarget();
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    fireEvent.change(within(dialog).getByLabelText("Initial stop loss"), {
      target: { value: "105" },
    });
    // Auto-follow reflected 105; the user wants current SL to stay at 95.
    expect(within(dialog).getByLabelText("Stop loss")).toHaveValue("105");
    fireEvent.change(within(dialog).getByLabelText("Stop loss"), {
      target: { value: "95" },
    });
    // Effective current SL is 95 (valid for LONG 100): no warning.
    expect(
      within(dialog).queryByRole("region", { name: "SL/TP warnings" }),
    ).not.toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([{ initial_sl: 105, stop_loss: 95 }]);
  });

  it("previews warnings from current state immediately on open", () => {
    const entry = makeEntryTarget({
      current_sl: 105,
      initial_sl: 95,
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    expect(
      within(dialog).getByRole("region", { name: "SL/TP warnings" }),
    ).toHaveTextContent(
      "Stop loss is at or above the entry price for a LONG position.",
    );
  });

  it("shows No changes to save and supports clearing initial levels on closed entries", async () => {
    const entry = makeEntryTarget({ status: "CLOSED" });
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: entryMutationResponse() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={entry} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchBodies).toHaveLength(0);

    fireEvent.change(within(dialog).getByLabelText("Initial take profit"), {
      target: { value: "" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBodies).toEqual([{ initial_tp: null }]);
  });

  it("surfaces 400 field errors and general errors inline", async () => {
    let response: MockApiResponse = {
      status: 400,
      data: {
        error: "validation_error",
        message: "initial stop loss must be > 0",
        details: { field: "initial_sl" },
      },
    };
    const onClose = vi.fn();
    installMockApiAdapter((config) => {
      if (method(config) === "patch") return response;
      return { data: {} };
    });
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <EntryLevelsModal entry={makeEntryTarget()} onClose={onClose} />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Update SL/TP" });
    fireEvent.change(within(dialog).getByLabelText("Initial stop loss"), {
      target: { value: "105" },
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);

    expect(
      await within(dialog).findByText("initial stop loss must be > 0"),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Initial stop loss")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.change(within(dialog).getByLabelText("Initial stop loss"), {
      target: { value: "106" },
    });
    expect(
      within(dialog).queryByText("initial stop loss must be > 0"),
    ).not.toBeInTheDocument();

    response = {
      status: 500,
      data: { error: "internal_error", message: "Update failed" },
    };
    fireEvent.click(save);
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Update failed");
    expect(dialog).toBeInTheDocument();
  });
});

describe("DeleteEntryModal", () => {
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
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <DeleteEntryModal
          entry={makeEntryTarget({ status: "PARTIALLY_CLOSED" })}
          onClose={onClose}
        />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Delete entry" });
    expect(dialog).toHaveTextContent("AAPL");
    expect(dialog).toHaveTextContent("10");
    expect(dialog).toHaveTextContent("$100.00");
    expect(dialog).toHaveTextContent("Jan 15, 2026, 9:30 AM ET");
    expect(dialog).toHaveTextContent("soft-deleted");
    expect(dialog).toHaveTextContent(
      "This entry has recorded exits and cannot be deleted until its exits are deleted first.",
    );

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
    expect(del?.url).toBe("/v1/entries/e1");
    expect(del?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(toastSuccess).toHaveBeenCalledWith("Entry deleted");
  });

  it("keeps the modal open with inline server error when the entry has exits", async () => {
    installMockApiAdapter((config) => {
      if (method(config) === "delete") {
        return {
          status: 422,
          data: {
            error: "entry_has_exits",
            message: "entry e1 has 2 active exit(s) and cannot be deleted",
            details: { entry_id: "e1", active_exits: 2 },
          },
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    const queryClient = makeClient();
    render(
      <QueryClientProvider client={queryClient}>
        <DeleteEntryModal
          entry={makeEntryTarget({ status: "PARTIALLY_CLOSED" })}
          onClose={onClose}
        />
      </QueryClientProvider>,
    );
    const dialog = screen.getByRole("dialog", { name: "Delete entry" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent(
      "Entry has 2 active exit(s) and cannot be deleted. Delete its exits first.",
    );
    expect(screen.getByRole("dialog", { name: "Delete entry" })).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).not.toBeDisabled();
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();
  });
});
