import {
  AxiosError,
  type AxiosAdapter,
  type AxiosResponse,
  type InternalAxiosRequestConfig,
} from "axios";
import { apiClient } from "../api/client";

// Test helper: install a deterministic axios adapter on the shared apiClient
// singleton so resource modules, request headers, response-error conversion
// and React Query hooks can be exercised without a real network.

export interface MockApiResponse {
  status?: number;
  data?: unknown;
}

export type MockApiResponder = (
  config: InternalAxiosRequestConfig,
) => MockApiResponse | Promise<MockApiResponse>;

export const mockRequests: InternalAxiosRequestConfig[] = [];

// Captured at module load, before any test installs the mock adapter.
const originalAdapter = apiClient.defaults.adapter;
let responder: MockApiResponder = () => ({ data: {} });

export function installMockApiAdapter(initial?: MockApiResponder): void {
  mockRequests.length = 0;
  responder = initial ?? (() => ({ data: {} }));
  const adapter: AxiosAdapter = async (config) => {
    mockRequests.push(config);
    const result = await responder(config);
    const status = result.status ?? 200;
    const response: AxiosResponse = {
      data: result.data,
      status,
      statusText: status >= 200 && status < 300 ? "OK" : "Error",
      headers: {},
      config,
    };
    if (status >= 200 && status < 300) {
      return response;
    }
    throw new AxiosError(
      `Request failed with status code ${status}`,
      status >= 500 ? AxiosError.ERR_BAD_RESPONSE : AxiosError.ERR_BAD_REQUEST,
      config,
      null,
      response,
    );
  };
  apiClient.defaults.adapter = adapter;
}

export function setMockApiResponder(next: MockApiResponder): void {
  responder = next;
}

export function restoreMockApiAdapter(): void {
  mockRequests.length = 0;
  responder = () => ({ data: {} });
  apiClient.defaults.adapter = originalAdapter;
}

export function lastRequest(): InternalAxiosRequestConfig {
  const request = mockRequests[mockRequests.length - 1];
  if (!request) {
    throw new Error("no request captured");
  }
  return request;
}

export function headerValue(
  config: InternalAxiosRequestConfig,
  name: string,
): string | undefined {
  const value = config.headers.get(name);
  if (value === undefined || value === null) return undefined;
  return String(value);
}
