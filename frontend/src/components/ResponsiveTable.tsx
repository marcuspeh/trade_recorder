import type { ReactElement, ReactNode } from "react";
import { cn } from "../lib/utils";

export type ResponsiveTableAlign = "left" | "center" | "right";

export interface ResponsiveTableColumn<T> {
  key: string;
  header: ReactNode;
  render: (row: T) => ReactNode;
  className?: string;
  /** Column rendered as the card heading on mobile. Defaults to the first column. */
  primary?: boolean;
  /** Label shown above the value in mobile cards; defaults to a string header or key. */
  mobileLabel?: string;
  /** Omit this column from the stacked mobile card view. */
  hideOnMobile?: boolean;
  align?: ResponsiveTableAlign;
}

export interface ResponsiveTableProps<T> {
  columns: ResponsiveTableColumn<T>[];
  rows: T[];
  rowKey: (row: T) => string;
  emptyMessage?: string;
  loading?: boolean;
  caption?: string;
  className?: string;
}

const alignClasses: Record<ResponsiveTableAlign, string> = {
  left: "text-left",
  center: "text-center",
  right: "text-right",
};

function mobileLabelFor<T>(column: ResponsiveTableColumn<T>): string {
  if (column.mobileLabel) return column.mobileLabel;
  return typeof column.header === "string" ? column.header : column.key;
}

/**
 * Data table that renders a real <table> at >=640px (Tailwind `sm`) and
 * stacked cards under 640px. Interactive elements inside cells/actions should
 * use min-h-10 (Button/links already do) for >=40px touch targets.
 */
export function ResponsiveTable<T>({
  columns,
  rows,
  rowKey,
  emptyMessage = "No data.",
  loading = false,
  caption,
  className,
}: ResponsiveTableProps<T>): ReactElement {
  if (loading) {
    return (
      <div
        role="status"
        className={cn(
          "rounded-lg border border-slate-200 bg-white px-4 py-8 text-center text-sm text-slate-500",
          className,
        )}
      >
        Loading…
      </div>
    );
  }
  if (rows.length === 0) {
    return (
      <div
        role="status"
        className={cn(
          "rounded-lg border border-dashed border-slate-200 bg-white px-4 py-8 text-center text-sm text-slate-500",
          className,
        )}
      >
        {emptyMessage}
      </div>
    );
  }

  const primaryColumn =
    columns.find((column) => column.primary && !column.hideOnMobile) ??
    columns.find((column) => !column.hideOnMobile) ??
    columns[0];
  const mobileColumns = columns.filter(
    (column) => !column.hideOnMobile && column !== primaryColumn,
  );

  return (
    <div className={className}>
      {/* Desktop / tablet table at >=640px. */}
      <div className="hidden overflow-x-auto rounded-lg border border-slate-200 bg-white shadow-sm sm:block">
        <table className="w-full border-collapse text-left text-sm">
          {caption ? <caption className="sr-only">{caption}</caption> : null}
          <thead>
            <tr className="border-b border-slate-200 bg-slate-50 text-xs uppercase tracking-wide text-slate-500">
              {columns.map((column) => (
                <th
                  key={column.key}
                  scope="col"
                  className={cn(
                    "whitespace-nowrap px-4 py-3 font-medium",
                    alignClasses[column.align ?? "left"],
                    column.className,
                  )}
                >
                  {column.header}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr
                key={rowKey(row)}
                className="border-b border-slate-100 last:border-b-0 hover:bg-slate-50/60"
              >
                {columns.map((column) => (
                  <td
                    key={column.key}
                    className={cn(
                      "px-4 py-3 align-middle text-slate-700",
                      alignClasses[column.align ?? "left"],
                      column.className,
                    )}
                  >
                    {column.render(row)}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      {/* Stacked cards under 640px. */}
      <ul className="space-y-3 sm:hidden">
        {rows.map((row) => (
          <li
            key={rowKey(row)}
            className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm"
          >
            {primaryColumn ? (
              <div
                className={cn(
                  "mb-2 text-sm font-semibold text-slate-900",
                  primaryColumn.className,
                )}
              >
                {primaryColumn.render(row)}
              </div>
            ) : null}
            {mobileColumns.length > 0 ? (
              <dl className="space-y-2">
                {mobileColumns.map((column) => (
                  <div
                    key={column.key}
                    className="flex items-start justify-between gap-3 text-sm"
                  >
                    <dt className="shrink-0 text-xs font-medium uppercase tracking-wide text-slate-500">
                      {mobileLabelFor(column)}
                    </dt>
                    <dd className={cn("min-w-0 text-right text-slate-700", column.className)}>
                      {column.render(row)}
                    </dd>
                  </div>
                ))}
              </dl>
            ) : null}
          </li>
        ))}
      </ul>
    </div>
  );
}
