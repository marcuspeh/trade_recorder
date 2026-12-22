import type { InternalAxiosRequestConfig } from "axios";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  headerValue,
  installMockApiAdapter,
  lastRequest,
  restoreMockApiAdapter,
} from "../test/mockAxios";
import {
  getEquity,
  getOverview,
  getPositions,
  getStats,
  getTrades,
} from "./analytics";
import { listAudit } from "./audit";
import {
  createCashFlow,
  deleteCashFlow,
  listCashFlows,
  patchCashFlow,
} from "./cashFlows";
import { createEntry, deleteEntry, getEntry, listEntries, patchEntry } from "./entries";
import { createExit, deleteExit, getExit, patchExit } from "./exits";
import { getTracker, listTrackers, patchTracker, upsertTracker } from "./trackers";

const ULID_PATTERN = /^[0-9A-HJKMNP-TV-Z]{26}$/;

// Mirror client.ts resolveBaseURL so assertions stay valid when VITE_API_URL
// is set in the test environment.
const configuredBaseURL = import.meta.env.VITE_API_URL?.trim();
const EXPECTED_BASE_URL = configuredBaseURL
  ? configuredBaseURL.replace(/\/+$/, "")
  : "/api";

function expectRequest(
  req: InternalAxiosRequestConfig,
  method: string,
  url: string,
): void {
  expect(req.method?.toLowerCase()).toBe(method);
  expect(req.baseURL).toBe(EXPECTED_BASE_URL);
  expect(req.url).toBe(url);
  expect(headerValue(req, "X-Actor")).toBe("ui");
}

function bodyOf(req: InternalAxiosRequestConfig): unknown {
  return req.data === undefined ? undefined : JSON.parse(String(req.data));
}

function queryOf(url: string | undefined): URLSearchParams {
  const value = url ?? "";
  const index = value.indexOf("?");
  return new URLSearchParams(index >= 0 ? value.slice(index + 1) : "");
}

describe("resource API modules", () => {
  beforeEach(() => {
    // Respond with a marker so wrappers can be checked to return res.data.
    installMockApiAdapter(() => ({ data: { marker: "response" } }));
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  describe("trackers", () => {
    it("upsertTracker PUTs /v1/trackers/{key} with encoded key and Idempotency-Key", async () => {
      const body = {
        mode: "live" as const,
        name: "Momentum",
        started_at: "2026-01-01T00:00:00Z",
      };
      const data = await upsertTracker("strategy/run 1", body);
      expect(data).toEqual({ marker: "response" });

      const req = lastRequest();
      expectRequest(req, "put", "/v1/trackers/strategy%2Frun%201");
      expect(bodyOf(req)).toEqual(body);
      expect(headerValue(req, "Idempotency-Key")).toMatch(ULID_PATTERN);
    });

    it("upsertTracker uses an explicit idempotency key when provided", async () => {
      await upsertTracker("k1", {
        mode: "backtest",
        name: "BT",
        started_at: "2026-01-01T00:00:00Z",
      }, "submit-1");
      expect(headerValue(lastRequest(), "Idempotency-Key")).toBe("submit-1");
    });

    it("listTrackers GETs /v1/trackers with optional filters", async () => {
      await listTrackers();
      expectRequest(lastRequest(), "get", "/v1/trackers");

      await listTrackers({ mode: "backtest", archived: false });
      const req = lastRequest();
      expectRequest(req, "get", "/v1/trackers?mode=backtest&archived=false");
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });

    it("getTracker GETs /v1/trackers/{id}", async () => {
      await getTracker("trk 1");
      expectRequest(lastRequest(), "get", "/v1/trackers/trk%201");
    });

    it("patchTracker PATCHes /v1/trackers/{id} without Idempotency-Key", async () => {
      const patch = { notes: null, tags: ["a"], archived: true };
      await patchTracker("t1", patch);
      const req = lastRequest();
      expectRequest(req, "patch", "/v1/trackers/t1");
      expect(bodyOf(req)).toEqual(patch);
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });
  });

  describe("entries", () => {
    const createBody = {
      symbol: "AAPL",
      side: "LONG" as const,
      quantity: "10",
      price: 190.25,
      executed_at: "2026-01-02T14:30:00Z",
      stop_loss: 185,
      take_profit: null,
      notes: "manual",
      tags: ["breakout"],
    };

    it("createEntry POSTs /v1/trackers/{id}/entries with a generated ULID", async () => {
      await createEntry("t1", createBody);
      const req = lastRequest();
      expectRequest(req, "post", "/v1/trackers/t1/entries");
      expect(bodyOf(req)).toEqual(createBody);
      const key = headerValue(req, "Idempotency-Key");
      expect(key).toMatch(ULID_PATTERN);

      await createEntry("t1", createBody);
      expect(headerValue(lastRequest(), "Idempotency-Key")).not.toBe(key);
    });

    it("createEntry passes an explicit idempotency key through", async () => {
      await createEntry("t1", createBody, "form-key");
      expect(headerValue(lastRequest(), "Idempotency-Key")).toBe("form-key");
    });

    it("listEntries GETs encoded filters including comma-joined status", async () => {
      await listEntries("t1", {
        status: ["OPEN", "PARTIALLY_CLOSED"],
        symbol: "AAPL",
        from: "2026-01-01T00:00:00Z",
        to: "2026-02-01T00:00:00Z",
      });
      const req = lastRequest();
      expect(req.method?.toLowerCase()).toBe("get");
      expect(req.baseURL).toBe(EXPECTED_BASE_URL);
      expect(req.url?.startsWith("/v1/trackers/t1/entries?")).toBe(true);
      const params = queryOf(req.url);
      expect(params.get("status")).toBe("OPEN,PARTIALLY_CLOSED");
      expect(params.get("symbol")).toBe("AAPL");
      expect(params.get("from")).toBe("2026-01-01T00:00:00Z");
      expect(params.get("to")).toBe("2026-02-01T00:00:00Z");
      expect(headerValue(req, "X-Actor")).toBe("ui");

      await listEntries("t1");
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/entries");
    });

    it("getEntry GETs /v1/entries/{id}", async () => {
      await getEntry("e/1");
      expectRequest(lastRequest(), "get", "/v1/entries/e%2F1");
    });

    it("patchEntry PATCHes without Idempotency-Key and preserves explicit nulls", async () => {
      const patch = { stop_loss: null, price: "12.5", initial_tp: null };
      await patchEntry("e1", patch);
      const req = lastRequest();
      expectRequest(req, "patch", "/v1/entries/e1");
      expect(bodyOf(req)).toEqual(patch);
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });

    it("deleteEntry DELETEs without Idempotency-Key", async () => {
      await deleteEntry("e1");
      const req = lastRequest();
      expectRequest(req, "delete", "/v1/entries/e1");
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });
  });

  describe("exits", () => {
    const exitBody = {
      quantity: "4",
      price: 200,
      executed_at: "2026-01-03T15:00:00Z",
      entry_id: "e1",
      reason: "TP" as const,
      notes: null,
    };

    it("createExit POSTs /v1/trackers/{id}/exits with Idempotency-Key", async () => {
      await createExit("t1", exitBody, "exit-key");
      const req = lastRequest();
      expectRequest(req, "post", "/v1/trackers/t1/exits");
      expect(bodyOf(req)).toEqual(exitBody);
      expect(headerValue(req, "Idempotency-Key")).toBe("exit-key");

      await createExit("t1", exitBody);
      expect(headerValue(lastRequest(), "Idempotency-Key")).toMatch(ULID_PATTERN);
    });

    it("getExit GETs /v1/exits/{id}", async () => {
      await getExit("x1");
      expectRequest(lastRequest(), "get", "/v1/exits/x1");
    });

    it("patchExit PATCHes /v1/exits/{id} without Idempotency-Key", async () => {
      const patch = { reason: "MANUAL" as const, notes: "corrected" };
      await patchExit("x1", patch);
      const req = lastRequest();
      expectRequest(req, "patch", "/v1/exits/x1");
      expect(bodyOf(req)).toEqual(patch);
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });

    it("deleteExit DELETEs /v1/exits/{id} without Idempotency-Key", async () => {
      await deleteExit("x1");
      const req = lastRequest();
      expectRequest(req, "delete", "/v1/exits/x1");
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });
  });

  describe("cashFlows", () => {
    const cashBody = {
      type: "DEPOSIT" as const,
      amount: 1000,
      occurred_at: "2026-01-02T00:00:00Z",
      note: "initial",
    };

    it("createCashFlow POSTs /v1/trackers/{id}/cash-flows with Idempotency-Key", async () => {
      await createCashFlow("t1", cashBody);
      const req = lastRequest();
      expectRequest(req, "post", "/v1/trackers/t1/cash-flows");
      expect(bodyOf(req)).toEqual(cashBody);
      expect(headerValue(req, "Idempotency-Key")).toMatch(ULID_PATTERN);
    });

    it("listCashFlows GETs /v1/trackers/{id}/cash-flows with from/to", async () => {
      await listCashFlows("t1", {
        from: "2026-01-01T00:00:00Z",
        to: "2026-02-01T00:00:00Z",
      });
      const req = lastRequest();
      expect(req.method?.toLowerCase()).toBe("get");
      expect(req.url?.startsWith("/v1/trackers/t1/cash-flows?")).toBe(true);
      const params = queryOf(req.url);
      expect(params.get("from")).toBe("2026-01-01T00:00:00Z");
      expect(params.get("to")).toBe("2026-02-01T00:00:00Z");
      expect(headerValue(req, "X-Actor")).toBe("ui");

      await listCashFlows("t1");
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/cash-flows");
    });

    it("patchCashFlow PATCHes /v1/cash-flows/{id} without Idempotency-Key", async () => {
      const patch = { amount: "500", symbol: null };
      await patchCashFlow("cf1", patch);
      const req = lastRequest();
      expectRequest(req, "patch", "/v1/cash-flows/cf1");
      expect(bodyOf(req)).toEqual(patch);
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });

    it("deleteCashFlow DELETEs /v1/cash-flows/{id} without Idempotency-Key", async () => {
      await deleteCashFlow("cf1");
      const req = lastRequest();
      expectRequest(req, "delete", "/v1/cash-flows/cf1");
      expect(headerValue(req, "Idempotency-Key")).toBeUndefined();
    });
  });

  describe("analytics", () => {
    it("getPositions GETs /v1/trackers/{id}/positions", async () => {
      await getPositions("t1");
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/positions");
    });

    it("getTrades GETs /v1/trackers/{id}/trades with all filters", async () => {
      await getTrades("t1", {
        symbol: "AAPL",
        side: "SHORT",
        status: ["OPEN", "CLOSED"],
        reason: "SL",
        from: "2026-01-01",
        to: "2026-01-31",
      });
      const req = lastRequest();
      expect(req.method?.toLowerCase()).toBe("get");
      expect(req.url?.startsWith("/v1/trackers/t1/trades?")).toBe(true);
      const params = queryOf(req.url);
      expect(params.get("symbol")).toBe("AAPL");
      expect(params.get("side")).toBe("SHORT");
      expect(params.get("status")).toBe("OPEN,CLOSED");
      expect(params.get("reason")).toBe("SL");
      expect(params.get("from")).toBe("2026-01-01");
      expect(params.get("to")).toBe("2026-01-31");
      expect(headerValue(req, "X-Actor")).toBe("ui");

      await getTrades("t1");
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/trades");
    });

    it("getEquity GETs /v1/trackers/{id}/equity with optional range", async () => {
      await getEquity("t1", { from: "2026-01-01", to: "2026-03-01" });
      const req = lastRequest();
      expect(req.url).toBe("/v1/trackers/t1/equity?from=2026-01-01&to=2026-03-01");
      expect(headerValue(req, "X-Actor")).toBe("ui");

      await getEquity("t1");
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/equity");
    });

    it("getStats GETs /v1/trackers/{id}/stats with optional range", async () => {
      await getStats("t1", { from: "2026-01-01" });
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/stats?from=2026-01-01");
      await getStats("t1");
      expectRequest(lastRequest(), "get", "/v1/trackers/t1/stats");
    });

    it("getOverview GETs /v1/overview with optional mode/range", async () => {
      await getOverview();
      expectRequest(lastRequest(), "get", "/v1/overview");
      await getOverview({ mode: "backtest", from: "2026-01-01", to: "2026-02-01" });
      expectRequest(
        lastRequest(),
        "get",
        "/v1/overview?mode=backtest&from=2026-01-01&to=2026-02-01",
      );
    });
  });

  describe("audit", () => {
    it("listAudit GETs /v1/audit with optional filters", async () => {
      await listAudit();
      expectRequest(lastRequest(), "get", "/v1/audit");

      await listAudit({ entity_type: "entry", entity_id: "e1", tracker_id: "t1" });
      const req = lastRequest();
      expect(req.method?.toLowerCase()).toBe("get");
      expect(req.url?.startsWith("/v1/audit?")).toBe(true);
      const params = queryOf(req.url);
      expect(params.get("entity_type")).toBe("entry");
      expect(params.get("entity_id")).toBe("e1");
      expect(params.get("tracker_id")).toBe("t1");
      expect(headerValue(req, "X-Actor")).toBe("ui");
    });
  });
});
