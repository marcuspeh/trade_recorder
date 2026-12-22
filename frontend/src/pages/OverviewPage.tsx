import { useState, type ReactElement, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { extractErrorMessage } from "../api/client";
import type {
  Mode,
  OverviewTrackerStatus,
  TrackerSummary,
} from "../api/types";
import { EquityChart } from "../components/charts/EquityChart";
import { ErrorBanner } from "../components/ErrorBanner";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "../components/ResponsiveTable";
import { Button } from "../components/ui/Button";
import { useOverview, useTrackers } from "../hooks/queries";
import {
  formatCurrency,
  formatDate,
  formatNY,
  formatNumber,
  formatPercent,
  formatReturn,
  formatSignedCurrency,
  returnToneClass,
} from "../lib/format";
import { cn } from "../lib/utils";

// Backend capabilities (backend/app/api/routes.go):
//   - GET /overview?mode=live|backtest returns aggregate analytics for the
//     mode's non-archived trackers (archived trackers are always excluded).
//   - GET /trackers?mode=&archived= lists tracker summaries; archived=true
//     fetches archived trackers, which have no overview aggregate.
// The filter is therefore three-way: Live/Backtest drive useOverview's mode,
// while Archived swaps to the archived tracker list.

type OverviewFilter = Mode | "archived";

const FILTERS: readonly { value: OverviewFilter; label: string }[] = [
  { value: "live", label: "Live" },
  { value: "backtest", label: "Backtest" },
  { value: "archived", label: "Archived" },
];

interface TrackerRow extends TrackerSummary {
  status?: OverviewTrackerStatus;
}

function isStale(row: TrackerRow): boolean {
  return row.status === "stale" || row.stale || row.recompute_pending;
}

function displayDrawdown(
  value: number | null | undefined,
): number | null {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return null;
  }
  // Backend reports max_drawdown as a positive depth (0.25 = 25% fall).
  return value === 0 ? 0 : -Math.abs(value);
}

function profitFactorTone(value: number | null): string {
  if (value === null) return "";
  if (value > 1) return "text-emerald-600";
  if (value < 1) return "text-red-600";
  return "text-slate-600";
}

type PillTone = "info" | "positive" | "warning" | "neutral";

function Pill({
  tone,
  title,
  children,
}: {
  tone: PillTone;
  title?: string;
  children: ReactNode;
}): ReactElement {
  const toneClasses: Record<PillTone, string> = {
    info: "bg-blue-50 text-blue-700",
    positive: "bg-emerald-50 text-emerald-700",
    warning: "bg-amber-100 text-amber-800",
    neutral: "bg-slate-100 text-slate-700",
  };
  return (
    <span
      title={title}
      className={cn(
        "inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium",
        toneClasses[tone],
      )}
    >
      {children}
    </span>
  );
}

function ModeBadge({ mode }: { mode: Mode }): ReactElement {
  return (
    <Pill tone={mode === "live" ? "info" : "neutral"}>
      {mode === "live" ? "Live" : "Backtest"}
    </Pill>
  );
}

function StatusBadges({ row }: { row: TrackerRow }): ReactElement {
  const stale = isStale(row);
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      {row.archived ? <Pill tone="neutral">Archived</Pill> : null}
      {stale ? (
        <Pill
          tone="warning"
          title={row.recompute_pending ? "Recompute pending" : undefined}
        >
          Stale
        </Pill>
      ) : null}
      {!row.archived && !stale ? <Pill tone="positive">Active</Pill> : null}
    </span>
  );
}

function LastUpdate({ row }: { row: TrackerRow }): ReactElement {
  const updated = formatNY(row.updated_at);
  if (row.last_valued_date) {
    return (
      <span title={`Last updated ${updated}`}>
        {formatDate(row.last_valued_date)}
      </span>
    );
  }
  return <span title="No valuation date yet">{updated}</span>;
}

const TRACKER_COLUMNS: ResponsiveTableColumn<TrackerRow>[] = [
  {
    key: "name",
    header: "Name",
    primary: true,
    render: (row) => (
      <Link
        to={`/trackers/${row.id}`}
        className="inline-flex min-h-10 items-center font-medium text-blue-700 hover:text-blue-800 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-blue-500"
      >
        {row.name}
      </Link>
    ),
  },
  {
    key: "mode",
    header: "Mode",
    render: (row) => <ModeBadge mode={row.mode} />,
  },
  {
    key: "status",
    header: "Status",
    render: (row) => <StatusBadges row={row} />,
  },
  {
    key: "equity",
    header: "Equity",
    align: "right",
    render: (row) => formatCurrency(row.equity),
  },
  {
    key: "twr",
    header: "TWR",
    align: "right",
    render: (row) => (
      <span className={cn("tabular-nums", returnToneClass(row.twr))}>
        {formatReturn(row.twr)}
      </span>
    ),
  },
  {
    key: "open_lots",
    header: "Open lots",
    align: "right",
    render: (row) => (
      <span className="tabular-nums">{formatNumber(row.open_lots)}</span>
    ),
  },
  {
    key: "realized_pnl",
    header: "Realized PnL",
    align: "right",
    render: (row) => (
      <span className={cn("tabular-nums", returnToneClass(row.realized_pnl))}>
        {formatSignedCurrency(row.realized_pnl)}
      </span>
    ),
  },
  {
    key: "win_rate",
    header: "Win rate",
    align: "right",
    render: (row) => (
      <span className="tabular-nums">
        {formatPercent(row.win_rate, { signed: false })}
      </span>
    ),
  },
  {
    key: "last_update",
    header: "Last update",
    render: (row) => <LastUpdate row={row} />,
  },
];

function TrackerTable({
  rows,
  caption,
  emptyMessage,
}: {
  rows: TrackerRow[];
  caption: string;
  emptyMessage: string;
}): ReactElement {
  return (
    <ResponsiveTable
      columns={TRACKER_COLUMNS}
      rows={rows}
      rowKey={(row) => row.id}
      caption={caption}
      emptyMessage={emptyMessage}
    />
  );
}

function StaleNotice({
  trackers,
}: {
  trackers: TrackerRow[];
}): ReactElement | null {
  const stale = trackers.filter(isStale);
  if (stale.length === 0) return null;
  const names = stale.map((tracker) => tracker.name).join(", ");
  const hasPending = stale.some((tracker) => tracker.recompute_pending);
  return (
    <div
      role="status"
      className="rounded-md border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900"
    >
      <p className="font-medium">Stale data</p>
      <p className="mt-0.5">
        {names} {stale.length === 1 ? "is" : "are"} behind the expected
        session{hasPending ? " or waiting for a recompute" : ""}.
      </p>
    </div>
  );
}

function MetricCard({
  label,
  value,
  toneClass,
}: {
  label: string;
  value: string;
  toneClass?: string;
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
    </div>
  );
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

function OverviewDashboard({ mode }: { mode: Mode }): ReactElement {
  const overview = useOverview({ mode });

  if (overview.isLoading) {
    return <LoadingPanel message="Loading overview…" />;
  }
  if (overview.isError && !overview.data) {
    return (
      <ErrorBanner
        message={extractErrorMessage(overview.error)}
        onRetry={() => void overview.refetch()}
      />
    );
  }
  if (!overview.data) {
    return <LoadingPanel message="Loading overview…" />;
  }

  const data = overview.data;
  const { performance, trade_stats: tradeStats } = data;
  const lastRow =
    data.equity_series.length > 0
      ? data.equity_series[data.equity_series.length - 1]
      : undefined;
  const endingEquity = performance.ending_value ?? lastRow?.equity ?? null;
  const totalReturn = performance.total_return ?? lastRow?.cumulative_twr ?? null;
  const maxDrawdown = displayDrawdown(performance.max_drawdown);
  const equityLabel = mode === "live" ? "Live equity" : "Backtest equity";

  return (
    <div className="space-y-6">
      {overview.isError ? (
        <ErrorBanner
          message={extractErrorMessage(overview.error)}
          onRetry={() => void overview.refetch()}
        />
      ) : null}
      <StaleNotice trackers={data.trackers} />

      <section aria-label="Aggregate metrics">
        <dl className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4">
          <MetricCard label={equityLabel} value={formatCurrency(endingEquity)} />
          <MetricCard
            label="TWR"
            value={formatReturn(totalReturn)}
            toneClass={returnToneClass(totalReturn)}
          />
          <MetricCard
            label="Net PnL"
            value={formatSignedCurrency(tradeStats.net_realized_pnl)}
            toneClass={returnToneClass(tradeStats.net_realized_pnl)}
          />
          <MetricCard
            label="Open positions"
            value={formatNumber(data.open_lots)}
          />
          <MetricCard
            label="Win rate"
            value={formatPercent(tradeStats.win_rate, { signed: false })}
          />
          <MetricCard
            label="Profit factor"
            value={formatNumber(tradeStats.profit_factor, {
              minimumFractionDigits: 2,
              maximumFractionDigits: 2,
            })}
            toneClass={profitFactorTone(tradeStats.profit_factor)}
          />
          <MetricCard
            label="Max drawdown"
            value={formatReturn(maxDrawdown)}
            toneClass={returnToneClass(maxDrawdown)}
          />
        </dl>
      </section>

      <section className="space-y-3">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Aggregate equity curve
          </h2>
          <p className="text-sm text-slate-600">
            Cumulative TWR with deposits and withdrawals marked.
          </p>
        </div>
        <EquityChart rows={data.equity_series} />
      </section>

      <section className="space-y-3">
        <div className="flex items-baseline justify-between gap-3">
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Trackers
          </h2>
          <span className="text-xs text-slate-500">
            {data.trackers.length}{" "}
            {data.trackers.length === 1 ? "tracker" : "trackers"}
          </span>
        </div>
        <TrackerTable
          rows={data.trackers}
          caption={mode === "live" ? "Live trackers" : "Backtest trackers"}
          emptyMessage={
            mode === "live"
              ? "No live trackers yet."
              : "No backtest trackers yet."
          }
        />
      </section>
    </div>
  );
}

function ArchivedTrackers(): ReactElement {
  const trackersQuery = useTrackers({ archived: true });

  if (trackersQuery.isLoading) {
    return <LoadingPanel message="Loading archived trackers…" />;
  }
  if (trackersQuery.isError && !trackersQuery.data) {
    return (
      <ErrorBanner
        message={extractErrorMessage(trackersQuery.error)}
        onRetry={() => void trackersQuery.refetch()}
      />
    );
  }
  if (!trackersQuery.data) {
    return <LoadingPanel message="Loading archived trackers…" />;
  }

  const rows = trackersQuery.data.trackers;
  return (
    <div className="space-y-6">
      {trackersQuery.isError ? (
        <ErrorBanner
          message={extractErrorMessage(trackersQuery.error)}
          onRetry={() => void trackersQuery.refetch()}
        />
      ) : null}
      <StaleNotice trackers={rows} />
      <section className="space-y-3">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Archived trackers
          </h2>
          <p className="text-sm text-slate-600">
            Archived trackers are excluded from the aggregate metrics and equity
            curve.
          </p>
        </div>
        <TrackerTable
          rows={rows}
          caption="Archived trackers"
          emptyMessage="No archived trackers."
        />
      </section>
    </div>
  );
}

export function OverviewPage(): ReactElement {
  const [filter, setFilter] = useState<OverviewFilter>("live");

  return (
    <section className="space-y-6">
      <header className="space-y-1">
        <h1 className="text-2xl font-semibold tracking-tight">Overview</h1>
        <p className="text-sm text-slate-600">
          {filter === "archived"
            ? "Archived trackers and their latest summaries."
            : filter === "live"
              ? "Aggregate live performance across non-archived trackers."
              : "Aggregate backtest performance across non-archived trackers."}
        </p>
      </header>

      <div
        role="group"
        aria-label="Tracker filter"
        className="flex flex-wrap gap-2"
      >
        {FILTERS.map(({ value, label }) => (
          <Button
            key={value}
            size="sm"
            variant={filter === value ? "primary" : "secondary"}
            aria-pressed={filter === value}
            onClick={() => setFilter(value)}
          >
            {label}
          </Button>
        ))}
      </div>

      {filter === "archived" ? (
        <ArchivedTrackers />
      ) : (
        <OverviewDashboard mode={filter} />
      )}
    </section>
  );
}
