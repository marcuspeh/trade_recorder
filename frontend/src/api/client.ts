import axios from "axios";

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

export const apiClient = axios.create({
  baseURL: resolveBaseURL(),
  timeout: 15_000,
  headers: { Accept: "application/json" },
});
