import { apiClient, buildQuery } from "./client";
import type {
  DateRangeParams,
  EquitySeries,
  OverviewParams,
  OverviewResponse,
  PositionsListResponse,
  StatsResponse,
  TradeListParams,
  TradesListResponse,
} from "./types";

// Analytics endpoints: backend/app/api/routes.go /api/v1/trackers/{id}/...
// and GET /api/v1/overview.

/** GET /v1/trackers/{trackerId}/positions */
export async function getPositions(
  trackerId: string,
): Promise<PositionsListResponse> {
  const res = await apiClient.get<PositionsListResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/positions`,
  );
  return res.data;
}

/** GET /v1/trackers/{trackerId}/trades?symbol=&side=&status=&reason=&from=&to= */
export async function getTrades(
  trackerId: string,
  filters: TradeListParams = {},
): Promise<TradesListResponse> {
  const query = buildQuery({
    symbol: filters.symbol,
    side: filters.side,
    status: filters.status,
    reason: filters.reason,
    from: filters.from,
    to: filters.to,
  });
  const res = await apiClient.get<TradesListResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/trades${query}`,
  );
  return res.data;
}

/** GET /v1/trackers/{trackerId}/equity?from=&to= */
export async function getEquity(
  trackerId: string,
  range: DateRangeParams = {},
): Promise<EquitySeries> {
  const res = await apiClient.get<EquitySeries>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/equity${buildQuery({
      from: range.from,
      to: range.to,
    })}`,
  );
  return res.data;
}

/** GET /v1/trackers/{trackerId}/stats?from=&to= */
export async function getStats(
  trackerId: string,
  range: DateRangeParams = {},
): Promise<StatsResponse> {
  const res = await apiClient.get<StatsResponse>(
    `/v1/trackers/${encodeURIComponent(trackerId)}/stats${buildQuery({
      from: range.from,
      to: range.to,
    })}`,
  );
  return res.data;
}

/** GET /v1/overview?mode=&from=&to= */
export async function getOverview(
  params: OverviewParams = {},
): Promise<OverviewResponse> {
  const res = await apiClient.get<OverviewResponse>(
    `/v1/overview${buildQuery({
      mode: params.mode,
      from: params.from,
      to: params.to,
    })}`,
  );
  return res.data;
}
