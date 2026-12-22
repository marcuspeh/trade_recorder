// Centralized query-key factory so caches stay consistent across the app.
// Keys are hierarchical so `invalidateQueries` can target a whole resource
// (`.all()`) or one parameterized query. Always go through these helpers
// instead of inlining string keys at call sites.

import type {
  AuditListParams,
  CashFlowListParams,
  DateRangeParams,
  EntryListParams,
  OverviewParams,
  TradeListParams,
  TrackerListParams,
} from "../api/types";

export const queryKeys = {
  trackers: {
    all: () => ["trackers"] as const,
    list: (params: TrackerListParams = {}) => ["trackers", "list", params] as const,
    detail: (id: string) => ["trackers", "detail", id] as const,
  },
  entries: {
    all: () => ["entries"] as const,
    list: (trackerId: string, params: EntryListParams = {}) =>
      ["entries", "list", trackerId, params] as const,
    detail: (id: string) => ["entries", "detail", id] as const,
  },
  exits: {
    all: () => ["exits"] as const,
    detail: (id: string) => ["exits", "detail", id] as const,
  },
  positions: {
    all: () => ["positions"] as const,
    byTracker: (trackerId: string) => ["positions", trackerId] as const,
  },
  trades: {
    all: () => ["trades"] as const,
    byTracker: (trackerId: string, params: TradeListParams = {}) =>
      ["trades", trackerId, params] as const,
  },
  equity: {
    all: () => ["equity"] as const,
    byTracker: (trackerId: string, params: DateRangeParams = {}) =>
      ["equity", trackerId, params] as const,
  },
  stats: {
    all: () => ["stats"] as const,
    byTracker: (trackerId: string, params: DateRangeParams = {}) =>
      ["stats", trackerId, params] as const,
  },
  overview: {
    all: () => ["overview"] as const,
    detail: (params: OverviewParams = {}) => ["overview", params] as const,
  },
  audit: {
    all: () => ["audit"] as const,
    list: (params: AuditListParams = {}) => ["audit", params] as const,
  },
  cashFlows: {
    all: () => ["cash-flows"] as const,
    byTracker: (trackerId: string, params: CashFlowListParams = {}) =>
      ["cash-flows", trackerId, params] as const,
  },
} as const;
