import { apiClient, buildQuery, idempotencyHeaders } from "./client";
import type {
  CashFlow,
  CashFlowCreateRequest,
  CashFlowListParams,
  CashFlowPatchRequest,
  CashFlowsListResponse,
} from "./types";

// Cash ledger endpoints: backend/app/api/routes.go /api/v1/...cash-flows...

/** POST /v1/trackers/{trackerId}/cash-flows — POST sends Idempotency-Key. */
export async function createCashFlow(
  trackerId: string,
  body: CashFlowCreateRequest,
  idempotencyKey?: string,
): Promise<CashFlow> {
  const res = await apiClient.post<CashFlow>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/cash-flows`,
    body,
    { headers: idempotencyHeaders(idempotencyKey) },
  );
  return res.data;
}

/** GET /v1/trackers/{trackerId}/cash-flows?from=&to= */
export async function listCashFlows(
  trackerId: string,
  filters: CashFlowListParams = {},
): Promise<CashFlowsListResponse> {
  const res = await apiClient.get<CashFlowsListResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/cash-flows${buildQuery({
      from: filters.from,
      to: filters.to,
    })}`,
  );
  return res.data;
}

/** PATCH /v1/cash-flows/{id} */
export async function patchCashFlow(
  id: string,
  patch: CashFlowPatchRequest,
): Promise<CashFlow> {
  const res = await apiClient.patch<CashFlow>(
    `/v1/cash-flows/${encodeURIComponent(id)}`,
    patch,
  );
  return res.data;
}

/** DELETE /v1/cash-flows/{id} — soft delete (204 No Content). */
export async function deleteCashFlow(id: string): Promise<void> {
  await apiClient.delete<void>(`/v1/cash-flows/${encodeURIComponent(id)}`);
}
