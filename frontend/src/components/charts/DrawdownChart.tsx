import type { ReactElement } from "react";
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
  type TooltipContentProps,
} from "recharts";
import type { EquityRow } from "../../api/types";
import { formatCurrency, formatDate, formatReturn } from "../../lib/format";
import { cn } from "../../lib/utils";

const CHART_MARGIN = { top: 12, right: 16, left: 8, bottom: 4 };

function DrawdownTooltip({
  active,
  payload,
}: TooltipContentProps): ReactElement | null {
  if (!active || !payload || payload.length === 0) return null;
  const row = payload[0]?.payload as EquityRow | undefined;
  if (!row) return null;
  return (
    <div className="rounded-md border border-slate-200 bg-white px-3 py-2 text-xs shadow-lg">
      <p className="mb-1 font-semibold text-slate-900">
        {formatDate(row.trade_date)}
      </p>
      <p className="text-slate-600">
        Drawdown:{" "}
        <span className="font-medium text-red-700">
          {formatReturn(row.drawdown)}
        </span>
      </p>
      <p className="text-slate-600">
        Equity:{" "}
        <span className="font-medium text-slate-900">
          {formatCurrency(row.equity)}
        </span>
      </p>
    </div>
  );
}

export interface DrawdownChartProps {
  rows: EquityRow[];
  height?: number;
  /** Optional fixed chart width (mainly for tests); otherwise fills the container. */
  width?: number;
  className?: string;
  emptyMessage?: string;
}

/** Drawdown area chart (drawdown <= 0) from the equity series. */
export function DrawdownChart({
  rows,
  height = 200,
  width,
  className,
  emptyMessage = "No drawdown data yet.",
}: DrawdownChartProps): ReactElement {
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

  const minDrawdown = Math.min(0, ...rows.map((row) => row.drawdown));
  const yDomain: [number, number] = [minDrawdown < 0 ? minDrawdown : -0.01, 0];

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
        domain={yDomain}
        tickFormatter={(value: number) => formatReturn(value)}
        tick={{ fontSize: 11, fill: "#64748b" }}
        tickMargin={4}
        width={56}
      />
      <Tooltip content={DrawdownTooltip} />
      <Area
        type="monotone"
        dataKey="drawdown"
        name="Drawdown"
        stroke="#dc2626"
        strokeWidth={2}
        fill="#fca5a5"
        fillOpacity={0.4}
        baseValue={0}
        dot={false}
        activeDot={{ r: 4 }}
        isAnimationActive={false}
      />
    </>
  );

  return (
    <figure className={cn("m-0 w-full", className)}>
      <figcaption className="sr-only">
        Drawdown from peak equity over time.
      </figcaption>
      <div className="w-full" style={{ height }}>
        {width !== undefined ? (
          <AreaChart
            width={width}
            height={height}
            data={rows}
            margin={CHART_MARGIN}
          >
            {content}
          </AreaChart>
        ) : (
          <ResponsiveContainer
            width="100%"
            height="100%"
            initialDimension={{ width: 640, height }}
          >
            <AreaChart data={rows} margin={CHART_MARGIN}>
              {content}
            </AreaChart>
          </ResponsiveContainer>
        )}
      </div>
    </figure>
  );
}
