import type { ReactElement, ReactNode } from "react";
import {
  CartesianGrid,
  ComposedChart,
  Line,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
  type DotItemDotProps,
  type TooltipContentProps,
} from "recharts";
import type { EquityRow } from "../../api/types";
import {
  formatCurrency,
  formatDate,
  formatReturn,
  formatSignedCurrency,
} from "../../lib/format";
import { cn } from "../../lib/utils";

const TWR_COLOR = "#2563eb";
const DEPOSIT_COLOR = "#059669";
const WITHDRAWAL_COLOR = "#dc2626";

const CHART_MARGIN = { top: 12, right: 16, left: 8, bottom: 4 };

/** Draws an up/down triangle on points with a non-zero external_flow. */
function FlowMarkerDot({ cx, cy, payload }: DotItemDotProps): ReactNode {
  if (typeof cx !== "number" || typeof cy !== "number") return null;
  const row = payload as EquityRow | undefined;
  if (!row || row.external_flow === 0) return null;
  const isDeposit = row.external_flow > 0;
  const points = isDeposit
    ? `${cx},${cy - 6} ${cx - 5},${cy + 4} ${cx + 5},${cy + 4}`
    : `${cx},${cy + 6} ${cx - 5},${cy - 4} ${cx + 5},${cy - 4}`;
  return (
    <g
      data-testid="equity-flow-marker"
      data-flow={isDeposit ? "deposit" : "withdrawal"}
    >
      <polygon
        points={points}
        fill={isDeposit ? DEPOSIT_COLOR : WITHDRAWAL_COLOR}
        stroke="#ffffff"
        strokeWidth={1.5}
      />
      <title>
        {isDeposit ? "Deposit" : "Withdrawal"}:{" "}
        {formatCurrency(Math.abs(row.external_flow))}
      </title>
    </g>
  );
}

function EquityTooltip({
  active,
  payload,
}: TooltipContentProps): ReactElement | null {
  if (!active || !payload || payload.length === 0) return null;
  const row = payload[0]?.payload as EquityRow | undefined;
  if (!row) return null;
  const flow = row.external_flow;
  return (
    <div className="rounded-md border border-slate-200 bg-white px-3 py-2 text-xs shadow-lg">
      <p className="mb-1 font-semibold text-slate-900">
        {formatDate(row.trade_date)}
      </p>
      <p className="text-slate-600">
        Cumulative TWR:{" "}
        <span className="font-medium text-slate-900">
          {formatReturn(row.cumulative_twr)}
        </span>
      </p>
      <p className="text-slate-600">
        Equity:{" "}
        <span className="font-medium text-slate-900">
          {formatCurrency(row.equity)}
        </span>
      </p>
      {flow !== 0 ? (
        <p className="text-slate-600">
          {flow > 0 ? "Deposit" : "Withdrawal"}:{" "}
          <span className="font-medium text-slate-900">
            {formatSignedCurrency(flow)}
          </span>
        </p>
      ) : null}
    </div>
  );
}

export interface EquityChartProps {
  rows: EquityRow[];
  height?: number;
  /** Optional fixed chart width (mainly for tests); otherwise fills the container. */
  width?: number;
  className?: string;
  emptyMessage?: string;
}

/**
 * TWR-indexed equity curve: cumulative_twr line with deposit/withdrawal
 * markers derived from each row's external_flow (positive = deposit,
 * negative = withdrawal). Date ticks/tooltips show trade_date as-is (already NY).
 */
export function EquityChart({
  rows,
  height = 280,
  width,
  className,
  emptyMessage = "No equity data yet.",
}: EquityChartProps): ReactElement {
  if (rows.length === 0) {
    return (
      <div
        role="status"
        style={{ height }}
        className={cn(
          "flex items-center justify-center rounded-lg border border-dashed border-slate-200 bg-slate-50 px-4 text-center text-sm text-slate-500",
          className,
        )}
      >
        {emptyMessage}
      </div>
    );
  }

  const content = (
    <>
      <CartesianGrid strokeDasharray="3 3" stroke="#e2e8f0" vertical={false} />
      <XAxis
        dataKey="trade_date"
        tickFormatter={(value: string) => formatDate(value)}
        tick={{ fontSize: 11, fill: "#64748b" }}
        tickMargin={8}
        minTickGap={32}
      />
      <YAxis
        tickFormatter={(value: number) => formatReturn(value, { signed: false })}
        tick={{ fontSize: 11, fill: "#64748b" }}
        tickMargin={4}
        width={56}
      />
      <Tooltip content={EquityTooltip} />
      <Line
        type="monotone"
        dataKey="cumulative_twr"
        name="Cumulative TWR"
        stroke={TWR_COLOR}
        strokeWidth={2}
        dot={FlowMarkerDot}
        activeDot={{ r: 4 }}
        isAnimationActive={false}
      />
    </>
  );

  return (
    <figure className={cn("m-0 w-full", className)}>
      <figcaption className="sr-only">
        Equity curve showing cumulative time-weighted return with deposit and
        withdrawal markers.
      </figcaption>
      <div className="w-full" style={{ height }}>
        {width !== undefined ? (
          <ComposedChart
            width={width}
            height={height}
            data={rows}
            margin={CHART_MARGIN}
          >
            {content}
          </ComposedChart>
        ) : (
          <ResponsiveContainer
            width="100%"
            height="100%"
            initialDimension={{ width: 640, height }}
          >
            <ComposedChart data={rows} margin={CHART_MARGIN}>
              {content}
            </ComposedChart>
          </ResponsiveContainer>
        )}
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-slate-600">
        <span className="inline-flex items-center gap-1.5">
          <span
            className="inline-block h-0.5 w-4 rounded bg-blue-600"
            aria-hidden="true"
          />
          Cumulative TWR
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span
            className="inline-block h-0 w-0 border-x-[4px] border-b-[7px] border-x-transparent border-b-emerald-600"
            aria-hidden="true"
          />
          Deposit
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span
            className="inline-block h-0 w-0 border-x-[4px] border-t-[7px] border-x-transparent border-t-red-600"
            aria-hidden="true"
          />
          Withdrawal
        </span>
      </div>
    </figure>
  );
}
