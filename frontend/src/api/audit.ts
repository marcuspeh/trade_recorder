import { apiClient, buildQuery } from "./client";
import type { AuditListParams, AuditListResponse } from "./types";

/** GET /v1/audit?entity_type=&entity_id=&tracker_id= */
export async function listAudit(
  params: AuditListParams = {},
): Promise<AuditListResponse> {
  const res = await apiClient.get<AuditListResponse>(
    `/v1/audit${buildQuery({
      entity_type: params.entity_type,
      entity_id: params.entity_id,
      tracker_id: params.tracker_id,
    })}`,
  );
  return res.data;
}
