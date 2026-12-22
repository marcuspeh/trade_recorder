import { apiClient, buildQuery, idempotencyHeaders } from "./client";
import type {
  EntriesListResponse,
  EntryCreateRequest,
  EntryDetail,
  EntryListParams,
  EntryMutationResponse,
  EntryPatchRequest,
} from "./types";

// Entry endpoints: backend/app/api/routes.go /api/v1/trackers/{id}/entries...

/** POST /v1/trackers/{trackerId}/entries — POST sends Idempotency-Key. */
export async function createEntry(
  trackerId: string,
  body: EntryCreateRequest,
  idempotencyKey?: string,
): Promise<EntryMutationResponse> {
  const res = await apiClient.post<EntryMutationResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/entries`,
    body,
    { headers: idempotencyHeaders(idempotencyKey) },
  );
  return res.data;
}

/** GET /v1/trackers/{trackerId}/entries?status=&symbol=&from=&to= */
export async function listEntries(
  trackerId: string,
  filters: EntryListParams = {},
): Promise<EntriesListResponse> {
  const query = buildQuery({
    status: filters.status,
    symbol: filters.symbol,
    from: filters.from,
    to: filters.to,
  });
  const res = await apiClient.get<EntriesListResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/entries${query}`,
  );
  return res.data;
}

/** GET /v1/entries/{id} — entry, exits, SL/TP history, realized totals. */
export async function getEntry(id: string): Promise<EntryDetail> {
  const res = await apiClient.get<EntryDetail>(
    `/v1/entries/${encodeURIComponent(id)}`,
  );
  return res.data;
}

/** PATCH /v1/entries/{id} */
export async function patchEntry(
  id: string,
  patch: EntryPatchRequest,
): Promise<EntryMutationResponse> {
  const res = await apiClient.patch<EntryMutationResponse>(
    `/v1/entries/${encodeURIComponent(id)}`,
    patch,
  );
  return res.data;
}

/** DELETE /v1/entries/{id} — soft delete (204 No Content). */
export async function deleteEntry(id: string): Promise<void> {
  await apiClient.delete<void>(`/v1/entries/${encodeURIComponent(id)}`);
}
