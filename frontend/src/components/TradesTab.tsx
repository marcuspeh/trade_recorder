import { useEffect, useMemo, useState } from "react";
import type { FormEvent, ReactElement } from "react";
import { extractErrorMessage } from "../api/client";
import type {
  EntryStatus,
  ExitReason,
  Side,
  Trade,
  TradeListParams,
} from "../api/types";
import { useTrades } from "../hooks/queries";
import {
  EMPTY_VALUE,
  formatCurrency,
  formatDate,
  formatDurationSeconds,
  formatNY,
  formatNumber,
  formatQuantity,
  formatR,
  formatSignedCurrency,
  returnToneClass,
  toneForNumber,
} from "../lib/format";
import { cn } from "../lib/utils";
import { validateDateRange } from "../utils/validation";
import { EntryStatusBadge, SideBadge } from "./Badges";
import {
  EntryLevelsModal,
  entryTargetFromTrade,
  type EntryActionTarget,
} from "./EntryModals";
import { ErrorBanner } from "./ErrorBanner";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "./ResponsiveTable";
import {
  EXIT_REASON_LABELS,
  TradeDetailDrawer,
} from "./TradeDetailDrawer";
import { Button } from "./ui/Button";
import { Input, Select } from "./ui/Input";

interface TradeFilters {
  symbol: string;
  side: "" | Side;
  status: "" | EntryStatus;
  reason: "" | ExitReason;
  from: string;
  to: string;
}

const EMPTY_FILTERS: TradeFilters = {
  symbol: "",
  side: "",
  status: "",
  reason: "",
  from: "",
  to: "",
};

function normalizeFilters(filters: TradeFilters): TradeFilters {
  return {
    ...filters,
    symbol: filters.symbol.trim().toUpperCase(),
    from: filters.from.trim(),
    to: filters.to.trim(),
  };
}

function filtersToParams(filters: TradeFilters): TradeListParams {
  const params: TradeListParams = {};
  if (filters.symbol !== "") params.symbol = filters.symbol;
  if (filters.side !== "") params.side = filters.side;
  if (filters.status !== "") params.status = filters.status;
  if (filters.reason !== "") params.reason = filters.reason;
  if (filters.from !== "") params.from = filters.from;
  if (filters.to !== "") params.to = filters.to;
  return params;
}

function countActiveFilters(filters: TradeFilters): number {
  return [
    filters.symbol,
    filters.side,
    filters.status,
    filters.reason,
    filters.from,
    filters.to,
  ].filter((value) => value !== "").length;
}

function formatRatio(value: number | null): string {
  return formatNumber(value, {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  });
}

function LoadingPanel({ message }: { message: string }): ReactElement {
  return (
    <div
      role="status"
      className="rounded-lg border border-slate-200 bg-white px-4 py-8 text-center text-sm text-slate-500"
    >
      {message}
    </div>
  );
}

function TradeLevelCell({
  initial,
  current,
}: {
  initial: number | null;
  current: number | null;
}): ReactElement {
  if (current === null) {
    return (
      <div className="space-y-0.5">
        <div className="text-slate-500">{EMPTY_VALUE}</div>
        {initial !== null ? (
          <div className="text-xs text-slate-500">
            init {formatCurrency(initial)}
          </div>
        ) : null}
      </div>
    );
  }
  const showInitial = initial !== null && initial !== current;
  return (
    <div className="space-y-0.5">
      <div className="tabular-nums">{formatCurrency(current)}</div>
      {showInitial ? (
        <div className="text-xs text-slate-500">
          init {formatCurrency(initial)}
        </div>
      ) : null}
    </div>
  );
}

function exitReasonText(trade: Trade): string {
  const reasons: ExitReason[] = [];
  for (const exit of trade.exits ?? []) {
    if (!reasons.includes(exit.reason)) reasons.push(exit.reason);
  }
  return reasons.map((reason) => EXIT_REASON_LABELS[reason]).join(", ");
}

function buildTradeColumns(
  onView: (entryId: string) => void,
  onEditLevels: (trade: Trade) => void,
): ResponsiveTableColumn<Trade>[] {
  return [
    {
      key: "symbol",
      header: "Symbol",
      primary: true,
      render: (row) => (
        <div className="space-y-1">
          <div className="font-medium text-slate-900">{row.symbol}</div>
          <div className="flex flex-wrap items-center gap-1">
            <SideBadge side={row.side} />
            <EntryStatusBadge status={row.status} />
          </div>
        </div>
      ),
    },
    {
      key: "quantity",
      header: "Qty",
      align: "right",
      render: (row) => {
        const remaining = formatQuantity(row.remaining_quantity);
        const total = formatQuantity(row.quantity);
        const partial =
          row.status === "PARTIALLY_CLOSED" ||
          (row.status === "OPEN" && row.remaining_quantity !== row.quantity);
        return (
          <span className="tabular-nums">
            {partial ? `${remaining} / ${total}` : total}
          </span>
        );
      },
    },
    {
      key: "entry",
      header: "Entry",
      align: "right",
      render: (row) => (
        <div className="space-y-0.5">
          <div className="tabular-nums">{formatCurrency(row.entry_price)}</div>
          <div className="text-xs text-slate-500">
            {formatNY(row.entry_time)}
          </div>
        </div>
      ),
    },
    {
      key: "sl",
      header: "SL",
      mobileLabel: "Stop loss",
      align: "right",
      render: (row) => (
        <TradeLevelCell initial={row.initial_sl} current={row.current_sl} />
      ),
    },
    {
      key: "tp",
      header: "TP",
      mobileLabel: "Take profit",
      align: "right",
      render: (row) => (
        <TradeLevelCell initial={row.initial_tp} current={row.current_tp} />
      ),
    },
    {
      key: "realized_pnl",
      header: "Realized PnL",
      align: "right",
      render: (row) => (
        <span
          className={cn("tabular-nums", returnToneClass(row.realized_pnl))}
        >
          {formatSignedCurrency(row.realized_pnl)}
        </span>
      ),
    },
    {
      key: "realized_r",
      header: "Realized R",
      align: "right",
      render: (row) => (
        <span className={cn("tabular-nums", toneForNumber(row.realized_r))}>
          {formatR(row.realized_r)}
        </span>
      ),
    },
    {
      key: "planned_rr",
      header: "Planned R:R",
      align: "right",
      render: (row) => (
        <span className="tabular-nums">{formatRatio(row.planned_rr)}</span>
      ),
    },
    {
      key: "reason",
      header: "Exit reason",
      mobileLabel: "Exit reason(s)",
      render: (row) => {
        const text = exitReasonText(row);
        return text !== "" ? (
          <span>{text}</span>
        ) : (
          <span className="text-slate-500">{EMPTY_VALUE}</span>
        );
      },
    },
    {
      key: "closed",
      header: "Closed",
      mobileLabel: "Close / holding",
      render: (row) => {
        const closeText = row.close_time
          ? formatNY(row.close_time)
          : formatDate(row.close_date);
        const duration = formatDurationSeconds(row.holding_duration_seconds);
        return (
          <div className="space-y-0.5">
            <div className="tabular-nums">{closeText}</div>
            {duration !== EMPTY_VALUE ? (
              <div className="text-xs text-slate-500">held {duration}</div>
            ) : null}
          </div>
        );
      },
    },
    {
      key: "actions",
      header: "Details",
      mobileLabel: "Actions",
      align: "right",
      render: (row) => (
        <div className="flex flex-wrap justify-end gap-2">
          <Button
            size="sm"
            variant="secondary"
            aria-label={`Update SL/TP for ${row.symbol} trade ${row.entry_id}`}
            onClick={() => onEditLevels(row)}
          >
            SL/TP
          </Button>
          <Button
            size="sm"
            variant="secondary"
            aria-label={`View details for ${row.symbol} trade ${row.entry_id}`}
            onClick={() => onView(row.entry_id)}
          >
            View
          </Button>
        </div>
      ),
    },
  ];
}

export function TradesTab({ trackerId }: { trackerId: string }): ReactElement {
  const [draft, setDraft] = useState<TradeFilters>({ ...EMPTY_FILTERS });
  const [applied, setApplied] = useState<TradeFilters>({ ...EMPTY_FILTERS });
  const [selectedEntryId, setSelectedEntryId] = useState<string | null>(null);
  const [levelsTarget, setLevelsTarget] = useState<EntryActionTarget | null>(
    null,
  );

  const appliedParams = useMemo(() => filtersToParams(applied), [applied]);
  const activeFilterCount = countActiveFilters(applied);
  const tradesQuery = useTrades(trackerId, appliedParams);
  const trades = tradesQuery.data?.trades ?? [];
  const selectedTrade =
    selectedEntryId === null
      ? null
      : (trades.find((trade) => trade.entry_id === selectedEntryId) ?? null);
  const dateErrors = useMemo(
    () => validateDateRange(draft.from, draft.to),
    [draft.from, draft.to],
  );
  const hasDateErrors = Object.keys(dateErrors).length > 0;
  const columns = useMemo(
    () =>
      buildTradeColumns(
        (entryId) => setSelectedEntryId(entryId),
        (trade) => setLevelsTarget(entryTargetFromTrade(trade)),
      ),
    [],
  );

  useEffect(() => {
    if (
      selectedEntryId !== null &&
      tradesQuery.data !== undefined &&
      !tradesQuery.data.trades.some(
        (trade) => trade.entry_id === selectedEntryId,
      )
    ) {
      setSelectedEntryId(null);
    }
  }, [selectedEntryId, tradesQuery.data]);

  function updateFilter<K extends keyof TradeFilters>(
    key: K,
    value: TradeFilters[K],
  ): void {
    setDraft((prev) => ({ ...prev, [key]: value }));
  }

  function handleApply(event: FormEvent<HTMLFormElement>): void {
    event.preventDefault();
    const normalized = normalizeFilters(draft);
    if (Object.keys(validateDateRange(normalized.from, normalized.to)).length > 0) {
      return;
    }
    setApplied(normalized);
  }

  function handleReset(): void {
    setDraft({ ...EMPTY_FILTERS });
    setApplied({ ...EMPTY_FILTERS });
  }

  let body: ReactElement;
  if (tradesQuery.isLoading && !tradesQuery.data) {
    body = <LoadingPanel message="Loading trades…" />;
  } else if (tradesQuery.isError && !tradesQuery.data) {
    body = (
      <ErrorBanner
        message={extractErrorMessage(tradesQuery.error)}
        onRetry={() => void tradesQuery.refetch()}
      />
    );
  } else {
    const emptyMessage =
      activeFilterCount > 0
        ? "No trades match the current filters."
        : "No trades yet.";
    body = (
      <>
        {tradesQuery.isError ? (
          <ErrorBanner
            message={extractErrorMessage(tradesQuery.error)}
            onRetry={() => void tradesQuery.refetch()}
          />
        ) : null}
        <ResponsiveTable
          columns={columns}
          rows={trades}
          rowKey={(row) => row.entry_id}
          caption="Trades"
          emptyMessage={emptyMessage}
        />
      </>
    );
  }

  return (
    <section aria-label="Trades" className="space-y-4">
      <div>
        <h2 className="text-lg font-semibold tracking-tight text-slate-900">
          Trades
        </h2>
        <p className="text-sm text-slate-600">
          Closed and open trades with planned and realized results.
        </p>
      </div>

      <form
        aria-label="Trade filters"
        onSubmit={handleApply}
        className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm"
      >
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <Input
            label="Symbol"
            value={draft.symbol}
            placeholder="e.g. AAPL"
            autoComplete="off"
            onChange={(event) => updateFilter("symbol", event.target.value)}
          />
          <Select
            label="Side"
            value={draft.side}
            onChange={(event) =>
              updateFilter("side", event.target.value as TradeFilters["side"])
            }
          >
            <option value="">All sides</option>
            <option value="LONG">Long</option>
            <option value="SHORT">Short</option>
          </Select>
          <Select
            label="Status"
            value={draft.status}
            onChange={(event) =>
              updateFilter(
                "status",
                event.target.value as TradeFilters["status"],
              )
            }
          >
            <option value="">All statuses</option>
            <option value="OPEN">Open</option>
            <option value="PARTIALLY_CLOSED">Partially closed</option>
            <option value="CLOSED">Closed</option>
          </Select>
          <Select
            label="Reason"
            value={draft.reason}
            onChange={(event) =>
              updateFilter(
                "reason",
                event.target.value as TradeFilters["reason"],
              )
            }
          >
            <option value="">All reasons</option>
            <option value="SL">SL</option>
            <option value="TP">TP</option>
            <option value="MANUAL">Manual</option>
            <option value="UNKNOWN">Unknown</option>
          </Select>
          <Input
            type="date"
            label="From date"
            value={draft.from}
            error={dateErrors.from}
            onChange={(event) => updateFilter("from", event.target.value)}
          />
          <Input
            type="date"
            label="To date"
            value={draft.to}
            error={dateErrors.to}
            onChange={(event) => updateFilter("to", event.target.value)}
          />
        </div>
        <div className="mt-3 flex flex-wrap items-center gap-2">
          <Button type="submit" size="sm" disabled={hasDateErrors}>
            Apply filters
          </Button>
          <Button
            type="button"
            size="sm"
            variant="secondary"
            onClick={handleReset}
          >
            Reset filters
          </Button>
          {activeFilterCount > 0 ? (
            <p className="text-xs text-slate-500">
              {activeFilterCount} active{" "}
              {activeFilterCount === 1 ? "filter" : "filters"}
            </p>
          ) : null}
        </div>
      </form>

      {body}

      <TradeDetailDrawer
        trade={selectedTrade}
        onClose={() => setSelectedEntryId(null)}
      />

      {levelsTarget ? (
        <EntryLevelsModal
          entry={levelsTarget}
          onClose={() => setLevelsTarget(null)}
        />
      ) : null}
    </section>
  );
}
