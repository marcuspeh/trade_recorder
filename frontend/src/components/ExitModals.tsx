import { useEffect, useMemo, useRef, useState } from "react";
import type { FormEvent, ReactElement } from "react";
import { toast } from "sonner";
import { extractErrorMessage } from "../api/client";
import type {
  Exit,
  ExitReason,
  ReasonSource,
  Side,
} from "../api/types";
import {
  useCreateExit,
  useDeleteExit,
  usePatchExit,
} from "../hooks/mutations";
import {
  formatCurrency,
  formatNY,
  formatQuantity,
} from "../lib/format";
import { ulid } from "../lib/ulid";
import { mapServerError } from "../utils/formErrors";
import {
  FORM_ERROR_KEY,
  nyLocalInputToRFC3339,
  parseDecimalInput,
  rfc3339ToNyLocalInput,
  roundDecimal6,
  validateExitCreate,
  validateExitPatch,
  type ExitPatchFormValues,
  type FieldErrors,
} from "../utils/validation";
import { ErrorBanner } from "./ErrorBanner";
import { Button } from "./ui/Button";
import { Input, Select, Textarea } from "./ui/Input";
import { Modal } from "./ui/Modal";

// Manual exit actions: create an exit against a specific lot or FIFO by
// symbol, correct the exit reason, edit an exit allocation and soft-delete an
// exit. Mirrors backend/app/services/ledger_service.go:
//   - POST /trackers/{id}/exits matches entry_id → order_ref → symbol (FIFO);
//     422 over_closing carries requested_quantity / available_quantity.
//   - PATCH /exits/{id} accepts price, quantity, commission, executed_at,
//     reason (non-null enum; sets reason_source=MANUAL), notes; 422
//     exit_quantity_exceeds_entry carries available_quantity.
//   - DELETE /exits/{id} soft-deletes and restores remaining quantity.

export interface ExitLot {
  entry_id: string;
  symbol: string;
  side: Side;
  quantity: number;
  remaining_quantity: number;
  entry_time: string;
}

const REASON_LABELS: Record<ExitReason, string> = {
  SL: "SL",
  TP: "TP",
  MANUAL: "Manual",
  UNKNOWN: "Unknown",
};

const REASON_SOURCE_LABELS: Record<ReasonSource, string> = {
  INFERRED: "Inferred",
  EXPLICIT: "Explicit",
  BROKER: "Broker",
  MANUAL: "Manual",
};

const EXIT_REASONS: readonly ExitReason[] = ["SL", "TP", "MANUAL", "UNKNOWN"];

const EXIT_CREATE_FIELDS = [
  "quantity",
  "price",
  "executed_at",
  "commission",
  "entry_id",
  "order_ref",
  "symbol",
  "reason",
  "notes",
] as const;

const EXIT_PATCH_FIELDS = [
  "price",
  "quantity",
  "commission",
  "executed_at",
  "reason",
  "notes",
] as const;

function applyValidationErrors(
  errors: FieldErrors,
): { fieldErrors: FieldErrors; formError: string | null } {
  const fieldErrors: FieldErrors = {};
  let formError: string | null = null;
  for (const [key, message] of Object.entries(errors)) {
    if (key === FORM_ERROR_KEY) formError = message;
    else fieldErrors[key] = message;
  }
  return { fieldErrors, formError };
}

function decimalChanged(raw: string, original: number): boolean {
  const parsed = parseDecimalInput(raw);
  if (parsed === null) return true;
  return roundDecimal6(parsed) !== original;
}

function normalizeNullableText(raw: string): string | null {
  const trimmed = raw.trim();
  return trimmed === "" ? null : trimmed;
}

// --- create exit ---

type MatchMode = "lot" | "fifo";

interface ExitCreateFormValues {
  quantity: string;
  price: string;
  executed_at: string;
  commission: string;
  reason: string;
  notes: string;
}

function emptyExitCreateForm(): ExitCreateFormValues {
  return {
    quantity: "",
    price: "",
    executed_at: rfc3339ToNyLocalInput(new Date().toISOString()),
    commission: "0",
    reason: "",
    notes: "",
  };
}

function lotOptionLabel(lot: ExitLot): string {
  const side = lot.side === "LONG" ? "Long" : "Short";
  return `${lot.symbol} ${side} · ${formatQuantity(lot.remaining_quantity)} of ${formatQuantity(lot.quantity)} remaining · ${lot.entry_id}`;
}

export function ExitCreateModal({
  trackerId,
  lots,
  preselectedEntryId,
  onClose,
}: {
  trackerId: string;
  lots: readonly ExitLot[];
  preselectedEntryId?: string;
  onClose: () => void;
}): ReactElement {
  const createMutation = useCreateExit();
  const symbols = useMemo(
    () => Array.from(new Set(lots.map((lot) => lot.symbol))).sort(),
    [lots],
  );
  const hasPreselected =
    preselectedEntryId !== undefined &&
    lots.some((lot) => lot.entry_id === preselectedEntryId);
  const [mode, setMode] = useState<MatchMode>(
    hasPreselected ? "lot" : "fifo",
  );
  const [selectedEntryId, setSelectedEntryId] = useState<string>(
    hasPreselected ? (preselectedEntryId as string) : (lots[0]?.entry_id ?? ""),
  );
  const [symbol, setSymbol] = useState<string>(symbols[0] ?? "");
  const modeTouchedRef = useRef(false);
  const selectionTouchedRef = useRef(false);
  const preselectionAppliedRef = useRef(hasPreselected);
  const [form, setForm] = useState<ExitCreateFormValues>(
    emptyExitCreateForm,
  );

  // Positions may arrive after this modal mounts (or the preselected lot may
  // only appear after a refresh). Fill empty/missing selections from the
  // available lots and apply the preselection once it becomes available.
  useEffect(() => {
    if (lots.length === 0) return;
    const nextSymbols = Array.from(
      new Set(lots.map((lot) => lot.symbol)),
    ).sort();
    const preselectedAvailable =
      preselectedEntryId !== undefined &&
      lots.some((lot) => lot.entry_id === preselectedEntryId);
    let forcePreselect = false;
    if (preselectedAvailable && !preselectionAppliedRef.current) {
      preselectionAppliedRef.current = true;
      if (!modeTouchedRef.current && !selectionTouchedRef.current) {
        forcePreselect = true;
        setMode("lot");
      }
    }
    setSelectedEntryId((prev) => {
      if (
        !forcePreselect &&
        prev !== "" &&
        lots.some((lot) => lot.entry_id === prev)
      ) {
        return prev;
      }
      if (preselectedAvailable) return preselectedEntryId as string;
      return lots[0]?.entry_id ?? "";
    });
    setSymbol((prev) => {
      if (prev !== "" && nextSymbols.includes(prev)) return prev;
      return nextSymbols[0] ?? "";
    });
  }, [lots, preselectedEntryId]);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  // One key per modal mount: reused on retries within this modal, fresh after
  // closing and reopening.
  const idempotencyKeyRef = useRef(ulid());
  const pending = createMutation.isPending;

  const selectedLot =
    mode === "lot"
      ? (lots.find((lot) => lot.entry_id === selectedEntryId) ?? null)
      : null;
  const fifoLots =
    mode === "fifo" ? lots.filter((lot) => lot.symbol === symbol) : [];
  const available =
    mode === "lot"
      ? selectedLot === null
        ? null
        : roundDecimal6(selectedLot.remaining_quantity)
      : symbol === ""
        ? null
        : roundDecimal6(
            fifoLots.reduce((sum, lot) => sum + lot.remaining_quantity, 0),
          );

  function updateField<K extends keyof ExitCreateFormValues>(
    key: K,
    value: ExitCreateFormValues[K],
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

  function clearSelectionErrors(): void {
    if (fieldErrors.quantity !== undefined || formError !== null) {
      setFieldErrors((prev) => {
        if (prev.quantity === undefined) return prev;
        const next = { ...prev };
        delete next.quantity;
        return next;
      });
      setFormError(null);
    }
  }

  function handleModeChange(next: MatchMode): void {
    modeTouchedRef.current = true;
    setMode(next);
    clearSelectionErrors();
  }

  function handleLotChange(next: string): void {
    selectionTouchedRef.current = true;
    setSelectedEntryId(next);
    clearSelectionErrors();
  }

  function handleSymbolChange(next: string): void {
    selectionTouchedRef.current = true;
    setSymbol(next);
    clearSelectionErrors();
  }

  function handleClose(): void {
    if (!pending) onClose();
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const matcher =
      mode === "lot"
        ? { entry_id: selectedEntryId || null }
        : { symbol: symbol || null };
    const validation = validateExitCreate(
      {
        quantity: form.quantity,
        price: form.price,
        executed_at: form.executed_at,
        commission: form.commission,
        reason: form.reason,
        notes: form.notes,
        ...matcher,
      },
      new Date(),
    );
    if (!validation.valid) {
      const mapped = applyValidationErrors(validation.errors);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.formError);
      return;
    }
    const requestedQuantity = Number(validation.value.quantity);
    if (available !== null && requestedQuantity > available) {
      setFieldErrors({
        quantity: `Requested quantity ${formatQuantity(requestedQuantity)} exceeds available quantity ${formatQuantity(available)}.`,
      });
      setFormError(null);
      return;
    }

    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      const response = await createMutation.mutateAsync({
        trackerId,
        body: validation.value,
        idempotencyKey: idempotencyKeyRef.current,
      });
      const allocations = response.allocations ?? [];
      if (allocations.length > 1) {
        const total = roundDecimal6(
          allocations.reduce((sum, allocation) => sum + allocation.quantity, 0),
        );
        toast.success(
          `Exit added across ${allocations.length} lots (${formatQuantity(total)} total)`,
        );
      } else {
        toast.success("Exit added");
      }
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, EXIT_CREATE_FIELDS);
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

  let availabilityText: string | null = null;
  if (mode === "lot") {
    availabilityText =
      selectedLot !== null
        ? `Remaining quantity: ${formatQuantity(selectedLot.remaining_quantity)} of ${formatQuantity(selectedLot.quantity)} · ${selectedLot.symbol} ${selectedLot.side}`
        : "No open lot selected.";
  } else if (symbol !== "") {
    availabilityText =
      fifoLots.length > 0
        ? `Available across ${fifoLots.length} open ${fifoLots.length === 1 ? "lot" : "lots"} for ${symbol}: ${formatQuantity(available ?? 0)}. FIFO closes oldest lots first.`
        : `No open lots for ${symbol}.`;
  } else {
    availabilityText = "No open lots available.";
  }

  return (
    <Modal
      isOpen
      onClose={handleClose}
      title="Add exit"
      description="Close quantity from a specific lot or FIFO by symbol."
      footer={
        <>
          <Button variant="secondary" onClick={handleClose} disabled={pending}>
            Cancel
          </Button>
          <Button onClick={() => void handleSubmit()} loading={pending}>
            Save
          </Button>
        </>
      }
    >
      <form onSubmit={handleFormSubmit} className="space-y-4" noValidate>
        {formError ? <ErrorBanner message={formError} /> : null}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Select
            label="Match mode"
            value={mode}
            onChange={(event) =>
              handleModeChange(event.target.value as MatchMode)
            }
          >
            <option value="lot">Specific lot</option>
            <option value="fifo">FIFO by symbol</option>
          </Select>
          {mode === "lot" ? (
            <Select
              label="Lot"
              value={selectedEntryId}
              error={fieldErrors.entry_id}
              onChange={(event) => handleLotChange(event.target.value)}
            >
              {lots.length === 0 ? (
                <option value="">No open lots available</option>
              ) : (
                lots.map((lot) => (
                  <option key={lot.entry_id} value={lot.entry_id}>
                    {lotOptionLabel(lot)}
                  </option>
                ))
              )}
            </Select>
          ) : (
            <Select
              label="Symbol"
              value={symbol}
              error={fieldErrors.symbol}
              onChange={(event) => handleSymbolChange(event.target.value)}
            >
              {symbols.length === 0 ? (
                <option value="">No open lots available</option>
              ) : (
                symbols.map((item) => (
                  <option key={item} value={item}>
                    {item}
                  </option>
                ))
              )}
            </Select>
          )}
        </div>
        <p
          aria-live="polite"
          className="rounded-md border border-slate-200 bg-slate-50 px-3 py-2 text-xs text-slate-600"
        >
          {availabilityText}
        </p>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Input
            label="Quantity"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.quantity}
            error={fieldErrors.quantity}
            onChange={(event) => updateField("quantity", event.target.value)}
          />
          <Input
            label="Price"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.price}
            error={fieldErrors.price}
            onChange={(event) => updateField("price", event.target.value)}
          />
          <Input
            label="Executed at"
            type="datetime-local"
            value={form.executed_at}
            error={fieldErrors.executed_at}
            hint="America/New_York (ET) wall time."
            onChange={(event) => updateField("executed_at", event.target.value)}
          />
          <Input
            label="Commission"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.commission}
            error={fieldErrors.commission}
            hint="Fill total; allocated pro-rata across touched lots."
            onChange={(event) => updateField("commission", event.target.value)}
          />
        </div>
        <Select
          label="Reason"
          value={form.reason}
          error={fieldErrors.reason}
          hint="Leave on Auto to infer SL/TP/UNKNOWN from the levels in effect at the exit time."
          onChange={(event) => updateField("reason", event.target.value)}
        >
          <option value="">Auto (inferred)</option>
          <option value="SL">SL</option>
          <option value="TP">TP</option>
          <option value="MANUAL">Manual</option>
          <option value="UNKNOWN">Unknown</option>
        </Select>
        <Textarea
          label="Notes"
          rows={2}
          value={form.notes}
          error={fieldErrors.notes}
          onChange={(event) => updateField("notes", event.target.value)}
        />
      </form>
    </Modal>
  );
}

// --- correct exit reason ---

export function ExitReasonModal({
  exit,
  onClose,
}: {
  exit: Exit;
  onClose: () => void;
}): ReactElement {
  const patchMutation = usePatchExit();
  const [reason, setReason] = useState<ExitReason>(exit.reason);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = patchMutation.isPending;

  function handleClose(): void {
    if (!pending) onClose();
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const validation = validateExitPatch({ reason }, new Date());
    if (!validation.valid) {
      const mapped = applyValidationErrors(validation.errors);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.formError);
      return;
    }
    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      await patchMutation.mutateAsync({
        id: exit.id,
        body: validation.value,
      });
      toast.success("Exit reason updated");
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, EXIT_PATCH_FIELDS);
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
      title="Correct exit reason"
      description="Set a manual reason for this exit allocation."
      footer={
        <>
          <Button variant="secondary" onClick={handleClose} disabled={pending}>
            Cancel
          </Button>
          <Button onClick={() => void handleSubmit()} loading={pending}>
            Save
          </Button>
        </>
      }
    >
      <form onSubmit={handleFormSubmit} className="space-y-4" noValidate>
        {formError ? <ErrorBanner message={formError} /> : null}
        <dl className="space-y-2 rounded-md border border-slate-200 bg-slate-50 p-3 text-sm">
          <div className="flex items-start justify-between gap-3">
            <dt className="text-slate-500">Exit</dt>
            <dd className="text-right text-slate-900">
              {formatQuantity(exit.quantity)} @ {formatCurrency(exit.price)}
            </dd>
          </div>
          <div className="flex items-start justify-between gap-3">
            <dt className="text-slate-500">Current reason</dt>
            <dd className="text-slate-900">
              {REASON_LABELS[exit.reason]} ({REASON_SOURCE_LABELS[exit.reason_source]})
            </dd>
          </div>
        </dl>
        <Select
          label="Exit reason"
          value={reason}
          error={fieldErrors.reason}
          onChange={(event) => {
            setReason(event.target.value as ExitReason);
            if (fieldErrors.reason !== undefined) {
              setFieldErrors((prev) => {
                if (prev.reason === undefined) return prev;
                const next = { ...prev };
                delete next.reason;
                return next;
              });
            }
            if (formError !== null) setFormError(null);
          }}
        >
          {EXIT_REASONS.map((option) => (
            <option key={option} value={option}>
              {REASON_LABELS[option]}
            </option>
          ))}
        </Select>
        <p className="text-xs text-slate-500">
          A manual correction records the reason source as MANUAL. Inferred
          reasons are fixed at write time and changing price or time never
          re-infers them; the backend PATCH endpoint does not accept resetting a
          reason back to Auto/inferred.
        </p>
      </form>
    </Modal>
  );
}

// --- edit exit ---

interface ExitEditFormValues {
  price: string;
  quantity: string;
  commission: string;
  executed_at: string;
  reason: ExitReason;
  notes: string;
}

function initialExitEditForm(exit: Exit): ExitEditFormValues {
  return {
    price: String(exit.price),
    quantity: String(exit.quantity),
    commission: String(exit.commission),
    executed_at: rfc3339ToNyLocalInput(exit.exit_time),
    reason: exit.reason,
    notes: exit.notes ?? "",
  };
}

export function ExitEditModal({
  exit,
  onClose,
}: {
  exit: Exit;
  onClose: () => void;
}): ReactElement {
  const patchMutation = usePatchExit();
  const [initial] = useState<ExitEditFormValues>(() => initialExitEditForm(exit));
  const [form, setForm] = useState<ExitEditFormValues>(initial);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = patchMutation.isPending;

  function updateField<K extends keyof ExitEditFormValues>(
    key: K,
    value: ExitEditFormValues[K],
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

  function handleClose(): void {
    if (!pending) onClose();
  }

  function buildPatchInput(): ExitPatchFormValues {
    const patchInput: ExitPatchFormValues = {};
    if (decimalChanged(form.price, exit.price)) patchInput.price = form.price;
    if (decimalChanged(form.quantity, exit.quantity)) {
      patchInput.quantity = form.quantity;
    }
    if (decimalChanged(form.commission, exit.commission)) {
      patchInput.commission = form.commission;
    }
    if (
      nyLocalInputToRFC3339(form.executed_at) !==
      nyLocalInputToRFC3339(initial.executed_at)
    ) {
      patchInput.executed_at = form.executed_at;
    }
    if (form.reason !== exit.reason) patchInput.reason = form.reason;
    if (normalizeNullableText(form.notes) !== (exit.notes ?? null)) {
      patchInput.notes = form.notes;
    }
    return patchInput;
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const validation = validateExitPatch(buildPatchInput(), new Date());
    if (!validation.valid) {
      const mapped = applyValidationErrors(validation.errors);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.formError);
      return;
    }
    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      await patchMutation.mutateAsync({
        id: exit.id,
        body: validation.value,
      });
      toast.success("Exit updated");
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, EXIT_PATCH_FIELDS);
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
      title="Edit exit"
      description="Update the exit allocation; only changed fields are saved."
      footer={
        <>
          <Button variant="secondary" onClick={handleClose} disabled={pending}>
            Cancel
          </Button>
          <Button onClick={() => void handleSubmit()} loading={pending}>
            Save
          </Button>
        </>
      }
    >
      <form onSubmit={handleFormSubmit} className="space-y-4" noValidate>
        {formError ? <ErrorBanner message={formError} /> : null}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Input
            label="Price"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.price}
            error={fieldErrors.price}
            onChange={(event) => updateField("price", event.target.value)}
          />
          <Input
            label="Quantity"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.quantity}
            error={fieldErrors.quantity}
            hint="Cannot exceed the entry's quantity minus its other exits."
            onChange={(event) => updateField("quantity", event.target.value)}
          />
          <Input
            label="Commission"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.commission}
            error={fieldErrors.commission}
            onChange={(event) => updateField("commission", event.target.value)}
          />
          <Input
            label="Executed at"
            type="datetime-local"
            value={form.executed_at}
            error={fieldErrors.executed_at}
            hint="America/New_York (ET) wall time."
            onChange={(event) => updateField("executed_at", event.target.value)}
          />
        </div>
        <Select
          label="Reason"
          value={form.reason}
          error={fieldErrors.reason}
          hint="Setting a reason marks it as a manual correction."
          onChange={(event) =>
            updateField("reason", event.target.value as ExitReason)
          }
        >
          {EXIT_REASONS.map((option) => (
            <option key={option} value={option}>
              {REASON_LABELS[option]}
            </option>
          ))}
        </Select>
        <Textarea
          label="Notes"
          rows={2}
          value={form.notes}
          error={fieldErrors.notes}
          onChange={(event) => updateField("notes", event.target.value)}
        />
      </form>
    </Modal>
  );
}

// --- delete exit confirmation ---

export function DeleteExitModal({
  exit,
  onClose,
}: {
  exit: Exit;
  onClose: () => void;
}): ReactElement {
  const deleteMutation = useDeleteExit();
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
      await deleteMutation.mutateAsync({ id: exit.id });
      toast.success("Exit deleted");
      onClose();
    } catch (err) {
      setError(
        mapServerError(err, []).generalMessage ?? extractErrorMessage(err),
      );
    } finally {
      submittingRef.current = false;
    }
  }

  return (
    <Modal
      isOpen
      onClose={handleClose}
      title="Delete exit"
      description="This soft-deletes the exit allocation and restores its quantity to the entry."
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
          <dt className="text-slate-500">Quantity</dt>
          <dd className="tabular-nums text-slate-900">
            {formatQuantity(exit.quantity)}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Price</dt>
          <dd className="tabular-nums text-slate-900">
            {formatCurrency(exit.price)}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Exit time</dt>
          <dd className="tabular-nums text-right text-slate-900">
            {formatNY(exit.exit_time)}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Reason</dt>
          <dd className="text-slate-900">{REASON_LABELS[exit.reason]}</dd>
        </div>
      </dl>
      <p className="mt-3 text-xs text-slate-500">
        The exit&apos;s quantity is restored to the entry&apos;s remaining
        quantity and PnL/R are recalculated for the remaining exits. The record
        stays in audit history.
      </p>
    </Modal>
  );
}
