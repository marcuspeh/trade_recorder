import { apiClient, idempotencyHeaders } from "./client";
import type {
  Exit,
  ExitCreateRequest,
  ExitPatchRequest,
  ExitsCreateResponse,
} from "./types";

// Exit endpoints: backend/app/api/routes.go /api/v1/trackers/{id}/exits...

/** POST /v1/trackers/{trackerId}/exits — POST sends Idempotency-Key. */
export async function createExit(
  trackerId: string,
  body: ExitCreateRequest,
  idempotencyKey?: string,
): Promise<ExitsCreateResponse> {
  const res = await apiClient.post<ExitsCreateResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/exits`,
    body,
    { headers: idempotencyHeaders(idempotencyKey) },
  );
  return res.data;
}

/** GET /v1/exits/{id} */
export async function getExit(id: string): Promise<Exit> {
  const res = await apiClient.get<Exit>(
    `/v1/exits/${encodeURIComponent(id)}`,
  );
  return res.data;
}

/** PATCH /v1/exits/{id} */
export async function patchExit(
  id: string,
  patch: ExitPatchRequest,
): Promise<Exit> {
  const res = await apiClient.patch<Exit>(
    `/v1/exits/${encodeURIComponent(id)}`,
    patch,
  );
  return res.data;
}

/** DELETE /v1/exits/{id} — soft delete (204 No Content). */
export async function deleteExit(id: string): Promise<void> {
  await apiClient.delete<void>(`/v1/exits/${encodeURIComponent(id)}`);
}
