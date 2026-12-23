import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { InternalAxiosRequestConfig } from "axios";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TrackerDetail } from "../api/types";
import {
  installMockApiAdapter,
  mockRequests,
  restoreMockApiAdapter,
  type MockApiResponse,
} from "../test/mockAxios";
import { TrackerNotesTagsModal } from "./TrackerNotesTagsModal";

const { toastSuccess } = vi.hoisted(() => ({ toastSuccess: vi.fn() }));

vi.mock("sonner", () => ({
  toast: { success: toastSuccess, error: vi.fn() },
}));

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
      mutations: { retry: false },
    },
  });
}

function makeTracker(overrides: Partial<TrackerDetail> = {}): TrackerDetail {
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
    meta: null,
    notes: "old notes",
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

function method(config: InternalAxiosRequestConfig): string {
  return (config.method ?? "get").toLowerCase();
}

function bodyOf(config: InternalAxiosRequestConfig): unknown {
  return JSON.parse(String(config.data));
}

function renderModal(
  tracker: TrackerDetail,
  onClose: () => void = vi.fn(),
): QueryClient {
  const queryClient = makeClient();
  render(
    <QueryClientProvider client={queryClient}>
      <TrackerNotesTagsModal tracker={tracker} onClose={onClose} />
    </QueryClientProvider>,
  );
  return queryClient;
}

describe("TrackerNotesTagsModal", () => {
  beforeEach(() => {
    toastSuccess.mockClear();
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("prefills notes/tags in an accessible modal and closes on cancel/Escape", () => {
    const onClose = vi.fn();
    renderModal(makeTracker(), onClose);
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveFocus();
    expect(within(dialog).getByLabelText("Notes")).toHaveValue("old notes");
    expect(within(dialog).getByLabelText("Tags")).toHaveValue(
      "momentum, swing",
    );

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("patches only changed notes/tags with normalized values and toasts success", async () => {
    let patchBody: unknown = null;
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBody = bodyOf(config);
        return {
          data: makeTracker({
            notes: "new notes",
            tags: ["x", "y"],
          }),
        };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(makeTracker(), onClose);
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "  new notes  " },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: " x, y, x " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(patchBody).toEqual({ notes: "new notes", tags: ["x", "y"] });
    const patch = mockRequests.find((r) => method(r) === "patch");
    expect(patch?.url).toBe("/v1/trackers/t1");
    expect(patch?.headers.get("Idempotency-Key")).toBeUndefined();
    expect(patch?.headers.get("X-Actor")).toBe("ui");
    expect(toastSuccess).toHaveBeenCalledWith("Notes and tags updated");
  });

  it("sends only the changed field and clears notes with null when emptied", async () => {
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: makeTracker({ notes: null }) };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(makeTracker(), onClose);
    const dialog = screen.getByRole("dialog", {
      name: "Edit notes & tags",
    });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "   " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(patchBodies).toHaveLength(1));
    expect(patchBodies[0]).toEqual({ notes: null });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("clears tags with null when emptied", async () => {
    const patchBodies: unknown[] = [];
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchBodies.push(bodyOf(config));
        return { data: makeTracker({ tags: [] }) };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(makeTracker({ notes: null }), onClose);
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: "" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(patchBodies).toHaveLength(1));
    expect(patchBodies[0]).toEqual({ tags: null });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("treats whitespace/duplicate-only edits as no-ops", async () => {
    let patchCount = 0;
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchCount++;
        return { data: makeTracker() };
      }
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(makeTracker(), onClose);
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();

    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: " old notes " },
    });
    fireEvent.change(within(dialog).getByLabelText("Tags"), {
      target: { value: " momentum , swing , momentum " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("No changes to save"),
    ).toBeInTheDocument();
    expect(patchCount).toBe(0);
    expect(onClose).not.toHaveBeenCalled();
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("compares normalized stored notes/tags so whitespace is not a false patch", async () => {
    let patchCount = 0;
    installMockApiAdapter((config) => {
      if (method(config) === "patch") {
        patchCount++;
        return { data: makeTracker() };
      }
      return { data: {} };
    });
    renderModal(
      makeTracker({
        notes: "  old notes  ",
        tags: [" momentum ", " swing "],
      }),
    );
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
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
  });

  it("surfaces 400 field errors inline and general errors in a banner", async () => {
    let response: MockApiResponse = {
      status: 400,
      data: {
        error: "validation_error",
        message: "notes are too long",
        details: { field: "notes" },
      },
    };
    installMockApiAdapter((config) => {
      if (method(config) === "patch") return response;
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(makeTracker(), onClose);
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
    const notes = within(dialog).getByLabelText("Notes");
    fireEvent.change(notes, { target: { value: "changed" } });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);

    expect(
      await within(dialog).findByText("notes are too long"),
    ).toBeInTheDocument();
    expect(notes).toHaveAttribute("aria-invalid", "true");
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.change(notes, { target: { value: "changed again" } });
    expect(
      within(dialog).queryByText("notes are too long"),
    ).not.toBeInTheDocument();

    response = {
      status: 500,
      data: { error: "internal_error", message: "Tracker update failed" },
    };
    fireEvent.click(save);
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Tracker update failed");
    expect(within(dialog).getByLabelText("Notes")).toHaveValue("changed again");
  });

  it("disables Save while pending and prevents double submission", async () => {
    let resolvePatch!: (value: MockApiResponse) => void;
    const pendingPatch = new Promise<MockApiResponse>((resolve) => {
      resolvePatch = resolve;
    });
    installMockApiAdapter((config) => {
      if (method(config) === "patch") return pendingPatch;
      return { data: {} };
    });
    const onClose = vi.fn();
    renderModal(makeTracker(), onClose);
    const dialog = screen.getByRole("dialog", { name: "Edit notes & tags" });
    fireEvent.change(within(dialog).getByLabelText("Notes"), {
      target: { value: "new" },
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    fireEvent.click(save);
    fireEvent.click(save);
    await waitFor(() => expect(save).toBeDisabled());
    expect(save).toHaveAttribute("aria-busy", "true");
    expect(mockRequests.filter((r) => method(r) === "patch")).toHaveLength(1);

    await act(async () => {
      resolvePatch({ data: makeTracker({ notes: "new" }) });
      await pendingPatch;
    });
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(mockRequests.filter((r) => method(r) === "patch")).toHaveLength(1);
    expect(toastSuccess).toHaveBeenCalledTimes(1);
  });
});
