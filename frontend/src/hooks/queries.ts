import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import {
  getEquity,
  getOverview,
  getPositions,
  getStats,
  getTrades,
} from "../api/analytics";
import { listAudit } from "../api/audit";
import { listCashFlows } from "../api/cashFlows";
import type { ApiError } from "../api/client";
import { getEntry, listEntries } from "../api/entries";
import { getExit } from "../api/exits";
import { getTracker, listTrackers } from "../api/trackers";
import type {
  AuditListParams,
  AuditListResponse,
  CashFlowListParams,
  CashFlowsListResponse,
  DateRangeParams,
  EntriesListResponse,
  EntryDetail,
  EntryListParams,
  EquitySeries,
  Exit,
  OverviewParams,
  OverviewResponse,
  PositionsListResponse,
  StatsResponse,
  TradeListParams,
  TradesListResponse,
  TrackerDetail,
  TrackerListParams,
  TrackersListResponse,
} from "../api/types";
import { queryKeys } from "./queryKeys";

// React Query v5 read hooks around the typed API modules. Pages import these
// instead of touching `useQuery` directly so query keys, staleTime and enabled
// guards live in one place. Errors are surfaced as the typed ApiError
// produced by apiClient's response interceptor.

const DEFAULT_STALE_TIME = 30_000;

function hasValue(id: string): boolean {
  return id.trim().length > 0;
}

export function useTrackers(
  params: TrackerListParams = {},
): UseQueryResult<TrackersListResponse, ApiError> {
  return useQuery<TrackersListResponse, ApiError>({
    queryKey: queryKeys.trackers.list(params),
    queryFn: () => listTrackers(params),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useTracker(
  id: string,
): UseQueryResult<TrackerDetail, ApiError> {
  return useQuery<TrackerDetail, ApiError>({
    queryKey: queryKeys.trackers.detail(id),
    queryFn: () => getTracker(id),
    enabled: hasValue(id),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useEntries(
  trackerId: string,
  filters: EntryListParams = {},
): UseQueryResult<EntriesListResponse, ApiError> {
  return useQuery<EntriesListResponse, ApiError>({
    queryKey: queryKeys.entries.list(trackerId, filters),
    queryFn: () => listEntries(trackerId, filters),
    enabled: hasValue(trackerId),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useEntry(
  id: string,
): UseQueryResult<EntryDetail, ApiError> {
  return useQuery<EntryDetail, ApiError>({
    queryKey: queryKeys.entries.detail(id),
    queryFn: () => getEntry(id),
    enabled: hasValue(id),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useExit(
  id: string,
): UseQueryResult<Exit, ApiError> {
  return useQuery<Exit, ApiError>({
    queryKey: queryKeys.exits.detail(id),
    queryFn: () => getExit(id),
    enabled: hasValue(id),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function usePositions(
  trackerId: string,
): UseQueryResult<PositionsListResponse, ApiError> {
  return useQuery<PositionsListResponse, ApiError>({
    queryKey: queryKeys.positions.byTracker(trackerId),
    queryFn: () => getPositions(trackerId),
    enabled: hasValue(trackerId),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useTrades(
  trackerId: string,
  filters: TradeListParams = {},
): UseQueryResult<TradesListResponse, ApiError> {
  return useQuery<TradesListResponse, ApiError>({
    queryKey: queryKeys.trades.byTracker(trackerId, filters),
    queryFn: () => getTrades(trackerId, filters),
    enabled: hasValue(trackerId),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useEquity(
  trackerId: string,
  range: DateRangeParams = {},
): UseQueryResult<EquitySeries, ApiError> {
  return useQuery<EquitySeries, ApiError>({
    queryKey: queryKeys.equity.byTracker(trackerId, range),
    queryFn: () => getEquity(trackerId, range),
    enabled: hasValue(trackerId),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useStats(
  trackerId: string,
  range: DateRangeParams = {},
): UseQueryResult<StatsResponse, ApiError> {
  return useQuery<StatsResponse, ApiError>({
    queryKey: queryKeys.stats.byTracker(trackerId, range),
    queryFn: () => getStats(trackerId, range),
    enabled: hasValue(trackerId),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useOverview(
  params: OverviewParams = {},
): UseQueryResult<OverviewResponse, ApiError> {
  return useQuery<OverviewResponse, ApiError>({
    queryKey: queryKeys.overview.detail(params),
    queryFn: () => getOverview(params),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useAudit(
  params: AuditListParams = {},
): UseQueryResult<AuditListResponse, ApiError> {
  return useQuery<AuditListResponse, ApiError>({
    queryKey: queryKeys.audit.list(params),
    queryFn: () => listAudit(params),
    staleTime: DEFAULT_STALE_TIME,
  });
}

export function useCashFlows(
  trackerId: string,
  filters: CashFlowListParams = {},
): UseQueryResult<CashFlowsListResponse, ApiError> {
  return useQuery<CashFlowsListResponse, ApiError>({
    queryKey: queryKeys.cashFlows.byTracker(trackerId, filters),
    queryFn: () => listCashFlows(trackerId, filters),
    enabled: hasValue(trackerId),
    staleTime: DEFAULT_STALE_TIME,
  });
}
