import type { ReactElement } from "react";
import type { MonthlyReturn } from "../../api/types";
import { formatMonth, formatReturn, toneForNumber } from "../../lib/format";
import { cn } from "../../lib/utils";

export interface MonthlyReturnsGridProps {
  returns: MonthlyReturn[];
  className?: string;
  emptyMessage?: string;
}

/** Monthly TWR returns as a responsive grid of month + signed percent. */
export function MonthlyReturnsGrid({
  returns,
  className,
  emptyMessage = "No monthly returns yet.",
}: MonthlyReturnsGridProps): ReactElement {
  if (returns.length === 0) {
    return (
      <div
        role="status"
        className={cn(
          "rounded-lg border border-dashed border-slate-200 bg-white px-4 py-6 text-center text-sm text-slate-500",
          className,
        )}
      >
        {emptyMessage}
      </div>
    );
  }
  return (
    <ul
      aria-label="Monthly returns"
      className={cn(
        "grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-4",
        className,
      )}
    >
      {returns.map((item) => (
        <li
          key={item.month}
          className="flex items-center justify-between gap-2 rounded-lg border border-slate-200 bg-white px-3 py-2"
        >
          <span className="text-xs font-medium text-slate-600">
            {formatMonth(item.month)}
          </span>
          <span
            className={cn(
              "font-mono text-sm font-semibold tabular-nums",
              toneForNumber(item.return),
            )}
          >
            {formatReturn(item.return)}
          </span>
        </li>
      ))}
    </ul>
  );
}
