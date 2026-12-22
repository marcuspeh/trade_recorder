import axios, { AxiosError } from "axios";
import { ulid } from "../lib/ulid";

// Resolve the API base URL at build time via VITE_API_URL.
//
// Resolution order:
//   1. import.meta.env.VITE_API_URL — set by .env / .env.local / shell /
//      docker build-arg.
//   2. Fallback to the relative "/api" path, which works in dev via the
//      Vite proxy in vite.config.ts and in prod via the nginx proxy.
// Both proxies preserve the "/api" prefix because backend routes live
// under /api/v1, so resource paths passed to apiClient start with
// "/v1/..." (e.g. "/v1/trackers").
function resolveBaseURL(): string {
  const raw = import.meta.env.VITE_API_URL;
  if (typeof raw === "string" && raw.trim().length > 0) {
    return raw.trim().replace(/\/+$/, "");
  }
  return "/api";
}

export const ACTOR_HEADER = "X-Actor";
export const DEFAULT_ACTOR = "ui";
export const IDEMPOTENCY_KEY_HEADER = "Idempotency-Key";

export const apiClient = axios.create({
  baseURL: resolveBaseURL(),
  timeout: 15_000,
  headers: { Accept: "application/json", [ACTOR_HEADER]: DEFAULT_ACTOR },
});

// Default every request to X-Actor: ui. Callers can override per request by
// passing their own X-Actor header (e.g. `{ headers: { "X-Actor": "api" } }`).
apiClient.interceptors.request.use((config) => {
  const existing = config.headers.get(ACTOR_HEADER);
  if (existing === undefined || existing === null || String(existing).trim() === "") {
    config.headers.set(ACTOR_HEADER, DEFAULT_ACTOR);
  }
  return config;
});

/** Error envelope body from tech design §8. */
export interface ApiErrorEnvelope {
  error?: unknown;
  message?: unknown;
  details?: unknown;
}

/**
 * Typed error surfaced by every apiClient call. HTTP errors carry the backend
 * envelope `{error, message, details}`; transport errors use status 0 and
 * error "network_error".
 */
export class ApiError extends Error {
  readonly status: number;
  readonly error: string;
  readonly details: Record<string, unknown> | null;

  constructor(
    status: number,
    error: string,
    message: string,
    details: Record<string, unknown> | null = null,
  ) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.error = error;
    this.details = details;
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function apiErrorFromAxiosError(err: AxiosError): ApiError {
  const response = err.response;
  const status = response?.status ?? 0;
  const data: unknown = response?.data;
  if (isRecord(data)) {
    const code =
      typeof data.error === "string" && data.error.length > 0
        ? data.error
        : status > 0
          ? "http_error"
          : "network_error";
    const message =
      typeof data.message === "string" && data.message.length > 0
        ? data.message
        : err.message || "Request failed";
    const details = isRecord(data.details) ? data.details : null;
    return new ApiError(status, code, message, details);
  }
  if (status > 0) {
    return new ApiError(
      status,
      "http_error",
      err.message || `Request failed with status ${status}`,
    );
  }
  return new ApiError(0, "network_error", err.message || "Network error");
}

apiClient.interceptors.response.use(
  (response) => response,
  (error: unknown) => {
    if (axios.isAxiosError(error)) {
      return Promise.reject(apiErrorFromAxiosError(error));
    }
    return Promise.reject(error);
  },
);

function overClosingMessage(err: ApiError): string | null {
  const details = err.details;
  if (!details) return null;
  const available = details.available_quantity;
  if (available === undefined || available === null) return null;
  const availableText = String(available);
  if (err.message && err.message.includes(availableText)) return err.message;
  const requested = details.requested_quantity;
  const requestedText =
    requested === undefined || requested === null ? null : String(requested);
  if (err.message && !err.message.toLowerCase().startsWith("over-closing")) {
    return `${err.message} (available quantity: ${availableText})`;
  }
  if (requestedText !== null) {
    return `over-closing: requested ${requestedText}, available ${availableText}`;
  }
  return `over-closing: available ${availableText}`;
}

// Normalize backend / transport errors into a single user-facing string.
// ApiError envelopes use the backend message; over_closing falls back to
// details.available_quantity / requested_quantity when the message lacks them.
export function extractErrorMessage(err: unknown): string {
  let apiErr: ApiError | null = null;
  if (err instanceof ApiError) {
    apiErr = err;
  } else if (axios.isAxiosError(err)) {
    apiErr = apiErrorFromAxiosError(err);
  }
  if (apiErr) {
    if (apiErr.error === "over_closing") {
      const message = overClosingMessage(apiErr);
      if (message) return message;
    }
    if (apiErr.message) return apiErr.message;
    return apiErr.error || "Request failed";
  }
  if (err instanceof Error) return err.message;
  if (typeof err === "string") return err;
  return "Unknown error";
}

export type QueryParam = string | number | boolean | null | undefined | string[] | readonly string[];

// Build a query string from optional params: undefined/null/blank values are
// omitted, booleans become "true"/"false", and arrays are joined with commas
// (the backend accepts comma-separated status lists).
export function buildQuery(params: Record<string, QueryParam>): string {
  const search = new URLSearchParams();
  for (const [key, raw] of Object.entries(params)) {
    if (raw === undefined || raw === null) continue;
    if (Array.isArray(raw)) {
      const joined = raw
        .map((part) => String(part).trim())
        .filter((part) => part.length > 0)
        .join(",");
      if (joined.length > 0) search.set(key, joined);
      continue;
    }
    if (typeof raw === "boolean") {
      search.set(key, raw ? "true" : "false");
      continue;
    }
    const value = String(raw).trim();
    if (value.length > 0) search.set(key, value);
  }
  const query = search.toString();
  return query.length > 0 ? `?${query}` : "";
}

// Header for POST/PUT submissions: use the caller-provided key (a form can
// generate it once per submit) or generate a fresh ULID per request.
export function idempotencyHeaders(idempotencyKey?: string): Record<string, string> {
  const trimmed = idempotencyKey?.trim();
  const key = trimmed ? trimmed : ulid();
  return { [IDEMPOTENCY_KEY_HEADER]: key };
}
