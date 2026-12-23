import { useEffect, useState } from "react";
import type { ReactElement, ReactNode } from "react";
import type {
  Exit,
  ExitReason,
  SLTPHistorySource,
  Source,
  Trade,
} from "../api/types";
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
import { entryLevelWarnings, warningMessage } from "../utils/validation";
import { EntryStatusBadge, SideBadge } from "./Badges";
import {
  DeleteEntryModal,
  EntryEditModal,
  EntryLevelsModal,
  entryTargetFromTrade,
  type EntryActionTarget,
} from "./EntryModals";
import {
  DeleteExitModal,
  ExitEditModal,
  ExitReasonModal,
} from "./ExitModals";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "./ResponsiveTable";
import { Button } from "./ui/Button";
import { Drawer } from "./ui/Drawer";

export const EXIT_REASON_LABELS: Record<ExitReason, string> = {
  SL: "SL",
  TP: "TP",
  MANUAL: "Manual",
  UNKNOWN: "Unknown",
};

const SOURCE_LABELS: Record<Source, string> = {
  live: "Live",
  backtest: "Backtest",
  manual: "Manual",
};

const HISTORY_SOURCE_LABELS: Record<SLTPHistorySource, string> = {
  framework: "Framework",
  user: "User",
};

function formatRatio(value: number | null): string {
  return formatNumber(value, {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  });
}

function DetailField({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}): ReactElement {
  return (
    <div className="min-w-0">
      <dt className="text-xs font-medium uppercase tracking-wide text-slate-500">
        {label}
      </dt>
      <dd className="mt-0.5 break-words text-sm text-slate-800">{children}</dd>
    </div>
  );
}

interface ExitRowActions {
  onCorrectReason: (exit: Exit) => void;
  onEdit: (exit: Exit) => void;
  onDelete: (exit: Exit) => void;
}

function buildExitColumns(
  actions: ExitRowActions,
): ResponsiveTableColumn<Exit>[] {
  return [
    {
      key: "exit",
      header: "Exit",
      primary: true,
      render: (row) => (
        <div className="space-y-0.5">
          <div className="font-medium tabular-nums text-slate-900">
            {formatCurrency(row.price)}
          </div>
          <div className="text-xs text-slate-500">
            {formatNY(row.exit_time)}
          </div>
        </div>
      ),
    },
    {
      key: "quantity",
      header: "Qty",
      align: "right",
      render: (row) => (
        <span className="tabular-nums">{formatQuantity(row.quantity)}</span>
      ),
    },
    {
      key: "commission",
      header: "Commission",
      align: "right",
      render: (row) => (
        <span className="tabular-nums">{formatCurrency(row.commission)}</span>
      ),
    },
    {
      key: "reason",
      header: "Reason",
      render: (row) => EXIT_REASON_LABELS[row.reason],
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
      key: "notes",
      header: "Notes",
      render: (row) =>
        row.notes?.trim() ? (
          <span className="break-words">{row.notes}</span>
        ) : (
          <span className="text-slate-500">{EMPTY_VALUE}</span>
        ),
    },
    {
      key: "actions",
      header: "Actions",
      mobileLabel: "Actions",
      align: "right",
      render: (row) => (
        <div className="flex flex-wrap justify-end gap-2">
          <Button
            size="sm"
            variant="secondary"
            aria-label={`Correct reason for exit ${row.id}`}
            onClick={() => actions.onCorrectReason(row)}
          >
            Correct reason
          </Button>
          <Button
            size="sm"
            variant="secondary"
            aria-label={`Edit exit ${row.id}`}
            onClick={() => actions.onEdit(row)}
          >
            Edit exit
          </Button>
          <Button
            size="sm"
            variant="danger"
            aria-label={`Delete exit ${row.id}`}
            onClick={() => actions.onDelete(row)}
          >
            Delete exit
          </Button>
        </div>
      ),
    },
  ];
}

interface TradeDetailActions {
  onEditLevels: () => void;
  onEditEntry: () => void;
  onDeleteEntry: () => void;
  onCorrectExitReason: (exit: Exit) => void;
  onEditExit: (exit: Exit) => void;
  onDeleteExit: (exit: Exit) => void;
}

function TradeDetail({
  trade,
  actions,
}: {
  trade: Trade;
  actions: TradeDetailActions;
}): ReactElement {
  const notes = trade.notes?.trim() ?? "";
  const tags = trade.tags ?? [];
  const exits = trade.exits ?? [];
  const history = trade.history ?? [];
  const closeText = trade.close_time
    ? formatNY(trade.close_time)
    : formatDate(trade.close_date);
  const warnings = entryLevelWarnings(
    trade.side,
    trade.entry_price,
    trade.current_sl,
    trade.current_tp,
  );

  const exitColumns = buildExitColumns({
    onCorrectReason: actions.onCorrectExitReason,
    onEdit: actions.onEditExit,
    onDelete: actions.onDeleteExit,
  });

  return (
    <div className="space-y-6">
      <section aria-label="Trade actions" className="flex flex-wrap gap-2">
        <Button
          size="sm"
          variant="secondary"
          onClick={actions.onEditLevels}
        >
          Update SL/TP
        </Button>
        <Button size="sm" variant="secondary" onClick={actions.onEditEntry}>
          Edit entry
        </Button>
        <Button size="sm" variant="danger" onClick={actions.onDeleteEntry}>
          Delete entry
        </Button>
      </section>

      <section aria-label="Trade summary" className="space-y-3">
        <h3 className="text-sm font-semibold tracking-tight text-slate-900">
          Entry and result
        </h3>
        <dl className="grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-2">
          <DetailField label="Symbol">{trade.symbol}</DetailField>
          <DetailField label="Side">
            <SideBadge side={trade.side} />
          </DetailField>
          <DetailField label="Status">
            <EntryStatusBadge status={trade.status} />
          </DetailField>
          <DetailField label="Quantity">
            {formatQuantity(trade.quantity)}
          </DetailField>
          <DetailField label="Remaining">
            {formatQuantity(trade.remaining_quantity)}
          </DetailField>
          <DetailField label="Entry price">
            <span className="tabular-nums">
              {formatCurrency(trade.entry_price)}
            </span>
          </DetailField>
          <DetailField label="Entry time">
            {formatNY(trade.entry_time)}
          </DetailField>
          <DetailField label="Source">
            {SOURCE_LABELS[trade.source]}
          </DetailField>
          <DetailField label="Initial SL">
            <span className="tabular-nums">
              {formatCurrency(trade.initial_sl)}
            </span>
          </DetailField>
          <DetailField label="Current SL">
            <span className="tabular-nums">
              {formatCurrency(trade.current_sl)}
            </span>
          </DetailField>
          <DetailField label="Initial TP">
            <span className="tabular-nums">
              {formatCurrency(trade.initial_tp)}
            </span>
          </DetailField>
          <DetailField label="Current TP">
            <span className="tabular-nums">
              {formatCurrency(trade.current_tp)}
            </span>
          </DetailField>
          <DetailField label="Planned R:R">
            <span className="tabular-nums">{formatRatio(trade.planned_rr)}</span>
          </DetailField>
          <DetailField label="Realized PnL">
            <span
              className={cn(
                "tabular-nums",
                returnToneClass(trade.realized_pnl),
              )}
            >
              {formatSignedCurrency(trade.realized_pnl)}
            </span>
          </DetailField>
          <DetailField label="Realized R">
            <span
              className={cn("tabular-nums", toneForNumber(trade.realized_r))}
            >
              {formatR(trade.realized_r)}
            </span>
          </DetailField>
          <DetailField label="Close time">
            <span className="tabular-nums">{closeText}</span>
          </DetailField>
          <DetailField label="Holding duration">
            {formatDurationSeconds(trade.holding_duration_seconds)}
          </DetailField>
          <DetailField label="External ID">
            {trade.external_id ?? EMPTY_VALUE}
          </DetailField>
          <DetailField label="Order ref">
            {trade.order_ref ?? EMPTY_VALUE}
          </DetailField>
          <DetailField label="Entry ID">{trade.entry_id}</DetailField>
          <DetailField label="Notes">
            {notes !== "" ? (
              <span className="whitespace-pre-wrap">{trade.notes}</span>
            ) : (
              <span className="text-slate-500">{EMPTY_VALUE}</span>
            )}
          </DetailField>
          <DetailField label="Tags">
            {tags.length > 0 ? (
              <ul aria-label="Trade tags" className="flex flex-wrap gap-1.5">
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
              <span className="text-slate-500">{EMPTY_VALUE}</span>
            )}
          </DetailField>
        </dl>
      </section>

      {warnings.length > 0 ? (
        <section aria-label="Trade warnings" className="space-y-2">
          <h3 className="text-sm font-semibold tracking-tight text-slate-900">
            Warnings
          </h3>
          <ul aria-label="Trade warnings list" className="space-y-1">
            {warnings.map((code, index) => (
              <li
                key={`${code}-${index}`}
                className="rounded bg-amber-50 px-2 py-1 text-xs text-amber-800"
              >
                {warningMessage(code)}
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <section aria-label="SL/TP history" className="space-y-2">
        <h3 className="text-sm font-semibold tracking-tight text-slate-900">
          SL/TP history
        </h3>
        {history.length === 0 ? (
          <p className="text-sm text-slate-500">No SL/TP changes.</p>
        ) : (
          <ul
            aria-label="SL/TP history changes"
            className="space-y-2"
          >
            {history.map((change) => (
              <li
                key={change.id}
                className="rounded-md border border-slate-200 px-3 py-2 text-sm"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-medium text-slate-900">
                    {change.field}
                  </span>
                  <span className="tabular-nums text-slate-800">
                    {formatCurrency(change.old_price)} →{" "}
                    {formatCurrency(change.new_price)}
                  </span>
                </div>
                <div className="mt-1 flex flex-wrap items-center justify-between gap-2 text-xs text-slate-500">
                  <span>{formatNY(change.changed_at)}</span>
                  <span>{HISTORY_SOURCE_LABELS[change.source]}</span>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      <section aria-label="Exits" className="space-y-2">
        <h3 className="text-sm font-semibold tracking-tight text-slate-900">
          Exits
        </h3>
        {exits.length === 0 ? (
          <p className="text-sm text-slate-500">No exits recorded.</p>
        ) : (
          <ResponsiveTable
            columns={exitColumns}
            rows={exits}
            rowKey={(row) => row.id}
            caption="Exits"
          />
        )}
      </section>

      <section aria-label="Fee breakdown" className="space-y-2">
        <h3 className="text-sm font-semibold tracking-tight text-slate-900">
          Fee breakdown
        </h3>
        <dl className="grid grid-cols-1 gap-x-6 gap-y-3 rounded-md border border-slate-200 bg-slate-50 p-3 sm:grid-cols-3">
          <DetailField label="Entry commission">
            <span className="tabular-nums">
              {formatCurrency(trade.entry_commission)}
            </span>
          </DetailField>
          <DetailField label="Exit commissions">
            <span className="tabular-nums">
              {formatCurrency(trade.exit_commission)}
            </span>
          </DetailField>
          <DetailField label="Total commission">
            <span className="font-medium tabular-nums">
              {formatCurrency(trade.total_commission)}
            </span>
          </DetailField>
        </dl>
      </section>
    </div>
  );
}

export function TradeDetailDrawer({
  trade,
  onClose,
}: {
  trade: Trade | null;
  onClose: () => void;
}): ReactElement | null {
  const [levelsTarget, setLevelsTarget] = useState<EntryActionTarget | null>(
    null,
  );
  const [editEntryTarget, setEditEntryTarget] =
    useState<EntryActionTarget | null>(null);
  const [deleteEntryTarget, setDeleteEntryTarget] =
    useState<EntryActionTarget | null>(null);
  const [reasonExit, setReasonExit] = useState<Exit | null>(null);
  const [editExit, setEditExit] = useState<Exit | null>(null);
  const [deleteExit, setDeleteExit] = useState<Exit | null>(null);

  useEffect(() => {
    if (trade === null) {
      setLevelsTarget(null);
      setEditEntryTarget(null);
      setDeleteEntryTarget(null);
      setReasonExit(null);
      setEditExit(null);
      setDeleteExit(null);
    }
  }, [trade]);

  return (
    <>
      <Drawer
        isOpen={trade !== null}
        onClose={onClose}
        title={trade ? `${trade.symbol} trade details` : "Trade details"}
      >
        {trade ? (
          <TradeDetail
            trade={trade}
            actions={{
              onEditLevels: () =>
                setLevelsTarget(entryTargetFromTrade(trade)),
              onEditEntry: () =>
                setEditEntryTarget(entryTargetFromTrade(trade)),
              onDeleteEntry: () =>
                setDeleteEntryTarget(entryTargetFromTrade(trade)),
              onCorrectExitReason: (exit) => setReasonExit(exit),
              onEditExit: (exit) => setEditExit(exit),
              onDeleteExit: (exit) => setDeleteExit(exit),
            }}
          />
        ) : null}
      </Drawer>

      {trade !== null && levelsTarget ? (
        <EntryLevelsModal
          entry={levelsTarget}
          onClose={() => setLevelsTarget(null)}
        />
      ) : null}
      {trade !== null && editEntryTarget ? (
        <EntryEditModal
          entry={editEntryTarget}
          onClose={() => setEditEntryTarget(null)}
        />
      ) : null}
      {trade !== null && deleteEntryTarget ? (
        <DeleteEntryModal
          entry={deleteEntryTarget}
          onClose={() => setDeleteEntryTarget(null)}
        />
      ) : null}
      {trade !== null && reasonExit ? (
        <ExitReasonModal
          exit={reasonExit}
          onClose={() => setReasonExit(null)}
        />
      ) : null}
      {trade !== null && editExit ? (
        <ExitEditModal exit={editExit} onClose={() => setEditExit(null)} />
      ) : null}
      {trade !== null && deleteExit ? (
        <DeleteExitModal
          exit={deleteExit}
          onClose={() => setDeleteExit(null)}
        />
      ) : null}
    </>
  );
}
