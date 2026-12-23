import { useState } from "react";
import type { ReactElement, ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { formatInTimeZone } from "date-fns-tz";
import { toast } from "sonner";
import { extractErrorMessage } from "../api/client";
import type {
  JsonValue,
  OpenPosition,
  PerformanceMetrics,
  TrackerDetail,
} from "../api/types";
import {
  EntryStatusBadge,
  ModeBadge,
  Pill,
  SideBadge,
} from "../components/Badges";
import { DrawdownChart } from "../components/charts/DrawdownChart";
import { EquityChart } from "../components/charts/EquityChart";
import { CashLedgerTab } from "../components/CashLedgerTab";
import {
  DeleteEntryModal,
  EntryCreateModal,
  EntryEditModal,
  EntryLevelsModal,
  entryTargetFromPosition,
  type EntryActionTarget,
} from "../components/EntryModals";
import { ExitCreateModal } from "../components/ExitModals";
import { MonthlyReturnsGrid } from "../components/charts/MonthlyReturnsGrid";
import { ErrorBanner } from "../components/ErrorBanner";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "../components/ResponsiveTable";
import { TradesTab } from "../components/TradesTab";
import { TrackerNotesTagsModal } from "../components/TrackerNotesTagsModal";
import { Button } from "../components/ui/Button";
import { Modal } from "../components/ui/Modal";
import { usePatchTracker } from "../hooks/mutations";
import { useEquity, usePositions, useStats, useTracker } from "../hooks/queries";
import {
  EMPTY_VALUE,
  NY_TIME_ZONE,
  formatCurrency,
  formatDate,
  formatNY,
  formatNumber,
  formatPercent,
  formatPercentPoints,
  formatQuantity,
  formatR,
  formatReturn,
  formatSignedCurrency,
  returnToneClass,
  toneForNumber,
} from "../lib/format";
import { cn } from "../lib/utils";
import { warningMessage } from "../utils/validation";

// Detail page route: /trackers/:id with URL-driven tabs (?tab=positions).
// The default "positions" tab carries the performance analytics (equity,
// drawdown, metrics tiles, monthly returns) plus the open positions table.
// Audit is a placeholder filled by M4-09.

type DetailTab = "positions" | "trades" | "ledger" | "audit";

const TABS: readonly { value: DetailTab; label: string }[] = [
  { value: "positions", label: "Positions" },
  { value: "trades", label: "Trades" },
  { value: "ledger", label: "Ledger" },
  { value: "audit", label: "Audit" },
];

const TAB_PLACEHOLDERS: Record<"audit", string> = {
  audit: "The audit tab will be added in M4-09.",
};

function parseTab(raw: string | null): DetailTab {
  if (raw === "trades" || raw === "ledger" || raw === "audit") return raw;
  return "positions";
}

const BACK_LINK_CLASS =
  "inline-flex min-h-10 items-center gap-1 self-start rounded-md text-sm font-medium text-slate-600 hover:text-slate-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-blue-500";

function BackLink(): ReactElement {
  return (
    <Link to="/" className={BACK_LINK_CLASS}>
      <span aria-hidden="true">←</span> Back to overview
    </Link>
  );
}

// --- shared small display helpers (local variants of OverviewPage's) ---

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

function MetricCard({
  label,
  value,
  toneClass,
  hint,
}: {
  label: string;
  value: string;
  toneClass?: string;
  hint?: string;
}): ReactElement {
  return (
    <div className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm">
      <dt className="text-xs font-medium uppercase tracking-wide text-slate-500">
        {label}
      </dt>
      <dd
        className={cn(
          "mt-1 text-lg font-semibold tabular-nums text-slate-900",
          toneClass,
        )}
      >
        {value}
      </dd>
      {hint ? <p className="mt-1 text-xs text-slate-500">{hint}</p> : null}
    </div>
  );
}

function displayDrawdown(value: number | null | undefined): number | null {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return null;
  }
  // Backend reports max_drawdown as a positive depth (0.25 = 25% fall).
  return value === 0 ? 0 : -Math.abs(value);
}

function nyDateOf(timestamp: string): string | null {
  const date = new Date(timestamp);
  if (Number.isNaN(date.getTime())) return null;
  return formatInTimeZone(date, NY_TIME_ZONE, "yyyy-MM-dd");
}

// Mirrors the backend stale rule (recompute pending or the stored series ends
// before the expected live session) while honouring expected_last_session's
// nullability (backtest/archived/market-data unavailable) and the backend's
// "live tracker not started yet" simplification. The backend still reports
// stale=true for a live tracker started after expected_last_session (it has
// no valuation yet), so the effective stale state below also honours
// tracker.stale from the wire.
function isBehindExpected(tracker: TrackerDetail): boolean {
  const expected = tracker.expected_last_session;
  if (!expected) return false;
  if (tracker.last_valued_date !== null) {
    return tracker.last_valued_date < expected;
  }
  const startedDate = nyDateOf(tracker.started_at);
  if (startedDate !== null && startedDate > expected) return false;
  return true;
}

interface StaleStatus {
  stale: boolean;
  behind: boolean;
  pending: boolean;
}

function staleStatus(tracker: TrackerDetail): StaleStatus {
  const behind = isBehindExpected(tracker);
  const pending = tracker.recompute_pending;
  return {
    stale: tracker.stale || behind || pending,
    behind,
    pending,
  };
}

function prettyMeta(meta: JsonValue): string {
  try {
    return JSON.stringify(meta, null, 2) ?? String(meta);
  } catch {
    return "Unable to render metadata.";
  }
}

// --- header ---

function MetaField({
  label,
  value,
}: {
  label: string;
  value: ReactNode;
}): ReactElement {
  return (
    <div className="min-w-0">
      <dt className="text-xs font-medium uppercase tracking-wide text-slate-500">
        {label}
      </dt>
      <dd className="mt-0.5 break-words text-slate-800">{value}</dd>
    </div>
  );
}

function StatusBadges({ tracker }: { tracker: TrackerDetail }): ReactElement {
  const { stale, behind } = staleStatus(tracker);
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      {tracker.archived ? <Pill tone="neutral">Archived</Pill> : null}
      {stale ? (
        <Pill
          tone="warning"
          title={
            behind
              ? `Last valued ${tracker.last_valued_date ?? "not yet"} vs expected ${tracker.expected_last_session}`
              : undefined
          }
        >
          Stale
        </Pill>
      ) : null}
      {tracker.recompute_pending ? (
        <Pill tone="warning">Recompute pending</Pill>
      ) : null}
      {!tracker.archived && !stale && !tracker.recompute_pending ? (
        <Pill tone="positive">Active</Pill>
      ) : null}
    </span>
  );
}

function StaleDataBanner({
  tracker,
}: {
  tracker: TrackerDetail;
}): ReactElement | null {
  const { stale, behind, pending } = staleStatus(tracker);
  if (!stale) return null;
  const parts: string[] = [];
  if (behind) {
    parts.push(
      `This tracker is behind the expected session: ${
        tracker.last_valued_date !== null
          ? `last valued ${formatDate(tracker.last_valued_date)}`
          : "not yet valued"
      }, expected ${formatDate(tracker.expected_last_session)}.`,
    );
  }
  if (pending) {
    parts.push(
      "A recompute is pending; valuations and analytics may be out of date.",
    );
  }
  if (parts.length === 0) {
    parts.push(
      "This tracker is marked stale; valuations and analytics may be out of date.",
    );
  }
  return (
    <div
      role="status"
      className="rounded-md border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900"
    >
      <p className="font-medium">Stale data</p>
      <p className="mt-0.5">{parts.join(" ")}</p>
    </div>
  );
}

function TrackerHeader({
  tracker,
}: {
  tracker: TrackerDetail;
}): ReactElement {
  const patchTracker = usePatchTracker();
  const [notesOpen, setNotesOpen] = useState(false);

  function toggleArchived(): void {
    patchTracker.mutate(
      { id: tracker.id, body: { archived: !tracker.archived } },
      {
        onSuccess: (updated) => {
          toast.success(
            updated.archived ? "Tracker archived" : "Tracker unarchived",
          );
        },
      },
    );
  }

  const tags = Array.isArray(tracker.tags) ? tracker.tags : [];
  const notes = tracker.notes?.trim() ?? "";

  return (
    <header className="space-y-4">
      <BackLink />
      <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0 space-y-1.5">
          <div className="flex flex-wrap items-center gap-2">
            <h1 className="min-w-0 break-words text-2xl font-semibold tracking-tight text-slate-900">
              {tracker.name}
            </h1>
            <ModeBadge mode={tracker.mode} />
            <StatusBadges tracker={tracker} />
          </div>
        </div>
        <div className="flex shrink-0 flex-col items-start gap-2 sm:items-end">
          <div className="flex flex-wrap gap-2 sm:justify-end">
            <Button
              variant="secondary"
              size="sm"
              onClick={() => setNotesOpen(true)}
            >
              Edit notes &amp; tags
            </Button>
            <Button
              variant="secondary"
              size="sm"
              loading={patchTracker.isPending}
              onClick={toggleArchived}
            >
              {tracker.archived ? "Unarchive" : "Archive"}
            </Button>
          </div>
          {patchTracker.isError ? (
            <div className="w-full sm:max-w-sm">
              <ErrorBanner
                message={extractErrorMessage(patchTracker.error)}
              />
            </div>
          ) : null}
        </div>
      </div>

      <dl className="grid grid-cols-1 gap-x-6 gap-y-3 rounded-lg border border-slate-200 bg-white p-4 text-sm shadow-sm sm:grid-cols-2 lg:grid-cols-3">
        <MetaField label="Key" value={tracker.key || EMPTY_VALUE} />
        <MetaField
          label="Strategy"
          value={tracker.strategy_name ?? EMPTY_VALUE}
        />
        <MetaField label="Run ID" value={tracker.run_id ?? EMPTY_VALUE} />
        <MetaField
          label="Broker account"
          value={tracker.broker_account ?? EMPTY_VALUE}
        />
        <MetaField
          label="Started"
          value={formatNY(tracker.started_at)}
        />
        {tracker.ended_at ? (
          <MetaField label="Ended" value={formatNY(tracker.ended_at)} />
        ) : null}
        <MetaField
          label="Base currency"
          value={tracker.base_currency || EMPTY_VALUE}
        />
      </dl>

      <div className="grid gap-4 lg:grid-cols-2">
        <section
          aria-label="Notes"
          className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm"
        >
          <h2 className="text-xs font-medium uppercase tracking-wide text-slate-500">
            Notes
          </h2>
          {notes !== "" ? (
            <p className="mt-1 whitespace-pre-wrap break-words text-sm text-slate-700">
              {tracker.notes}
            </p>
          ) : (
            <p className="mt-1 text-sm text-slate-500">No notes.</p>
          )}
        </section>
        <section
          aria-label="Tags"
          className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm"
        >
          <h2 className="text-xs font-medium uppercase tracking-wide text-slate-500">
            Tags
          </h2>
          {tags.length > 0 ? (
            <ul aria-label="Tag list" className="mt-2 flex flex-wrap gap-1.5">
              {tags.map((tag) => (
                <li
                  key={tag}
                  className="inline-flex items-center rounded-full bg-slate-100 px-2 py-0.5 text-xs font-medium text-slate-700"
                >
                  {tag}
                </li>
              ))}
            </ul>
          ) : (
            <p className="mt-1 text-sm text-slate-500">No tags.</p>
          )}
        </section>
      </div>

      <details className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm">
        <summary className="inline-flex min-h-10 cursor-pointer items-center text-sm font-medium text-slate-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-blue-500">
          Framework metadata
        </summary>
        {tracker.meta === null || tracker.meta === undefined ? (
          <p className="mt-2 text-sm text-slate-500">
            No framework metadata.
          </p>
        ) : (
          <pre className="mt-2 max-h-80 overflow-auto rounded-md bg-slate-50 p-3 text-xs text-slate-700">
            {prettyMeta(tracker.meta)}
          </pre>
        )}
      </details>

      {notesOpen ? (
        <TrackerNotesTagsModal
          tracker={tracker}
          onClose={() => setNotesOpen(false)}
        />
      ) : null}
    </header>
  );
}

// --- tabs ---

function TrackerTabs({
  tab,
  onSelect,
}: {
  tab: DetailTab;
  onSelect: (next: DetailTab) => void;
}): ReactElement {
  return (
    <div
      role="tablist"
      aria-label="Tracker sections"
      className="flex flex-wrap gap-2 border-b border-slate-200 pb-2"
    >
      {TABS.map((item) => (
        <Button
          key={item.value}
          id={`tracker-tab-${item.value}`}
          role="tab"
          size="sm"
          variant={tab === item.value ? "primary" : "secondary"}
          aria-selected={tab === item.value}
          aria-controls={`tracker-panel-${item.value}`}
          onClick={() => onSelect(item.value)}
        >
          {item.label}
        </Button>
      ))}
    </div>
  );
}

// --- performance analytics ---

function PerformanceTiles({
  performance,
}: {
  performance: PerformanceMetrics;
}): ReactElement {
  const maxDrawdown = displayDrawdown(performance.max_drawdown);
  const drawdownHint =
    performance.max_drawdown_peak_date && performance.max_drawdown_trough_date
      ? `Peak ${formatDate(performance.max_drawdown_peak_date)} → trough ${formatDate(performance.max_drawdown_trough_date)}`
      : undefined;
  const ratioFormat = {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  };
  return (
    <section aria-label="Performance metrics" className="space-y-3">
      <h2 className="text-lg font-semibold tracking-tight text-slate-900">
        Performance metrics
      </h2>
      <dl className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4">
        <MetricCard
          label="Ending value"
          value={formatCurrency(performance.ending_value)}
        />
        <MetricCard
          label="Starting value"
          value={formatCurrency(performance.starting_value)}
        />
        <MetricCard
          label="Net deposits"
          value={formatSignedCurrency(performance.net_deposits)}
        />
        <MetricCard
          label="Total return"
          value={formatReturn(performance.total_return)}
          toneClass={returnToneClass(performance.total_return)}
        />
        <MetricCard
          label="CAGR"
          value={formatReturn(performance.cagr)}
          toneClass={returnToneClass(performance.cagr)}
        />
        <MetricCard
          label="Volatility"
          value={formatPercent(performance.volatility, { signed: false })}
        />
        <MetricCard
          label="Sharpe"
          value={formatNumber(performance.sharpe, ratioFormat)}
          toneClass={toneForNumber(performance.sharpe)}
        />
        <MetricCard
          label="Sortino"
          value={formatNumber(performance.sortino, ratioFormat)}
          toneClass={toneForNumber(performance.sortino)}
        />
        <MetricCard
          label="Max drawdown"
          value={formatReturn(maxDrawdown)}
          toneClass={returnToneClass(maxDrawdown)}
          hint={drawdownHint}
        />
        <MetricCard
          label="Exposure"
          value={formatPercent(performance.exposure, { signed: false })}
        />
        <MetricCard
          label="Avg fraction invested"
          value={formatPercent(performance.avg_fraction_invested, {
            signed: false,
          })}
        />
        <MetricCard
          label="Trading days"
          value={formatNumber(performance.trading_days)}
        />
      </dl>
    </section>
  );
}

function PerformanceSection({
  trackerId,
}: {
  trackerId: string;
}): ReactElement {
  const statsQuery = useStats(trackerId);

  if (statsQuery.isLoading && !statsQuery.data) {
    return (
      <section aria-label="Performance metrics">
        <LoadingPanel message="Loading performance metrics…" />
      </section>
    );
  }
  if (statsQuery.isError && !statsQuery.data) {
    return (
      <section aria-label="Performance metrics">
        <ErrorBanner
          message={extractErrorMessage(statsQuery.error)}
          onRetry={() => void statsQuery.refetch()}
        />
      </section>
    );
  }
  if (!statsQuery.data) {
    return (
      <section aria-label="Performance metrics">
        <LoadingPanel message="Loading performance metrics…" />
      </section>
    );
  }

  const performance = statsQuery.data.performance;
  return (
    <div className="space-y-6">
      {statsQuery.isError ? (
        <ErrorBanner
          message={extractErrorMessage(statsQuery.error)}
          onRetry={() => void statsQuery.refetch()}
        />
      ) : null}
      <PerformanceTiles performance={performance} />
      <section aria-label="Monthly returns" className="space-y-3">
        <h2 className="text-lg font-semibold tracking-tight text-slate-900">
          Monthly returns
        </h2>
        <MonthlyReturnsGrid
          returns={performance.monthly_returns ?? []}
        />
      </section>
    </div>
  );
}

function EquitySection({ trackerId }: { trackerId: string }): ReactElement {
  const equityQuery = useEquity(trackerId);

  if (equityQuery.isLoading && !equityQuery.data) {
    return (
      <section aria-label="Equity">
        <LoadingPanel message="Loading equity…" />
      </section>
    );
  }
  if (equityQuery.isError && !equityQuery.data) {
    return (
      <section aria-label="Equity">
        <ErrorBanner
          message={extractErrorMessage(equityQuery.error)}
          onRetry={() => void equityQuery.refetch()}
        />
      </section>
    );
  }
  if (!equityQuery.data) {
    return (
      <section aria-label="Equity">
        <LoadingPanel message="Loading equity…" />
      </section>
    );
  }

  const rows = equityQuery.data.rows ?? [];
  return (
    <section aria-label="Equity" className="space-y-6">
      {equityQuery.isError ? (
        <ErrorBanner
          message={extractErrorMessage(equityQuery.error)}
          onRetry={() => void equityQuery.refetch()}
        />
      ) : null}
      <div className="space-y-3">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Equity curve
          </h2>
          <p className="text-sm text-slate-600">
            Cumulative time-weighted return with deposits and withdrawals
            marked.
          </p>
        </div>
        <EquityChart rows={rows} />
      </div>
      <div className="space-y-3">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Drawdown
          </h2>
          <p className="text-sm text-slate-600">
            Drawdown from peak equity over time.
          </p>
        </div>
        <DrawdownChart rows={rows} />
      </div>
    </section>
  );
}

// --- positions ---

function levelDistanceText(
  distance: number | null,
  distancePct: number | null,
): string | null {
  if (distance === null) return null;
  const price = formatCurrency(distance);
  return distancePct !== null
    ? `dist ${price} (${formatPercentPoints(distancePct)})`
    : `dist ${price}`;
}

function LevelCell({
  level,
  distance,
  distancePct,
}: {
  level: number | null;
  distance: number | null;
  distancePct: number | null;
}): ReactElement {
  const distanceText = levelDistanceText(distance, distancePct);
  return (
    <div className="space-y-0.5">
      <div className="tabular-nums">{formatCurrency(level)}</div>
      {distanceText ? (
        <div className="text-xs text-slate-500">{distanceText}</div>
      ) : null}
    </div>
  );
}

function MarkCell({ position }: { position: OpenPosition }): ReactElement {
  const hasMarkMeta =
    position.mark !== null ||
    position.mark_date !== null ||
    position.mark_as_of !== null;
  if (!hasMarkMeta) {
    return <span className="text-slate-500">{EMPTY_VALUE}</span>;
  }
  const asOf = position.mark_date
    ? formatDate(position.mark_date)
    : formatNY(position.mark_as_of);
  return (
    <div className="space-y-0.5">
      <div className="tabular-nums">{formatCurrency(position.mark)}</div>
      {asOf !== EMPTY_VALUE ? (
        <div
          className="text-xs text-slate-500"
          title={
            position.mark_as_of
              ? `Fetched ${formatNY(position.mark_as_of)}`
              : undefined
          }
        >
          as of {asOf}
        </div>
      ) : null}
    </div>
  );
}

function formatRatio(value: number | null): string {
  return formatNumber(value, {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  });
}

function buildPositionColumns(
  onManage: (position: OpenPosition) => void,
): ResponsiveTableColumn<OpenPosition>[] {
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
      mobileLabel: "Qty",
      align: "right",
      render: (row) => {
        const remaining = formatQuantity(row.remaining_quantity);
        const total = formatQuantity(row.quantity);
        const partial =
          row.status === "PARTIALLY_CLOSED" ||
          row.remaining_quantity !== row.quantity;
        return (
          <span className="tabular-nums">
            {partial ? `${remaining} / ${total}` : remaining}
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
      key: "mark",
      header: "Mark",
      align: "right",
      render: (row) => <MarkCell position={row} />,
    },
    {
      key: "sl",
      header: "SL",
      mobileLabel: "Stop loss",
      align: "right",
      render: (row) => (
        <LevelCell
          level={row.current_sl}
          distance={row.distance_to_sl}
          distancePct={row.distance_to_sl_pct}
        />
      ),
    },
    {
      key: "tp",
      header: "TP",
      mobileLabel: "Take profit",
      align: "right",
      render: (row) => (
        <LevelCell
          level={row.current_tp}
          distance={row.distance_to_tp}
          distancePct={row.distance_to_tp_pct}
        />
      ),
    },
    {
      key: "unrealized_pnl",
      header: "Unrealized PnL",
      align: "right",
      render: (row) => (
        <span
          className={cn(
            "tabular-nums",
            returnToneClass(row.unrealized_pnl),
          )}
        >
          {formatSignedCurrency(row.unrealized_pnl)}
        </span>
      ),
    },
    {
      key: "unrealized_r",
      header: "Unrealized R",
      align: "right",
      render: (row) => (
        <span className={cn("tabular-nums", toneForNumber(row.unrealized_r))}>
          {formatR(row.unrealized_r)}
        </span>
      ),
    },
    {
      key: "rr",
      header: "R:R",
      mobileLabel: "Planned / current R:R",
      align: "right",
      render: (row) => (
        <div className="space-y-0.5 text-xs">
          <div>
            planned{" "}
            <span className="font-medium tabular-nums">
              {formatRatio(row.planned_rr)}
            </span>
          </div>
          <div>
            current{" "}
            <span className="font-medium tabular-nums">
              {formatRatio(row.current_rr)}
            </span>
          </div>
        </div>
      ),
    },
    {
      key: "warnings",
      header: "Warnings",
      render: (row) => {
        const warnings = row.warnings ?? [];
        if (warnings.length === 0) {
          return <span className="text-slate-500">{EMPTY_VALUE}</span>;
        }
        return (
          <ul className="space-y-1">
            {warnings.map((code, index) => (
              <li
                key={`${code}-${index}`}
                className="rounded bg-amber-50 px-1.5 py-0.5 text-left text-xs text-amber-800"
              >
                {warningMessage(code)}
              </li>
            ))}
          </ul>
        );
      },
    },
    {
      key: "actions",
      header: "Actions",
      mobileLabel: "Actions",
      align: "right",
      render: (row) => (
        <Button
          size="sm"
          variant="secondary"
          aria-label={`Manage position ${row.symbol} ${row.entry_id}`}
          onClick={() => onManage(row)}
        >
          Manage
        </Button>
      ),
    },
  ];
}

function PositionManageModal({
  position,
  onAddExit,
  onEditLevels,
  onEditEntry,
  onDeleteEntry,
  onClose,
}: {
  position: OpenPosition;
  onAddExit: () => void;
  onEditLevels: () => void;
  onEditEntry: () => void;
  onDeleteEntry: () => void;
  onClose: () => void;
}): ReactElement {
  return (
    <Modal
      isOpen
      onClose={onClose}
      title={`Manage ${position.symbol} position`}
      description={`${position.side === "LONG" ? "Long" : "Short"} · ${formatQuantity(position.remaining_quantity)} of ${formatQuantity(position.quantity)} remaining · entry ${position.entry_id}`}
    >
      <div className="flex flex-col gap-2">
        <Button variant="secondary" className="w-full" onClick={onAddExit}>
          Add exit
        </Button>
        <Button variant="secondary" className="w-full" onClick={onEditLevels}>
          Update SL/TP
        </Button>
        <Button variant="secondary" className="w-full" onClick={onEditEntry}>
          Edit entry
        </Button>
        <Button variant="danger" className="w-full" onClick={onDeleteEntry}>
          Delete entry
        </Button>
      </div>
    </Modal>
  );
}

interface ExitTarget {
  entryId?: string;
}

function PositionsSection({
  trackerId,
}: {
  trackerId: string;
}): ReactElement {
  const positionsQuery = usePositions(trackerId);
  const [createEntryOpen, setCreateEntryOpen] = useState(false);
  const [exitTarget, setExitTarget] = useState<ExitTarget | null>(null);
  const [manageTarget, setManageTarget] = useState<OpenPosition | null>(null);
  const [levelsTarget, setLevelsTarget] = useState<EntryActionTarget | null>(
    null,
  );
  const [editTarget, setEditTarget] = useState<EntryActionTarget | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<EntryActionTarget | null>(
    null,
  );

  const positions = positionsQuery.data?.positions ?? [];

  let body: ReactNode;
  if (positionsQuery.isLoading && !positionsQuery.data) {
    body = <LoadingPanel message="Loading positions…" />;
  } else if (positionsQuery.isError && !positionsQuery.data) {
    body = (
      <ErrorBanner
        message={extractErrorMessage(positionsQuery.error)}
        onRetry={() => void positionsQuery.refetch()}
      />
    );
  } else {
    body = (
      <>
        {positionsQuery.isError ? (
          <ErrorBanner
            message={extractErrorMessage(positionsQuery.error)}
            onRetry={() => void positionsQuery.refetch()}
          />
        ) : null}
        <ResponsiveTable
          columns={buildPositionColumns(setManageTarget)}
          rows={positions}
          rowKey={(row) => row.entry_id}
          caption="Open positions"
          emptyMessage="No open positions."
        />
      </>
    );
  }

  return (
    <section aria-label="Open positions" className="space-y-3">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Open positions
          </h2>
          <p className="text-sm text-slate-600">
            Marked open lots with distances to current stop loss and take
            profit.
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button size="sm" onClick={() => setCreateEntryOpen(true)}>
            Add entry
          </Button>
          <Button
            size="sm"
            variant="secondary"
            disabled={positionsQuery.data === undefined}
            onClick={() => setExitTarget({})}
          >
            Add exit
          </Button>
        </div>
      </div>
      {body}

      {manageTarget ? (
        <PositionManageModal
          position={manageTarget}
          onClose={() => setManageTarget(null)}
          onAddExit={() => {
            setExitTarget({ entryId: manageTarget.entry_id });
            setManageTarget(null);
          }}
          onEditLevels={() => {
            setLevelsTarget(entryTargetFromPosition(manageTarget));
            setManageTarget(null);
          }}
          onEditEntry={() => {
            setEditTarget(entryTargetFromPosition(manageTarget));
            setManageTarget(null);
          }}
          onDeleteEntry={() => {
            setDeleteTarget(entryTargetFromPosition(manageTarget));
            setManageTarget(null);
          }}
        />
      ) : null}

      {createEntryOpen ? (
        <EntryCreateModal
          trackerId={trackerId}
          onClose={() => setCreateEntryOpen(false)}
        />
      ) : null}

      {exitTarget ? (
        <ExitCreateModal
          trackerId={trackerId}
          lots={positions}
          preselectedEntryId={exitTarget.entryId}
          onClose={() => setExitTarget(null)}
        />
      ) : null}

      {levelsTarget ? (
        <EntryLevelsModal
          entry={levelsTarget}
          onClose={() => setLevelsTarget(null)}
        />
      ) : null}

      {editTarget ? (
        <EntryEditModal
          entry={editTarget}
          onClose={() => setEditTarget(null)}
        />
      ) : null}

      {deleteTarget ? (
        <DeleteEntryModal
          entry={deleteTarget}
          onClose={() => setDeleteTarget(null)}
        />
      ) : null}
    </section>
  );
}

function PositionsTab({ trackerId }: { trackerId: string }): ReactElement {
  return (
    <div className="space-y-8">
      <PerformanceSection trackerId={trackerId} />
      <EquitySection trackerId={trackerId} />
      <PositionsSection trackerId={trackerId} />
    </div>
  );
}

function TabPlaceholder({
  tab,
}: {
  tab: "audit";
}): ReactElement {
  return (
    <div
      role="status"
      className="rounded-lg border border-dashed border-slate-200 bg-white px-4 py-8 text-center text-sm text-slate-500"
    >
      {TAB_PLACEHOLDERS[tab]}
    </div>
  );
}

function NotFoundPanel({ message }: { message: string }): ReactElement {
  return (
    <div className="space-y-2 rounded-lg border border-slate-200 bg-white px-4 py-8 text-center shadow-sm">
      <h1 className="text-xl font-semibold tracking-tight text-slate-900">
        Tracker not found
      </h1>
      <p className="text-sm text-slate-600">{message}</p>
    </div>
  );
}

export function TrackerDetailPage(): ReactElement {
  const { id = "" } = useParams<{ id: string }>();
  const [searchParams, setSearchParams] = useSearchParams();
  const tab = parseTab(searchParams.get("tab"));
  const trackerQuery = useTracker(id);

  function selectTab(next: DetailTab): void {
    const nextParams = new URLSearchParams(searchParams);
    nextParams.set("tab", next);
    setSearchParams(nextParams);
  }

  if (id.trim() === "") {
    return (
      <section className="space-y-4">
        <BackLink />
        <NotFoundPanel message="No tracker was specified." />
      </section>
    );
  }

  if (trackerQuery.isLoading) {
    return (
      <section className="space-y-4">
        <BackLink />
        <LoadingPanel message="Loading tracker…" />
      </section>
    );
  }

  if (trackerQuery.isError && !trackerQuery.data) {
    if (trackerQuery.error.status === 404) {
      return (
        <section className="space-y-4">
          <BackLink />
          <NotFoundPanel message={extractErrorMessage(trackerQuery.error)} />
        </section>
      );
    }
    return (
      <section className="space-y-4">
        <BackLink />
        <ErrorBanner
          message={extractErrorMessage(trackerQuery.error)}
          onRetry={() => void trackerQuery.refetch()}
        />
      </section>
    );
  }

  if (!trackerQuery.data) {
    return (
      <section className="space-y-4">
        <BackLink />
        <LoadingPanel message="Loading tracker…" />
      </section>
    );
  }

  const tracker = trackerQuery.data;

  return (
    <section className="space-y-6">
      {trackerQuery.isError ? (
        <ErrorBanner
          message={extractErrorMessage(trackerQuery.error)}
          onRetry={() => void trackerQuery.refetch()}
        />
      ) : null}
      <TrackerHeader tracker={tracker} />
      <StaleDataBanner tracker={tracker} />
      <div>
        <TrackerTabs tab={tab} onSelect={selectTab} />
        <div
          role="tabpanel"
          id={`tracker-panel-${tab}`}
          aria-labelledby={`tracker-tab-${tab}`}
          className="mt-4"
        >
          {tab === "positions" ? (
            <PositionsTab trackerId={tracker.id} />
          ) : tab === "trades" ? (
            <TradesTab trackerId={tracker.id} />
          ) : tab === "ledger" ? (
            <CashLedgerTab trackerId={tracker.id} />
          ) : (
            <TabPlaceholder tab={tab} />
          )}
        </div>
      </div>
    </section>
  );
}
