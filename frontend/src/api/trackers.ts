import { apiClient, buildQuery, idempotencyHeaders } from "./client";
import type {
  TrackerDetail,
  TrackerListParams,
  TrackerPatchRequest,
  TrackerUpsertRequest,
  TrackersListResponse,
} from "./types";

// Tracker endpoints: backend/app/api/routes.go /api/v1/trackers...

/** PUT /v1/trackers/{key} — upsert tracker metadata. PUT sends Idempotency-Key. */
export async function upsertTracker(
  key: string,
  body: TrackerUpsertRequest,
  idempotencyKey?: string,
): Promise<TrackerDetail> {
  const res = await apiClient.put<TrackerDetail>(
    `/v1/trackers/${encodeURIComponent(key)}`,
    body,
    { headers: idempotencyHeaders(idempotencyKey) },
  );
  return res.data;
}

/** GET /v1/trackers?mode=&archived= */
export async function listTrackers(
  params: TrackerListParams = {},
): Promise<TrackersListResponse> {
  const res = await apiClient.get<TrackersListResponse>(
    `/v1/trackers${buildQuery({ mode: params.mode, archived: params.archived })}`,
  );
  return res.data;
}

/** GET /v1/trackers/{id} */
export async function getTracker(id: string): Promise<TrackerDetail> {
  const res = await apiClient.get<TrackerDetail>(
    `/v1/trackers/${encodeURIComponent(id)}`,
  );
  return res.data;
}

/** PATCH /v1/trackers/{id} — user-owned fields (notes, tags, archived). */
export async function patchTracker(
  id: string,
  patch: TrackerPatchRequest,
): Promise<TrackerDetail> {
  const res = await apiClient.patch<TrackerDetail>(
    `/v1/trackers/${encodeURIComponent(id)}`,
    patch,
  );
  return res.data;
}
