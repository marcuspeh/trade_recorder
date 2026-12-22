import { AxiosError, type AxiosResponse } from "axios";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  apiClient,
  ApiError,
  buildQuery,
  extractErrorMessage,
  idempotencyHeaders,
} from "./client";
import {
  headerValue,
  installMockApiAdapter,
  lastRequest,
  mockRequests,
  restoreMockApiAdapter,
  setMockApiResponder,
} from "../test/mockAxios";

describe("apiClient", () => {
  beforeEach(() => {
    installMockApiAdapter(() => ({ data: { ok: true } }));
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("keeps the /api base URL, timeout and JSON accept header", async () => {
    const configured = import.meta.env.VITE_API_URL?.trim();
    const expectedBaseURL = configured
      ? configured.replace(/\/+$/, "")
      : "/api";
    expect(apiClient.defaults.baseURL).toBe(expectedBaseURL);
    expect(apiClient.defaults.timeout).toBe(15_000);
    await apiClient.get("/v1/overview");
    expect(headerValue(lastRequest(), "Accept")).toBe("application/json");
  });

  it("sends X-Actor: ui by default on every request", async () => {
    await apiClient.get("/v1/overview");
    await apiClient.post("/v1/trackers/t1/entries", { symbol: "AAPL" });

    expect(mockRequests).toHaveLength(2);
    for (const request of mockRequests) {
      expect(headerValue(request, "X-Actor")).toBe("ui");
    }
    expect(headerValue(lastRequest(), "Accept")).toBe("application/json");
  });

  it("allows a per-request X-Actor override", async () => {
    await apiClient.get("/v1/overview", { headers: { "X-Actor": "api" } });
    expect(headerValue(lastRequest(), "X-Actor")).toBe("api");

    await apiClient.get("/v1/overview", { headers: { "x-actor": "framework" } });
    expect(headerValue(lastRequest(), "X-Actor")).toBe("framework");
  });

  it("converts a backend error envelope into a typed ApiError", async () => {
    setMockApiResponder(() => ({
      status: 422,
      data: {
        error: "over_closing",
        message: "over-closing: requested 10, available 4",
        details: {
          requested_quantity: "10",
          available_quantity: "4",
          entries: [],
        },
      },
    }));

    let caught: unknown;
    try {
      await apiClient.post("/v1/trackers/t1/exits", { quantity: 10 });
    } catch (err) {
      caught = err;
    }

    expect(caught).toBeInstanceOf(ApiError);
    const apiErr = caught as ApiError;
    expect(apiErr.name).toBe("ApiError");
    expect(apiErr.status).toBe(422);
    expect(apiErr.error).toBe("over_closing");
    expect(apiErr.message).toBe("over-closing: requested 10, available 4");
    expect(apiErr.details).toEqual({
      requested_quantity: "10",
      available_quantity: "4",
      entries: [],
    });
    expect(extractErrorMessage(caught)).toBe(
      "over-closing: requested 10, available 4",
    );
  });

  it("converts validation_error envelopes and preserves details.field", async () => {
    setMockApiResponder(() => ({
      status: 400,
      data: {
        error: "validation_error",
        message: "quantity must be > 0",
        details: { field: "quantity" },
      },
    }));

    await expect(apiClient.post("/v1/trackers/t1/entries", {})).rejects.toMatchObject({
      status: 400,
      error: "validation_error",
      message: "quantity must be > 0",
      details: { field: "quantity" },
    });
  });

  it("wraps network failures as ApiError with status 0", async () => {
    setMockApiResponder(() => {
      throw new AxiosError("Network Error", AxiosError.ERR_NETWORK);
    });

    await expect(apiClient.get("/v1/overview")).rejects.toMatchObject({
      status: 0,
      error: "network_error",
      message: "Network Error",
      details: null,
    });
  });

  it("falls back to http_error for non-envelope error responses", async () => {
    setMockApiResponder(() => ({ status: 502, data: "<html>bad gateway</html>" }));

    await expect(apiClient.get("/v1/overview")).rejects.toMatchObject({
      status: 502,
      error: "http_error",
      details: null,
    });
  });
});

describe("extractErrorMessage", () => {
  it("uses over_closing details when the message lacks the available quantity", () => {
    const err = new ApiError(422, "over_closing", "over-closing", {
      available_quantity: "4.5",
      requested_quantity: "10",
    });
    expect(extractErrorMessage(err)).toBe(
      "over-closing: requested 10, available 4.5",
    );

    const messageOnly = new ApiError(422, "over_closing", "over-closing", {
      available_quantity: "4.5",
    });
    expect(extractErrorMessage(messageOnly)).toBe("over-closing: available 4.5");
  });

  it("handles a backend envelope on a raw AxiosError", () => {
    const response: AxiosResponse = {
      data: {
        error: "external_id_deleted",
        message: "external_id belongs to a deleted record",
        details: { entity: "entry", external_id: "ext-1" },
      },
      status: 409,
      statusText: "Conflict",
      headers: {},
      config: { headers: {} } as AxiosResponse["config"],
    };
    const err = new AxiosError(
      "Request failed with status code 409",
      AxiosError.ERR_BAD_REQUEST,
      undefined,
      undefined,
      response,
    );
    expect(extractErrorMessage(err)).toBe(
      "external_id belongs to a deleted record",
    );
  });

  it("falls back to Error/string messages", () => {
    expect(extractErrorMessage(new Error("boom"))).toBe("boom");
    expect(extractErrorMessage("plain")).toBe("plain");
    expect(extractErrorMessage(null)).toBe("Unknown error");
    expect(extractErrorMessage({})).toBe("Unknown error");
  });
});

describe("buildQuery", () => {
  it("omits null/undefined/blank values and serializes booleans and arrays", () => {
    expect(buildQuery({})).toBe("");
    expect(
      buildQuery({
        mode: "live",
        archived: false,
        empty: "",
        missing: undefined,
        nothing: null,
      }),
    ).toBe("?mode=live&archived=false");
    expect(buildQuery({ status: ["OPEN", "PARTIALLY_CLOSED"], symbol: " aapl " })).toBe(
      "?status=OPEN%2CPARTIALLY_CLOSED&symbol=aapl",
    );
    expect(buildQuery({ status: [] })).toBe("");
  });
});

describe("idempotencyHeaders", () => {
  it("generates a ULID when no explicit key is given", () => {
    const first = idempotencyHeaders();
    const second = idempotencyHeaders();
    expect(first["Idempotency-Key"]).toMatch(/^[0-9A-HJKMNP-TV-Z]{26}$/);
    expect(second["Idempotency-Key"]).toMatch(/^[0-9A-HJKMNP-TV-Z]{26}$/);
    expect(first["Idempotency-Key"]).not.toBe(second["Idempotency-Key"]);
  });

  it("uses a trimmed explicit key when provided", () => {
    expect(idempotencyHeaders("form-submit-1")).toEqual({
      "Idempotency-Key": "form-submit-1",
    });
    expect(idempotencyHeaders("  form-submit-1  ")).toEqual({
      "Idempotency-Key": "form-submit-1",
    });
    expect(idempotencyHeaders("  ")).toMatchObject({
      "Idempotency-Key": expect.stringMatching(/^[0-9A-HJKMNP-TV-Z]{26}$/),
    });
  });
});
