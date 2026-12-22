import { useMemo, useRef, useState } from "react";
import type { FormEvent, ReactElement } from "react";
import { toast } from "sonner";
import { extractErrorMessage } from "../api/client";
import type { CashFlow, CashFlowType } from "../api/types";
import {
  useCreateCashFlow,
  useDeleteCashFlow,
  usePatchCashFlow,
} from "../hooks/mutations";
import { useCashFlows } from "../hooks/queries";
import {
  EMPTY_VALUE,
  formatCurrency,
  formatNY,
  formatSignedCurrency,
  returnToneClass,
} from "../lib/format";
import { cn } from "../lib/utils";
import { ulid } from "../lib/ulid";
import { mapServerError } from "../utils/formErrors";
import {
  FORM_ERROR_KEY,
  nyLocalInputToRFC3339,
  parseDecimalInput,
  rfc3339ToNyLocalInput,
  roundDecimal6,
  validateCashFlowCreate,
  validateCashFlowPatch,
  type CashFlowPatchFormValues,
  type FieldErrors,
} from "../utils/validation";
import { Pill, type PillTone } from "./Badges";
import { ErrorBanner } from "./ErrorBanner";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "./ResponsiveTable";
import { Button } from "./ui/Button";
import { Input, Select, Textarea } from "./ui/Input";
import { Modal } from "./ui/Modal";

// Cash ledger tab: active cash flows in chronological order (backend orders
// occurred_at, created_at, id ASC) with a running balance after each flow.
// Deposits/withdrawals are external flows (external=true), dividends and
// adjustments are internal. Backend PatchCashFlow/DeleteCashFlow accept every
// active cash flow (including external ones), so edit/delete are available for
// all rows.

export const CASH_FLOW_TYPE_LABELS: Record<CashFlowType, string> = {
  DEPOSIT: "Deposit",
  WITHDRAWAL: "Withdrawal",
  DIVIDEND: "Dividend",
  ADJUSTMENT: "Adjustment",
};

const CASH_FLOW_TYPE_TONES: Record<CashFlowType, PillTone> = {
  DEPOSIT: "positive",
  WITHDRAWAL: "warning",
  DIVIDEND: "info",
  ADJUSTMENT: "neutral",
};

const CASH_FLOW_TYPES: readonly CashFlowType[] = [
  "DEPOSIT",
  "WITHDRAWAL",
  "DIVIDEND",
  "ADJUSTMENT",
];

const CASH_FLOW_FIELDS = [
  "type",
  "amount",
  "occurred_at",
  "symbol",
  "note",
] as const;

const MICRO_UNITS = 1_000_000;

function toMicros(value: number): number {
  return Math.round(roundDecimal6(value) * MICRO_UNITS);
}

function timestampMillis(value: string): number {
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : 0;
}

// Mirrors the backend ordering (occurred_at ASC, created_at ASC, id ASC) so
// the running balance is always computed chronologically even if a caller
// supplies unsorted rows.
function compareCashFlows(a: CashFlow, b: CashFlow): number {
  const occurred = timestampMillis(a.occurred_at) - timestampMillis(b.occurred_at);
  if (occurred !== 0) return occurred;
  const created = timestampMillis(a.created_at) - timestampMillis(b.created_at);
  if (created !== 0) return created;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

export interface CashFlowBalanceRow {
  flow: CashFlow;
  /** Balance after this flow, computed in integer micro-units. */
  balance: number;
}

/**
 * Order flows chronologically and accumulate the running balance in integer
 * micro-units (6 dp) so decimal amounts such as 0.1 + 0.2 do not drift.
 */
export function computeRunningBalances(
  flows: readonly CashFlow[],
): CashFlowBalanceRow[] {
  const sorted = [...flows].sort(compareCashFlows);
  let balanceMicros = 0;
  return sorted.map((flow) => {
    balanceMicros += toMicros(flow.amount);
    return { flow, balance: balanceMicros / MICRO_UNITS };
  });
}

const MONEY_OPTIONS = { maximumFractionDigits: 6 };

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

// --- add / edit form ---

interface CashFlowFormValues {
  type: string;
  amount: string;
  occurred_at: string;
  symbol: string;
  note: string;
}

function initialFormValues(flow: CashFlow | undefined): CashFlowFormValues {
  if (flow === undefined) {
    return {
      type: "DEPOSIT",
      amount: "",
      occurred_at: rfc3339ToNyLocalInput(new Date().toISOString()),
      symbol: "",
      note: "",
    };
  }
  return {
    type: flow.type,
    amount: String(flow.amount),
    occurred_at: rfc3339ToNyLocalInput(flow.occurred_at),
    symbol: flow.symbol ?? "",
    note: flow.note ?? "",
  };
}

function normalizeNullableUpper(raw: string): string | null {
  const trimmed = raw.trim().toUpperCase();
  return trimmed === "" ? null : trimmed;
}

function normalizeNullableText(raw: string): string | null {
  const trimmed = raw.trim();
  return trimmed === "" ? null : trimmed;
}

// Mirrors the amount normalization for the type the patch will validate
// against (withdrawal magnitudes are stored negative).
function normalizeAmount(raw: string, type: string): number | null {
  const parsed = parseDecimalInput(raw);
  if (parsed === null) return null;
  const rounded = roundDecimal6(parsed);
  return type.trim().toUpperCase() === "WITHDRAWAL"
    ? -Math.abs(rounded)
    : rounded;
}

function amountHint(type: string): string {
  switch (type.trim().toUpperCase()) {
    case "DEPOSIT":
      return "Cash in. Must be greater than 0.";
    case "WITHDRAWAL":
      return "Cash out. Either sign is accepted and stored as negative.";
    case "DIVIDEND":
      return "Cash in. Must be greater than 0.";
    case "ADJUSTMENT":
      return "Signed correction: positive adds cash, negative removes cash. Must be non-zero.";
    default:
      return "Enter a numeric amount.";
  }
}

interface CashFlowFormModalProps {
  trackerId: string;
  /** Present when editing; undefined when creating. */
  flow?: CashFlow;
  onClose: () => void;
}

function CashFlowFormModal({
  trackerId,
  flow,
  onClose,
}: CashFlowFormModalProps): ReactElement {
  const createMutation = useCreateCashFlow();
  const patchMutation = usePatchCashFlow();
  const [initial] = useState<CashFlowFormValues>(() => initialFormValues(flow));
  const [form, setForm] = useState<CashFlowFormValues>(initial);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  // One key per modal mount (create form): reused if a POST fails and the
  // user retries, so a committed-but-unacknowledged create is deduplicated.
  // Closing/reopening the modal remounts and yields a fresh key.
  const createIdempotencyKeyRef = useRef(ulid());
  const pending = createMutation.isPending || patchMutation.isPending;
  const isEdit = flow !== undefined;

  function updateField<K extends keyof CashFlowFormValues>(
    key: K,
    value: CashFlowFormValues[K],
  ): void {
    setForm((prev) => ({ ...prev, [key]: value }));
    if (fieldErrors[key] !== undefined) {
      setFieldErrors((prev) => {
        if (prev[key] === undefined) return prev;
        const next = { ...prev };
        delete next[key];
        return next;
      });
    }
    if (formError !== null) setFormError(null);
  }

  function applyValidationErrors(errors: FieldErrors): void {
    const nextFieldErrors: FieldErrors = {};
    let nextFormError: string | null = null;
    for (const [key, message] of Object.entries(errors)) {
      if (key === FORM_ERROR_KEY) nextFormError = message;
      else nextFieldErrors[key] = message;
    }
    setFieldErrors(nextFieldErrors);
    setFormError(nextFormError);
  }

  function handleClose(): void {
    if (!pending) onClose();
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const now = new Date();
    let run: () => Promise<unknown>;
    let successMessage: string;

    if (flow === undefined) {
      const result = validateCashFlowCreate(
        {
          type: form.type,
          amount: form.amount,
          occurred_at: form.occurred_at,
          symbol: form.symbol,
          note: form.note,
        },
        now,
      );
      if (!result.valid) {
        applyValidationErrors(result.errors);
        return;
      }
      run = () =>
        createMutation.mutateAsync({
          trackerId,
          body: result.value,
          idempotencyKey: createIdempotencyKeyRef.current,
        });
      successMessage = "Cash flow added";
    } else {
      // Send only the fields whose normalized values changed since the modal
      // opened, so whitespace/case-only edits do not send no-op patches.
      const patchInput: CashFlowPatchFormValues = {};
      const normalizedType = form.type.trim().toUpperCase();
      if (normalizedType !== flow.type) patchInput.type = form.type;
      if (
        normalizeAmount(form.amount, normalizedType) !== flow.amount
      ) {
        patchInput.amount = form.amount;
      }
      if (
        nyLocalInputToRFC3339(form.occurred_at) !==
        nyLocalInputToRFC3339(initial.occurred_at)
      ) {
        patchInput.occurred_at = form.occurred_at;
      }
      if (normalizeNullableUpper(form.symbol) !== (flow.symbol ?? null)) {
        patchInput.symbol = form.symbol;
      }
      if (normalizeNullableText(form.note) !== (flow.note ?? null)) {
        patchInput.note = form.note;
      }

      const result = validateCashFlowPatch(patchInput, {
        currentType: flow.type,
        currentAmount: flow.amount,
        now,
      });
      if (!result.valid) {
        applyValidationErrors(result.errors);
        return;
      }
      run = () =>
        patchMutation.mutateAsync({ id: flow.id, body: result.value });
      successMessage = "Cash flow updated";
    }

    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      await run();
      toast.success(successMessage);
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, CASH_FLOW_FIELDS);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.generalMessage);
    } finally {
      submittingRef.current = false;
    }
  }

  function handleFormSubmit(event: FormEvent<HTMLFormElement>): void {
    event.preventDefault();
    void handleSubmit();
  }

  return (
    <Modal
      isOpen
      onClose={handleClose}
      title={isEdit ? "Edit cash flow" : "Add cash flow"}
      description={
        isEdit
          ? "Update the cash flow; only changed fields are saved."
          : "Record a deposit, withdrawal, dividend or adjustment."
      }
      footer={
        <>
          <Button variant="secondary" onClick={handleClose} disabled={pending}>
            Cancel
          </Button>
          <Button
            onClick={() => void handleSubmit()}
            loading={pending}
          >
            Save
          </Button>
        </>
      }
    >
      <form onSubmit={handleFormSubmit} className="space-y-4" noValidate>
        {formError ? <ErrorBanner message={formError} /> : null}
        <Select
          label="Type"
          value={form.type}
          error={fieldErrors.type}
          onChange={(event) => updateField("type", event.target.value)}
        >
          {CASH_FLOW_TYPES.map((type) => (
            <option key={type} value={type}>
              {CASH_FLOW_TYPE_LABELS[type]}
            </option>
          ))}
        </Select>
        <Input
          label="Amount"
          type="text"
          inputMode="decimal"
          autoComplete="off"
          placeholder="0.00"
          value={form.amount}
          error={fieldErrors.amount}
          hint={amountHint(form.type)}
          onChange={(event) => updateField("amount", event.target.value)}
        />
        <Input
          label="Occurred at"
          type="datetime-local"
          value={form.occurred_at}
          error={fieldErrors.occurred_at}
          hint="America/New_York (ET) wall time."
          onChange={(event) => updateField("occurred_at", event.target.value)}
        />
        <Input
          label="Symbol"
          autoComplete="off"
          placeholder="e.g. AAPL"
          value={form.symbol}
          error={fieldErrors.symbol}
          hint="Optional; uppercased on save."
          onChange={(event) => updateField("symbol", event.target.value)}
        />
        <Textarea
          label="Note"
          rows={2}
          value={form.note}
          error={fieldErrors.note}
          onChange={(event) => updateField("note", event.target.value)}
        />
      </form>
    </Modal>
  );
}

// --- delete confirmation ---

function DeleteCashFlowModal({
  flow,
  onClose,
}: {
  flow: CashFlow;
  onClose: () => void;
}): ReactElement {
  const deleteMutation = useDeleteCashFlow();
  const [error, setError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = deleteMutation.isPending;

  function handleClose(): void {
    if (!pending) onClose();
  }

  async function handleConfirm(): Promise<void> {
    if (submittingRef.current) return;
    submittingRef.current = true;
    setError(null);
    try {
      await deleteMutation.mutateAsync({ id: flow.id });
      toast.success("Cash flow deleted");
      onClose();
    } catch (err) {
      setError(mapServerError(err, CASH_FLOW_FIELDS).generalMessage);
    } finally {
      submittingRef.current = false;
    }
  }

  return (
    <Modal
      isOpen
      onClose={handleClose}
      title="Delete cash flow"
      description="This removes the cash flow from the ledger and recomputes the affected balances."
      footer={
        <>
          <Button variant="secondary" onClick={handleClose} disabled={pending}>
            Cancel
          </Button>
          <Button
            variant="danger"
            onClick={() => void handleConfirm()}
            loading={pending}
          >
            Delete
          </Button>
        </>
      }
    >
      {error ? <ErrorBanner message={error} /> : null}
      <dl className="space-y-2 rounded-md border border-slate-200 bg-slate-50 p-3 text-sm">
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Type</dt>
          <dd className="font-medium text-slate-900">
            {CASH_FLOW_TYPE_LABELS[flow.type]}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Amount</dt>
          <dd className="tabular-nums font-medium text-slate-900">
            {formatSignedCurrency(flow.amount, MONEY_OPTIONS)}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Occurred</dt>
          <dd className="tabular-nums text-slate-900">
            {formatNY(flow.occurred_at)}
          </dd>
        </div>
        {flow.symbol ? (
          <div className="flex items-start justify-between gap-3">
            <dt className="text-slate-500">Symbol</dt>
            <dd className="text-slate-900">{flow.symbol}</dd>
          </div>
        ) : null}
        {flow.note ? (
          <div className="flex items-start justify-between gap-3">
            <dt className="text-slate-500">Note</dt>
            <dd className="break-words text-right text-slate-900">
              {flow.note}
            </dd>
          </div>
        ) : null}
      </dl>
      <p className="mt-3 text-xs text-slate-500">
        The record is soft-deleted; it is removed from active ledger
        calculations and remains in audit history.
      </p>
    </Modal>
  );
}

// --- tab ---

type FormTarget = { mode: "create" } | { mode: "edit"; flow: CashFlow };

export function CashLedgerTab({
  trackerId,
}: {
  trackerId: string;
}): ReactElement {
  const cashFlowsQuery = useCashFlows(trackerId);
  const [formTarget, setFormTarget] = useState<FormTarget | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<CashFlow | null>(null);

  const flows = cashFlowsQuery.data?.cash_flows ?? [];
  const rows = useMemo(() => computeRunningBalances(flows), [flows]);
  const currentBalance = rows.length > 0 ? rows[rows.length - 1].balance : 0;

  const columns: ResponsiveTableColumn<CashFlowBalanceRow>[] = [
    {
      key: "type",
      header: "Type",
      primary: true,
      render: ({ flow }) => (
        <div className="flex flex-wrap items-center gap-1">
          <Pill tone={CASH_FLOW_TYPE_TONES[flow.type]}>
            {CASH_FLOW_TYPE_LABELS[flow.type]}
          </Pill>
          {flow.external ? (
            <Pill tone="neutral" title="External flow (deposit or withdrawal)">
              External
            </Pill>
          ) : null}
        </div>
      ),
    },
    {
      key: "occurred_at",
      header: "Occurred",
      render: ({ flow }) => (
        <span className="tabular-nums">{formatNY(flow.occurred_at)}</span>
      ),
    },
    {
      key: "symbol",
      header: "Symbol",
      render: ({ flow }) =>
        flow.symbol ? (
          <span>{flow.symbol}</span>
        ) : (
          <span className="text-slate-500">{EMPTY_VALUE}</span>
        ),
    },
    {
      key: "note",
      header: "Note",
      render: ({ flow }) =>
        flow.note ? (
          <span className="break-words">{flow.note}</span>
        ) : (
          <span className="text-slate-500">{EMPTY_VALUE}</span>
        ),
    },
    {
      key: "amount",
      header: "Amount",
      align: "right",
      render: ({ flow }) => (
        <span
          className={cn("tabular-nums", returnToneClass(flow.amount))}
        >
          {formatSignedCurrency(flow.amount, MONEY_OPTIONS)}
        </span>
      ),
    },
    {
      key: "balance",
      header: "Balance",
      mobileLabel: "Running balance",
      align: "right",
      render: ({ balance }) => (
        <span className="tabular-nums">
          {formatCurrency(balance, MONEY_OPTIONS)}
        </span>
      ),
    },
    {
      key: "actions",
      header: "Actions",
      align: "right",
      render: ({ flow }) => (
        <div className="flex justify-end gap-2">
          <Button
            size="sm"
            variant="secondary"
            aria-label={`Edit cash flow ${flow.id}`}
            onClick={() => setFormTarget({ mode: "edit", flow })}
          >
            Edit
          </Button>
          <Button
            size="sm"
            variant="danger"
            aria-label={`Delete cash flow ${flow.id}`}
            onClick={() => setDeleteTarget(flow)}
          >
            Delete
          </Button>
        </div>
      ),
    },
  ];

  let body: ReactElement;
  if (cashFlowsQuery.isLoading && !cashFlowsQuery.data) {
    body = <LoadingPanel message="Loading cash ledger…" />;
  } else if (cashFlowsQuery.isError && !cashFlowsQuery.data) {
    body = (
      <ErrorBanner
        message={extractErrorMessage(cashFlowsQuery.error)}
        onRetry={() => void cashFlowsQuery.refetch()}
      />
    );
  } else if (!cashFlowsQuery.data) {
    body = <LoadingPanel message="Loading cash ledger…" />;
  } else {
    body = (
      <>
        {cashFlowsQuery.isError ? (
          <ErrorBanner
            message={extractErrorMessage(cashFlowsQuery.error)}
            onRetry={() => void cashFlowsQuery.refetch()}
          />
        ) : null}
        <dl className="grid grid-cols-1 gap-3 sm:max-w-xs">
          <div className="rounded-lg border border-slate-200 bg-white p-4 shadow-sm">
            <dt className="text-xs font-medium uppercase tracking-wide text-slate-500">
              Current balance
            </dt>
            <dd className="mt-1 text-lg font-semibold tabular-nums text-slate-900">
              {formatCurrency(currentBalance, MONEY_OPTIONS)}
            </dd>
            <p className="mt-1 text-xs text-slate-500">
              {rows.length} {rows.length === 1 ? "cash flow" : "cash flows"}
            </p>
          </div>
        </dl>
        <ResponsiveTable
          columns={columns}
          rows={rows}
          rowKey={(row) => row.flow.id}
          caption="Cash ledger"
          emptyMessage="No cash flows yet."
        />
      </>
    );
  }

  return (
    <section aria-label="Cash ledger" className="space-y-4">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-slate-900">
            Cash ledger
          </h2>
          <p className="text-sm text-slate-600">
            Deposits, withdrawals, dividends and adjustments with running
            balance.
          </p>
        </div>
        <Button
          size="sm"
          onClick={() => setFormTarget({ mode: "create" })}
        >
          Add cash flow
        </Button>
      </div>

      {body}

      {formTarget ? (
        <CashFlowFormModal
          key={formTarget.mode === "edit" ? formTarget.flow.id : "create"}
          trackerId={trackerId}
          flow={formTarget.mode === "edit" ? formTarget.flow : undefined}
          onClose={() => setFormTarget(null)}
        />
      ) : null}

      {deleteTarget ? (
        <DeleteCashFlowModal
          key={deleteTarget.id}
          flow={deleteTarget}
          onClose={() => setDeleteTarget(null)}
        />
      ) : null}
    </section>
  );
}
