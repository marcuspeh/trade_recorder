import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { InternalAxiosRequestConfig } from "axios";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, extractErrorMessage } from "../api/client";
import type { EntryCreateRequest } from "../api/types";
import {
  headerValue,
  installMockApiAdapter,
  lastRequest,
  mockRequests,
  restoreMockApiAdapter,
} from "../test/mockAxios";
import {
  useCreateCashFlow,
  useCreateEntry,
  useDeleteCashFlow,
  usePatchEntry,
  usePatchTracker,
  useUpsertTracker,
} from "./mutations";
import { queryKeys } from "./queryKeys";
import { useEntries, useExit, useOverview, useTracker } from "./queries";

const ULID_PATTERN = /^[0-9A-HJKMNP-TV-Z]{26}$/;

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
      mutations: { retry: false },
    },
  });
}

function wrapperFor(queryClient: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
  };
}

function bodyOf(req: InternalAxiosRequestConfig): unknown {
  return req.data === undefined ? undefined : JSON.parse(String(req.data));
}

const createBody: EntryCreateRequest = {
  symbol: "AAPL",
  side: "LONG",
  quantity: 10,
  price: 190,
  executed_at: "2026-01-02T14:30:00Z",
};

describe("queryKeys", () => {
  it("builds hierarchical keys for every read and invalidation prefix", () => {
    expect(queryKeys.trackers.all()).toEqual(["trackers"]);
    expect(queryKeys.trackers.list({ mode: "live" })).toEqual([
      "trackers",
      "list",
      { mode: "live" },
    ]);
    expect(queryKeys.trackers.detail("t1")).toEqual(["trackers", "detail", "t1"]);
    expect(queryKeys.entries.all()).toEqual(["entries"]);
    expect(queryKeys.entries.list("t1", { status: "OPEN" })).toEqual([
      "entries",
      "list",
      "t1",
      { status: "OPEN" },
    ]);
    expect(queryKeys.entries.detail("e1")).toEqual(["entries", "detail", "e1"]);
    expect(queryKeys.exits.all()).toEqual(["exits"]);
    expect(queryKeys.exits.detail("x1")).toEqual(["exits", "detail", "x1"]);
    expect(queryKeys.positions.byTracker("t1")).toEqual(["positions", "t1"]);
    expect(queryKeys.positions.all()).toEqual(["positions"]);
    expect(queryKeys.trades.byTracker("t1", { side: "LONG" })).toEqual([
      "trades",
      "t1",
      { side: "LONG" },
    ]);
    expect(queryKeys.trades.all()).toEqual(["trades"]);
    expect(queryKeys.equity.byTracker("t1", { from: "2026-01-01" })).toEqual([
      "equity",
      "t1",
      { from: "2026-01-01" },
    ]);
    expect(queryKeys.equity.all()).toEqual(["equity"]);
    expect(queryKeys.stats.byTracker("t1")).toEqual(["stats", "t1", {}]);
    expect(queryKeys.stats.all()).toEqual(["stats"]);
    expect(queryKeys.overview.detail({ mode: "backtest" })).toEqual([
      "overview",
      { mode: "backtest" },
    ]);
    expect(queryKeys.overview.all()).toEqual(["overview"]);
    expect(queryKeys.audit.list({ tracker_id: "t1" })).toEqual([
      "audit",
      { tracker_id: "t1" },
    ]);
    expect(queryKeys.audit.all()).toEqual(["audit"]);
    expect(queryKeys.cashFlows.byTracker("t1", { from: "2026-01-01" })).toEqual([
      "cash-flows",
      "t1",
      { from: "2026-01-01" },
    ]);
    expect(queryKeys.cashFlows.all()).toEqual(["cash-flows"]);
  });
});

describe("query hooks", () => {
  beforeEach(() => {
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("useOverview fetches and caches the overview", async () => {
    installMockApiAdapter(() => ({
      data: {
        mode: "live",
        performance: {},
        trade_stats: {},
        open_lots: 0,
        open_positions: [],
        equity_series: [],
        trackers: [],
      },
    }));
    const qc = makeClient();
    const { result } = renderHook(() => useOverview(), {
      wrapper: wrapperFor(qc),
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.mode).toBe("live");
    expect(mockRequests).toHaveLength(1);
    expect(lastRequest().url).toBe("/v1/overview");
    expect(qc.getQueryData(queryKeys.overview.detail({}))).toEqual(
      result.current.data,
    );
  });

  it("useTracker stays idle for an empty id", async () => {
    const qc = makeClient();
    const { result } = renderHook(() => useTracker(""), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await Promise.resolve();
    });
    expect(result.current.fetchStatus).toBe("idle");
    expect(mockRequests).toHaveLength(0);
  });

  it("useExit fetches an exit detail and stays idle for an empty id", async () => {
    installMockApiAdapter(() => ({ data: { id: "x1" } }));
    const qc = makeClient();
    const { result } = renderHook(() => useExit("x1"), {
      wrapper: wrapperFor(qc),
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.id).toBe("x1");
    expect(lastRequest().url).toBe("/v1/exits/x1");

    mockRequests.length = 0;
    const empty = renderHook(() => useExit(""), { wrapper: wrapperFor(qc) });
    await act(async () => {
      await Promise.resolve();
    });
    expect(empty.result.current.fetchStatus).toBe("idle");
    expect(mockRequests).toHaveLength(0);
  });

  it("useEntries serializes filters into the request query string", async () => {
    installMockApiAdapter(() => ({ data: { entries: [] } }));
    const qc = makeClient();
    const { result } = renderHook(
      () => useEntries("t1", { status: ["OPEN", "CLOSED"], symbol: "AAPL" }),
      { wrapper: wrapperFor(qc) },
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    const url = lastRequest().url ?? "";
    expect(url.startsWith("/v1/trackers/t1/entries?")).toBe(true);
    const params = new URLSearchParams(url.slice(url.indexOf("?") + 1));
    expect(params.get("status")).toBe("OPEN,CLOSED");
    expect(params.get("symbol")).toBe("AAPL");
  });
});

describe("mutation hooks", () => {
  beforeEach(() => {
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("useCreateEntry generates an Idempotency-Key per invocation and invalidates derived queries", async () => {
    installMockApiAdapter(() => ({
      data: { id: "e1", tracker_id: "t1", warnings: [] },
    }));
    const qc = makeClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { result } = renderHook(() => useCreateEntry(), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await result.current.mutateAsync({ trackerId: "t1", body: createBody });
    });
    const first = lastRequest();
    expect(first.method?.toLowerCase()).toBe("post");
    expect(first.url).toBe("/v1/trackers/t1/entries");
    expect(bodyOf(first)).toEqual(createBody);
    const firstKey = headerValue(first, "Idempotency-Key");
    expect(firstKey).toMatch(ULID_PATTERN);
    expect(headerValue(first, "X-Actor")).toBe("ui");

    await act(async () => {
      await result.current.mutateAsync({ trackerId: "t1", body: createBody });
    });
    expect(headerValue(lastRequest(), "Idempotency-Key")).not.toBe(firstKey);

    for (const key of [
      queryKeys.trackers.all(),
      queryKeys.entries.all(),
      queryKeys.exits.all(),
      queryKeys.positions.all(),
      queryKeys.trades.all(),
      queryKeys.equity.all(),
      queryKeys.stats.all(),
      queryKeys.overview.all(),
      queryKeys.audit.all(),
    ]) {
      expect(invalidate).toHaveBeenCalledWith({ queryKey: key });
    }
    expect(invalidate).not.toHaveBeenCalledWith({
      queryKey: queryKeys.cashFlows.all(),
    });
  });

  it("useUpsertTracker sends an Idempotency-Key and invalidates derived analytics", async () => {
    installMockApiAdapter(() => ({ data: { id: "t1", key: "k1" } }));
    const qc = makeClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { result } = renderHook(() => useUpsertTracker(), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await result.current.mutateAsync({
        key: "k1",
        body: {
          mode: "live",
          name: "Momentum",
          started_at: "2026-01-01T00:00:00Z",
        },
      });
    });
    const req = lastRequest();
    expect(req.method?.toLowerCase()).toBe("put");
    expect(req.url).toBe("/v1/trackers/k1");
    expect(headerValue(req, "Idempotency-Key")).toMatch(ULID_PATTERN);

    for (const key of [
      queryKeys.trackers.all(),
      queryKeys.entries.all(),
      queryKeys.exits.all(),
      queryKeys.positions.all(),
      queryKeys.trades.all(),
      queryKeys.equity.all(),
      queryKeys.stats.all(),
      queryKeys.overview.all(),
      queryKeys.audit.all(),
    ]) {
      expect(invalidate).toHaveBeenCalledWith({ queryKey: key });
    }
    expect(invalidate).not.toHaveBeenCalledWith({
      queryKey: queryKeys.cashFlows.all(),
    });
  });

  it("usePatchTracker invalidates only metadata queries, not analytics", async () => {
    installMockApiAdapter(() => ({ data: { id: "t1" } }));
    const qc = makeClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { result } = renderHook(() => usePatchTracker(), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await result.current.mutateAsync({
        id: "t1",
        body: { notes: "updated", archived: false },
      });
    });
    const req = lastRequest();
    expect(req.method?.toLowerCase()).toBe("patch");
    expect(req.url).toBe("/v1/trackers/t1");
    expect(bodyOf(req)).toEqual({ notes: "updated", archived: false });
    expect(headerValue(req, "Idempotency-Key")).toBeUndefined();

    expect(invalidate).toHaveBeenCalledWith({ queryKey: queryKeys.trackers.all() });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: queryKeys.overview.all() });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: queryKeys.audit.all() });
    for (const key of [
      queryKeys.entries.all(),
      queryKeys.exits.all(),
      queryKeys.positions.all(),
      queryKeys.trades.all(),
      queryKeys.equity.all(),
      queryKeys.stats.all(),
      queryKeys.cashFlows.all(),
    ]) {
      expect(invalidate).not.toHaveBeenCalledWith({ queryKey: key });
    }
  });

  it("useCreateEntry forwards an explicit idempotencyKey", async () => {
    installMockApiAdapter(() => ({ data: { id: "e1", warnings: [] } }));
    const qc = makeClient();
    const { result } = renderHook(() => useCreateEntry(), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await result.current.mutateAsync({
        trackerId: "t1",
        body: createBody,
        idempotencyKey: "form-submit-1",
      });
    });
    expect(headerValue(lastRequest(), "Idempotency-Key")).toBe("form-submit-1");
  });

  it("useCreateCashFlow invalidates cash flows and overview but not entries", async () => {
    installMockApiAdapter(() => ({ data: { id: "cf1" } }));
    const qc = makeClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { result } = renderHook(() => useCreateCashFlow(), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await result.current.mutateAsync({
        trackerId: "t1",
        body: {
          type: "DEPOSIT",
          amount: 1000,
          occurred_at: "2026-01-02T00:00:00Z",
        },
      });
    });
    expect(headerValue(lastRequest(), "Idempotency-Key")).toMatch(ULID_PATTERN);
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: queryKeys.cashFlows.all(),
    });
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: queryKeys.overview.all(),
    });
    expect(invalidate).not.toHaveBeenCalledWith({
      queryKey: queryKeys.entries.all(),
    });
  });

  it("patch and delete mutations do not send an Idempotency-Key", async () => {
    installMockApiAdapter((config) => ({
      data:
        config.method?.toLowerCase() === "patch"
          ? { id: "e1", warnings: [] }
          : undefined,
    }));
    const qc = makeClient();
    const patchHook = renderHook(() => usePatchEntry(), {
      wrapper: wrapperFor(qc),
    });
    await act(async () => {
      await patchHook.result.current.mutateAsync({
        id: "e1",
        body: { stop_loss: null },
      });
    });
    const patchReq = lastRequest();
    expect(patchReq.method?.toLowerCase()).toBe("patch");
    expect(patchReq.url).toBe("/v1/entries/e1");
    expect(bodyOf(patchReq)).toEqual({ stop_loss: null });
    expect(headerValue(patchReq, "Idempotency-Key")).toBeUndefined();

    const deleteHook = renderHook(() => useDeleteCashFlow(), {
      wrapper: wrapperFor(qc),
    });
    await act(async () => {
      await deleteHook.result.current.mutateAsync({ id: "cf1" });
    });
    const deleteReq = lastRequest();
    expect(deleteReq.method?.toLowerCase()).toBe("delete");
    expect(deleteReq.url).toBe("/v1/cash-flows/cf1");
    expect(headerValue(deleteReq, "Idempotency-Key")).toBeUndefined();
  });

  it("surfaces typed ApiError and over-closing details from failed mutations", async () => {
    installMockApiAdapter(() => ({
      status: 422,
      data: {
        error: "over_closing",
        message: "over-closing: requested 10, available 2",
        details: {
          requested_quantity: "10",
          available_quantity: "2",
          entries: [],
        },
      },
    }));
    const qc = makeClient();
    const { result } = renderHook(() => useCreateEntry(), {
      wrapper: wrapperFor(qc),
    });

    await act(async () => {
      await expect(
        result.current.mutateAsync({ trackerId: "t1", body: createBody }),
      ).rejects.toBeInstanceOf(ApiError);
    });
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.error).toBeInstanceOf(ApiError);
    expect(result.current.error?.status).toBe(422);
    expect(result.current.error?.error).toBe("over_closing");
    expect(result.current.error?.details?.available_quantity).toBe("2");
    expect(extractErrorMessage(result.current.error)).toContain("2");
  });
});
