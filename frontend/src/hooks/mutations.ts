import {
  useMutation,
  useQueryClient,
  type QueryClient,
  type UseMutationResult,
} from "@tanstack/react-query";
import {
  createCashFlow,
  deleteCashFlow,
  patchCashFlow,
} from "../api/cashFlows";
import type { ApiError } from "../api/client";
import { createEntry, deleteEntry, patchEntry } from "../api/entries";
import { createExit, deleteExit, patchExit } from "../api/exits";
import { patchTracker, upsertTracker } from "../api/trackers";
import type {
  CashFlow,
  CashFlowCreateRequest,
  CashFlowPatchRequest,
  EntryCreateRequest,
  EntryMutationResponse,
  EntryPatchRequest,
  Exit,
  ExitCreateRequest,
  ExitPatchRequest,
  ExitsCreateResponse,
  TrackerDetail,
  TrackerPatchRequest,
  TrackerUpsertRequest,
} from "../api/types";
import { ulid } from "../lib/ulid";
import { queryKeys } from "./queryKeys";

// Ledger mutations. Every successful mutation invalidates the derived reads
// that can change as a result: tracker summaries/details, entry lists/details
// (for entry/exit edits), cash flows (for cash-flow edits), positions, trades,
// equity, stats, overview and audit. POST/PUT creates send an Idempotency-Key
// ULID: callers may pass `idempotencyKey` (a form can generate it once per
// submission and reuse it on retry); otherwise one is generated per mutation
// invocation. PATCH/DELETE do not send a key.

export interface UpsertTrackerVariables {
  key: string;
  body: TrackerUpsertRequest;
  idempotencyKey?: string;
}

export interface PatchTrackerVariables {
  id: string;
  body: TrackerPatchRequest;
}

export interface CreateEntryVariables {
  trackerId: string;
  body: EntryCreateRequest;
  idempotencyKey?: string;
}

export interface PatchEntryVariables {
  id: string;
  body: EntryPatchRequest;
}

export interface DeleteEntryVariables {
  id: string;
}

export interface CreateExitVariables {
  trackerId: string;
  body: ExitCreateRequest;
  idempotencyKey?: string;
}

export interface PatchExitVariables {
  id: string;
  body: ExitPatchRequest;
}

export interface DeleteExitVariables {
  id: string;
}

export interface CreateCashFlowVariables {
  trackerId: string;
  body: CashFlowCreateRequest;
  idempotencyKey?: string;
}

export interface PatchCashFlowVariables {
  id: string;
  body: CashFlowPatchRequest;
}

export interface DeleteCashFlowVariables {
  id: string;
}

// Tracker metadata edits (upsert/patch) change list/detail rows, the overview
// tracker table and audit history; they do not change ledger analytics.
function invalidateTrackerMetadata(qc: QueryClient): void {
  void qc.invalidateQueries({ queryKey: queryKeys.trackers.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.overview.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.audit.all() });
}

interface LedgerInvalidationScope {
  entries?: boolean;
  cashFlows?: boolean;
}

// Ledger mutations change tracker summaries/detail plus every derived
// analytics view, the overview aggregate and audit history.
function invalidateLedger(
  qc: QueryClient,
  scope: LedgerInvalidationScope = {},
): void {
  void qc.invalidateQueries({ queryKey: queryKeys.trackers.all() });
  if (scope.entries) {
    void qc.invalidateQueries({ queryKey: queryKeys.entries.all() });
    void qc.invalidateQueries({ queryKey: queryKeys.exits.all() });
  }
  if (scope.cashFlows) {
    void qc.invalidateQueries({ queryKey: queryKeys.cashFlows.all() });
  }
  void qc.invalidateQueries({ queryKey: queryKeys.positions.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.trades.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.equity.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.stats.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.overview.all() });
  void qc.invalidateQueries({ queryKey: queryKeys.audit.all() });
}

export function useUpsertTracker(): UseMutationResult<
  TrackerDetail,
  ApiError,
  UpsertTrackerVariables
> {
  const qc = useQueryClient();
  return useMutation<TrackerDetail, ApiError, UpsertTrackerVariables>({
    mutationFn: ({ key, body, idempotencyKey }) =>
      upsertTracker(key, body, idempotencyKey ?? ulid()),
    onSuccess: () => {
      // UpsertTracker recomputes tracker_daily when started_at/ended_at
      // change, so derived analytics can change too: invalidate the full
      // ledger set including entries/exits (patchTracker remains
      // metadata-only).
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function usePatchTracker(): UseMutationResult<
  TrackerDetail,
  ApiError,
  PatchTrackerVariables
> {
  const qc = useQueryClient();
  return useMutation<TrackerDetail, ApiError, PatchTrackerVariables>({
    mutationFn: ({ id, body }) => patchTracker(id, body),
    onSuccess: () => {
      invalidateTrackerMetadata(qc);
    },
  });
}

export function useCreateEntry(): UseMutationResult<
  EntryMutationResponse,
  ApiError,
  CreateEntryVariables
> {
  const qc = useQueryClient();
  return useMutation<EntryMutationResponse, ApiError, CreateEntryVariables>({
    mutationFn: ({ trackerId, body, idempotencyKey }) =>
      createEntry(trackerId, body, idempotencyKey ?? ulid()),
    onSuccess: () => {
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function usePatchEntry(): UseMutationResult<
  EntryMutationResponse,
  ApiError,
  PatchEntryVariables
> {
  const qc = useQueryClient();
  return useMutation<EntryMutationResponse, ApiError, PatchEntryVariables>({
    mutationFn: ({ id, body }) => patchEntry(id, body),
    onSuccess: () => {
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function useDeleteEntry(): UseMutationResult<
  void,
  ApiError,
  DeleteEntryVariables
> {
  const qc = useQueryClient();
  return useMutation<void, ApiError, DeleteEntryVariables>({
    mutationFn: ({ id }) => deleteEntry(id),
    onSuccess: () => {
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function useCreateExit(): UseMutationResult<
  ExitsCreateResponse,
  ApiError,
  CreateExitVariables
> {
  const qc = useQueryClient();
  return useMutation<ExitsCreateResponse, ApiError, CreateExitVariables>({
    mutationFn: ({ trackerId, body, idempotencyKey }) =>
      createExit(trackerId, body, idempotencyKey ?? ulid()),
    onSuccess: () => {
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function usePatchExit(): UseMutationResult<
  Exit,
  ApiError,
  PatchExitVariables
> {
  const qc = useQueryClient();
  return useMutation<Exit, ApiError, PatchExitVariables>({
    mutationFn: ({ id, body }) => patchExit(id, body),
    onSuccess: () => {
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function useDeleteExit(): UseMutationResult<
  void,
  ApiError,
  DeleteExitVariables
> {
  const qc = useQueryClient();
  return useMutation<void, ApiError, DeleteExitVariables>({
    mutationFn: ({ id }) => deleteExit(id),
    onSuccess: () => {
      invalidateLedger(qc, { entries: true });
    },
  });
}

export function useCreateCashFlow(): UseMutationResult<
  CashFlow,
  ApiError,
  CreateCashFlowVariables
> {
  const qc = useQueryClient();
  return useMutation<CashFlow, ApiError, CreateCashFlowVariables>({
    mutationFn: ({ trackerId, body, idempotencyKey }) =>
      createCashFlow(trackerId, body, idempotencyKey ?? ulid()),
    onSuccess: () => {
      invalidateLedger(qc, { cashFlows: true });
    },
  });
}

export function usePatchCashFlow(): UseMutationResult<
  CashFlow,
  ApiError,
  PatchCashFlowVariables
> {
  const qc = useQueryClient();
  return useMutation<CashFlow, ApiError, PatchCashFlowVariables>({
    mutationFn: ({ id, body }) => patchCashFlow(id, body),
    onSuccess: () => {
      invalidateLedger(qc, { cashFlows: true });
    },
  });
}

export function useDeleteCashFlow(): UseMutationResult<
  void,
  ApiError,
  DeleteCashFlowVariables
> {
  const qc = useQueryClient();
  return useMutation<void, ApiError, DeleteCashFlowVariables>({
    mutationFn: ({ id }) => deleteCashFlow(id),
    onSuccess: () => {
      invalidateLedger(qc, { cashFlows: true });
    },
  });
}
