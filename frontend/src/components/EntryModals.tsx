import { useMemo, useRef, useState } from "react";
import type { FormEvent, ReactElement } from "react";
import { toast } from "sonner";
import { extractErrorMessage } from "../api/client";
import type {
  OpenPosition,
  Side,
  Trade,
  WarningCode,
} from "../api/types";
import {
  useCreateEntry,
  useDeleteEntry,
  usePatchEntry,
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
  entryLevelWarnings,
  normalizeTagsInput,
  nyLocalInputToRFC3339,
  parseDecimalInput,
  rfc3339ToNyLocalInput,
  roundDecimal6,
  validateEntryCreate,
  validateEntryPatch,
  warningMessage,
  type EntryPatchFormValues,
  type FieldErrors,
} from "../utils/validation";
import { SideBadge } from "./Badges";
import { ErrorBanner } from "./ErrorBanner";
import { Button } from "./ui/Button";
import { Input, Select, Textarea } from "./ui/Input";
import { Modal } from "./ui/Modal";

// Manual entry actions: create an entry, edit entry fields, update current
// SL/TP and/or correct initial levels, and soft-delete an entry. All modals
// mirror the backend contracts in backend/app/api/decode.go and
// backend/app/services/ledger_service.go (PATCH sends only changed fields).

export interface EntryActionTarget {
  entry_id: string;
  symbol: string;
  side: Side;
  quantity: number;
  entry_price: number;
  entry_time: string;
  commission: number;
  initial_sl: number | null;
  initial_tp: number | null;
  current_sl: number | null;
  current_tp: number | null;
  notes: string | null;
  tags: string[];
  status?: string;
}

/** Adapt a positions-row lot to the entry action shape. */
export function entryTargetFromPosition(
  position: OpenPosition,
): EntryActionTarget {
  return {
    entry_id: position.entry_id,
    symbol: position.symbol,
    side: position.side,
    quantity: position.quantity,
    entry_price: position.entry_price,
    entry_time: position.entry_time,
    commission: position.commission,
    initial_sl: position.initial_sl,
    initial_tp: position.initial_tp,
    current_sl: position.current_sl,
    current_tp: position.current_tp,
    notes: position.notes,
    tags: position.tags ?? [],
    status: position.status,
  };
}

/** Adapt a trades-row/entry to the entry action shape (entry_commission). */
export function entryTargetFromTrade(trade: Trade): EntryActionTarget {
  return {
    entry_id: trade.entry_id,
    symbol: trade.symbol,
    side: trade.side,
    quantity: trade.quantity,
    entry_price: trade.entry_price,
    entry_time: trade.entry_time,
    commission: trade.entry_commission,
    initial_sl: trade.initial_sl,
    initial_tp: trade.initial_tp,
    current_sl: trade.current_sl,
    current_tp: trade.current_tp,
    notes: trade.notes,
    tags: trade.tags ?? [],
    status: trade.status,
  };
}

const ENTRY_CREATE_FIELDS = [
  "symbol",
  "side",
  "quantity",
  "price",
  "executed_at",
  "commission",
  "stop_loss",
  "take_profit",
  "order_ref",
  "notes",
  "tags",
] as const;

const ENTRY_PATCH_FIELDS = [
  "price",
  "quantity",
  "commission",
  "executed_at",
  "symbol",
  "side",
  "notes",
  "tags",
  "stop_loss",
  "take_profit",
  "initial_sl",
  "initial_tp",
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

/** Parse an optional decimal input: "" → null, invalid → "invalid". */
function parseNullableNumberInput(raw: string): number | null | "invalid" {
  const trimmed = raw.trim();
  if (trimmed === "") return null;
  const parsed = parseDecimalInput(trimmed);
  if (parsed === null) return "invalid";
  return roundDecimal6(parsed);
}

function decimalChanged(raw: string, original: number): boolean {
  const parsed = parseDecimalInput(raw);
  if (parsed === null) return true;
  return roundDecimal6(parsed) !== original;
}

function nullableNumberChanged(raw: string, original: number | null): boolean {
  const normalized = parseNullableNumberInput(raw);
  if (normalized === "invalid") return true;
  return normalized !== original;
}

function normalizeNullableText(raw: string | null | undefined): string | null {
  if (raw === null || raw === undefined) return null;
  const trimmed = raw.trim();
  return trimmed === "" ? null : trimmed;
}

function stringsEqual(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value, index) => value === b[index]);
}

function WarningPreview({
  warnings,
}: {
  warnings: readonly WarningCode[];
}): ReactElement | null {
  if (warnings.length === 0) return null;
  return (
    <section
      aria-label="SL/TP warnings"
      className="space-y-1 rounded-md border border-amber-200 bg-amber-50 px-3 py-2"
    >
      <p className="text-xs font-medium text-amber-900">
        Warnings (non-blocking)
      </p>
      <ul className="space-y-0.5">
        {warnings.map((code, index) => (
          <li
            key={`${code}-${index}`}
            className="text-xs text-amber-800"
          >
            {warningMessage(code)}
          </li>
        ))}
      </ul>
    </section>
  );
}

// --- entry create ---

interface EntryCreateFormValues {
  symbol: string;
  side: Side;
  quantity: string;
  price: string;
  executed_at: string;
  commission: string;
  stop_loss: string;
  take_profit: string;
  order_ref: string;
  notes: string;
  tags: string;
}

function emptyEntryCreateForm(): EntryCreateFormValues {
  return {
    symbol: "",
    side: "LONG",
    quantity: "",
    price: "",
    executed_at: rfc3339ToNyLocalInput(new Date().toISOString()),
    commission: "0",
    stop_loss: "",
    take_profit: "",
    order_ref: "",
    notes: "",
    tags: "",
  };
}

export function EntryCreateModal({
  trackerId,
  onClose,
}: {
  trackerId: string;
  onClose: () => void;
}): ReactElement {
  const createMutation = useCreateEntry();
  const [form, setForm] = useState<EntryCreateFormValues>(
    emptyEntryCreateForm,
  );
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  // Stable per modal mount: reused across retries of a failed POST so a
  // committed-but-unacknowledged create is deduplicated; reopening the modal
  // remounts and generates a fresh key.
  const idempotencyKeyRef = useRef(ulid());
  const pending = createMutation.isPending;

  const previewWarnings = useMemo(() => {
    const price = parseDecimalInput(form.price);
    if (price === null || price <= 0) return [];
    const sl = parseNullableNumberInput(form.stop_loss);
    const tp = parseNullableNumberInput(form.take_profit);
    return entryLevelWarnings(
      form.side,
      roundDecimal6(price),
      sl === "invalid" ? null : sl,
      tp === "invalid" ? null : tp,
    );
  }, [form.price, form.stop_loss, form.take_profit, form.side]);

  function updateField<K extends keyof EntryCreateFormValues>(
    key: K,
    value: EntryCreateFormValues[K],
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

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const result = validateEntryCreate(
      {
        symbol: form.symbol,
        side: form.side,
        quantity: form.quantity,
        price: form.price,
        executed_at: form.executed_at,
        commission: form.commission,
        stop_loss: form.stop_loss,
        take_profit: form.take_profit,
        order_ref: form.order_ref,
        notes: form.notes,
        tags: form.tags,
      },
      new Date(),
    );
    if (!result.valid) {
      const mapped = applyValidationErrors(result.errors);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.formError);
      return;
    }

    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      await createMutation.mutateAsync({
        trackerId,
        body: result.value,
        idempotencyKey: idempotencyKeyRef.current,
      });
      toast.success("Entry added");
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, ENTRY_CREATE_FIELDS);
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
      title="Add entry"
      description="Record a manual entry fill. Mis-oriented or missing SL/TP levels are flagged as warnings, never rejected."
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
            label="Symbol"
            autoComplete="off"
            placeholder="e.g. AAPL"
            value={form.symbol}
            error={fieldErrors.symbol}
            hint="Uppercased on save."
            onChange={(event) => updateField("symbol", event.target.value)}
          />
          <Select
            label="Side"
            value={form.side}
            error={fieldErrors.side}
            onChange={(event) =>
              updateField("side", event.target.value as Side)
            }
          >
            <option value="LONG">Long</option>
            <option value="SHORT">Short</option>
          </Select>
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
            onChange={(event) => updateField("commission", event.target.value)}
          />
          <Input
            label="Stop loss"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.stop_loss}
            error={fieldErrors.stop_loss}
            hint="Optional; must be > 0."
            onChange={(event) => updateField("stop_loss", event.target.value)}
          />
          <Input
            label="Take profit"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.take_profit}
            error={fieldErrors.take_profit}
            hint="Optional; must be > 0."
            onChange={(event) => updateField("take_profit", event.target.value)}
          />
        </div>
        <WarningPreview warnings={previewWarnings} />
        <Input
          label="Order ref"
          autoComplete="off"
          value={form.order_ref}
          error={fieldErrors.order_ref}
          hint="Optional strategy order correlation id."
          onChange={(event) => updateField("order_ref", event.target.value)}
        />
        <Textarea
          label="Notes"
          rows={2}
          value={form.notes}
          error={fieldErrors.notes}
          onChange={(event) => updateField("notes", event.target.value)}
        />
        <Input
          label="Tags"
          autoComplete="off"
          placeholder="momentum, swing"
          value={form.tags}
          error={fieldErrors.tags}
          hint="Comma-separated; duplicates are removed."
          onChange={(event) => updateField("tags", event.target.value)}
        />
      </form>
    </Modal>
  );
}

// --- entry edit (economic/user-facing fields) ---

interface EntryEditFormValues {
  symbol: string;
  side: Side;
  quantity: string;
  price: string;
  executed_at: string;
  commission: string;
  notes: string;
  tags: string;
}

function initialEntryEditForm(entry: EntryActionTarget): EntryEditFormValues {
  return {
    symbol: entry.symbol,
    side: entry.side,
    quantity: String(entry.quantity),
    price: String(entry.entry_price),
    executed_at: rfc3339ToNyLocalInput(entry.entry_time),
    commission: String(entry.commission),
    notes: entry.notes ?? "",
    tags: (entry.tags ?? []).join(", "),
  };
}

export function EntryEditModal({
  entry,
  onClose,
}: {
  entry: EntryActionTarget;
  onClose: () => void;
}): ReactElement {
  const patchMutation = usePatchEntry();
  const [initial] = useState<EntryEditFormValues>(() =>
    initialEntryEditForm(entry),
  );
  const [form, setForm] = useState<EntryEditFormValues>(initial);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = patchMutation.isPending;

  function updateField<K extends keyof EntryEditFormValues>(
    key: K,
    value: EntryEditFormValues[K],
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

  function buildPatchInput(): EntryPatchFormValues {
    const patchInput: EntryPatchFormValues = {};
    const symbol = form.symbol.trim().toUpperCase();
    if (symbol !== entry.symbol) patchInput.symbol = form.symbol;
    if (form.side !== entry.side) patchInput.side = form.side;
    if (decimalChanged(form.quantity, entry.quantity)) {
      patchInput.quantity = form.quantity;
    }
    if (decimalChanged(form.price, entry.entry_price)) {
      patchInput.price = form.price;
    }
    if (decimalChanged(form.commission, entry.commission)) {
      patchInput.commission = form.commission;
    }
    if (
      nyLocalInputToRFC3339(form.executed_at) !==
      nyLocalInputToRFC3339(initial.executed_at)
    ) {
      patchInput.executed_at = form.executed_at;
    }
    if (normalizeNullableText(form.notes) !== normalizeNullableText(entry.notes)) {
      patchInput.notes = form.notes;
    }
    const normalizedTags = normalizeTagsInput(form.tags) ?? [];
    const normalizedEntryTags = normalizeTagsInput(entry.tags) ?? [];
    if (!stringsEqual(normalizedTags, normalizedEntryTags)) {
      patchInput.tags = form.tags;
    }
    return patchInput;
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const result = validateEntryPatch(buildPatchInput(), { now: new Date() });
    if (!result.valid) {
      const mapped = applyValidationErrors(result.errors);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.formError);
      return;
    }

    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      await patchMutation.mutateAsync({
        id: entry.entry_id,
        body: result.value,
      });
      toast.success("Entry updated");
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, ENTRY_PATCH_FIELDS);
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
      title="Edit entry"
      description="Update entry fields; only changed fields are saved. Use Update SL/TP for price levels."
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
            label="Symbol"
            autoComplete="off"
            value={form.symbol}
            error={fieldErrors.symbol}
            onChange={(event) => updateField("symbol", event.target.value)}
          />
          <Select
            label="Side"
            value={form.side}
            error={fieldErrors.side}
            onChange={(event) =>
              updateField("side", event.target.value as Side)
            }
          >
            <option value="LONG">Long</option>
            <option value="SHORT">Short</option>
          </Select>
          <Input
            label="Quantity"
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.quantity}
            error={fieldErrors.quantity}
            hint="Cannot be reduced below the quantity already exited."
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
            onChange={(event) => updateField("commission", event.target.value)}
          />
        </div>
        <Textarea
          label="Notes"
          rows={2}
          value={form.notes}
          error={fieldErrors.notes}
          onChange={(event) => updateField("notes", event.target.value)}
        />
        <Input
          label="Tags"
          autoComplete="off"
          placeholder="momentum, swing"
          value={form.tags}
          error={fieldErrors.tags}
          hint="Comma-separated; duplicates are removed."
          onChange={(event) => updateField("tags", event.target.value)}
        />
      </form>
    </Modal>
  );
}

// --- SL/TP current + initial correction ---

interface EntryLevelsFormValues {
  currentSl: string;
  currentTp: string;
  initialSl: string;
  initialTp: string;
}

function nullableNumberText(value: number | null): string {
  return value === null ? "" : String(value);
}

function sameNullableNumber(a: string, b: string): boolean {
  const left = parseNullableNumberInput(a);
  const right = parseNullableNumberInput(b);
  if (left === "invalid" || right === "invalid") return false;
  return left === right;
}

function initialLevelsForm(entry: EntryActionTarget): EntryLevelsFormValues {
  return {
    currentSl: nullableNumberText(entry.current_sl),
    currentTp: nullableNumberText(entry.current_tp),
    initialSl: nullableNumberText(entry.initial_sl),
    initialTp: nullableNumberText(entry.initial_tp),
  };
}

const LEVEL_ERROR_FIELD: Record<keyof EntryLevelsFormValues, string> = {
  currentSl: "stop_loss",
  currentTp: "take_profit",
  initialSl: "initial_sl",
  initialTp: "initial_tp",
};

export function EntryLevelsModal({
  entry,
  onClose,
}: {
  entry: EntryActionTarget;
  onClose: () => void;
}): ReactElement {
  const patchMutation = usePatchEntry();
  const [form, setForm] = useState<EntryLevelsFormValues>(() =>
    initialLevelsForm(entry),
  );
  // Backend PatchEntry auto-moves current_sl/current_tp when they still equal
  // the old initial level. Mirror that in the current inputs until the user
  // edits a current input directly.
  const [followSl, setFollowSl] = useState(entry.current_sl === entry.initial_sl);
  const [followTp, setFollowTp] = useState(entry.current_tp === entry.initial_tp);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = patchMutation.isPending;

  function clearFieldErrors(fields: readonly string[]): void {
    const present = fields.some((field) => fieldErrors[field] !== undefined);
    if (!present) return;
    setFieldErrors((prev) => {
      let changed = false;
      for (const field of fields) {
        if (prev[field] !== undefined) changed = true;
      }
      if (!changed) return prev;
      const next = { ...prev };
      for (const field of fields) delete next[field];
      return next;
    });
  }

  function updateField(
    key: keyof EntryLevelsFormValues,
    value: string,
  ): void {
    if (key === "currentSl") setFollowSl(false);
    if (key === "currentTp") setFollowTp(false);
    const mirrorCurrent =
      (key === "initialSl" && followSl) ||
      (key === "initialTp" && followTp);
    if (mirrorCurrent) {
      setForm((prev) => ({
        ...prev,
        [key]: value,
        ...(key === "initialSl" ? { currentSl: value } : { currentTp: value }),
      }));
    } else {
      setForm((prev) => ({ ...prev, [key]: value }));
    }
    const fields = [LEVEL_ERROR_FIELD[key]];
    if (key === "initialSl" && followSl) fields.push(LEVEL_ERROR_FIELD.currentSl);
    if (key === "initialTp" && followTp) fields.push(LEVEL_ERROR_FIELD.currentTp);
    clearFieldErrors(fields);
    if (formError !== null) setFormError(null);
  }

  function handleClose(): void {
    if (!pending) onClose();
  }

  function buildPatchInput(): EntryPatchFormValues {
    const patchInput: EntryPatchFormValues = {};
    const initialSlChanged = nullableNumberChanged(
      form.initialSl,
      entry.initial_sl,
    );
    const initialTpChanged = nullableNumberChanged(
      form.initialTp,
      entry.initial_tp,
    );
    if (initialSlChanged) patchInput.initial_sl = form.initialSl;
    if (initialTpChanged) patchInput.initial_tp = form.initialTp;

    const autoSl = entry.current_sl === entry.initial_sl;
    const autoTp = entry.current_tp === entry.initial_tp;
    const slAutoMove = initialSlChanged && autoSl;
    const tpAutoMove = initialTpChanged && autoTp;
    // When the backend will auto-move the current level to the new initial,
    // omit stop_loss/take_profit for the same value; otherwise send it
    // explicitly so the user can override or pin the old initial value.
    const slUsesAutoMove =
      slAutoMove && sameNullableNumber(form.currentSl, form.initialSl);
    const tpUsesAutoMove =
      tpAutoMove && sameNullableNumber(form.currentTp, form.initialTp);
    if (
      (nullableNumberChanged(form.currentSl, entry.current_sl) || slAutoMove) &&
      !slUsesAutoMove
    ) {
      patchInput.stop_loss = form.currentSl;
    }
    if (
      (nullableNumberChanged(form.currentTp, entry.current_tp) || tpAutoMove) &&
      !tpUsesAutoMove
    ) {
      patchInput.take_profit = form.currentTp;
    }
    return patchInput;
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const result = validateEntryPatch(buildPatchInput(), {
      now: new Date(),
      current: {
        side: entry.side,
        price: entry.entry_price,
        stop_loss: entry.current_sl,
        take_profit: entry.current_tp,
        initial_sl: entry.initial_sl,
        initial_tp: entry.initial_tp,
      },
    });
    if (!result.valid) {
      const mapped = applyValidationErrors(result.errors);
      setFieldErrors(mapped.fieldErrors);
      setFormError(mapped.formError);
      return;
    }

    setFieldErrors({});
    setFormError(null);
    submittingRef.current = true;
    try {
      await patchMutation.mutateAsync({
        id: entry.entry_id,
        body: result.value,
      });
      toast.success("SL/TP updated");
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, ENTRY_PATCH_FIELDS);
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

  // Preview warnings from the effective (merged) current levels shown in the
  // form so they appear immediately on open and match the backend result.
  const previewSl = parseNullableNumberInput(form.currentSl);
  const previewTp = parseNullableNumberInput(form.currentTp);
  const previewWarnings =
    previewSl === "invalid" || previewTp === "invalid"
      ? []
      : entryLevelWarnings(entry.side, entry.entry_price, previewSl, previewTp);
  const targetSide = entry.side === "LONG" ? "Long" : "Short";

  return (
    <Modal
      isOpen
      onClose={handleClose}
      title="Update SL/TP"
      description={`${entry.symbol} ${targetSide} · entry ${formatCurrency(entry.entry_price)} · ${entry.entry_id} — Update current levels and/or correct initial levels. Only changed fields are saved.`}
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
        <div className="space-y-3">
          <h3 className="text-sm font-semibold tracking-tight text-slate-900">
            Current levels
          </h3>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Input
              label="Stop loss"
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={form.currentSl}
              error={fieldErrors.stop_loss}
              hint="Current SL; clear to remove."
              onChange={(event) => updateField("currentSl", event.target.value)}
            />
            <Input
              label="Take profit"
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={form.currentTp}
              error={fieldErrors.take_profit}
              hint="Current TP; clear to remove."
              onChange={(event) => updateField("currentTp", event.target.value)}
            />
          </div>
        </div>

        <div className="space-y-3 rounded-md border border-slate-200 bg-slate-50 p-3">
          <h3 className="text-sm font-semibold tracking-tight text-slate-900">
            Correct initial levels
          </h3>
          <p className="text-xs text-slate-600">
            Changing an initial level also moves the matching current level only
            if the current level still equals the old initial value (it was
            never moved since entry); otherwise the current level is left
            unchanged. Initial corrections are audited and recalculate realized
            R.
          </p>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Input
              label="Initial stop loss"
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={form.initialSl}
              error={fieldErrors.initial_sl}
              hint="Original SL; clear to remove."
              onChange={(event) => updateField("initialSl", event.target.value)}
            />
            <Input
              label="Initial take profit"
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={form.initialTp}
              error={fieldErrors.initial_tp}
              hint="Original TP; clear to remove."
              onChange={(event) => updateField("initialTp", event.target.value)}
            />
          </div>
        </div>

        <WarningPreview warnings={previewWarnings} />
      </form>
    </Modal>
  );
}

// --- delete entry confirmation ---

export function DeleteEntryModal({
  entry,
  onClose,
}: {
  entry: EntryActionTarget;
  onClose: () => void;
}): ReactElement {
  const deleteMutation = useDeleteEntry();
  const [error, setError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = deleteMutation.isPending;
  const hasExits = entry.status === "PARTIALLY_CLOSED" || entry.status === "CLOSED";

  function handleClose(): void {
    if (!pending) onClose();
  }

  async function handleConfirm(): Promise<void> {
    if (submittingRef.current) return;
    submittingRef.current = true;
    setError(null);
    try {
      await deleteMutation.mutateAsync({ id: entry.entry_id });
      toast.success("Entry deleted");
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
      title="Delete entry"
      description="This soft-deletes the entry and recomputes the affected ledger views."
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
          <dt className="text-slate-500">Symbol</dt>
          <dd className="flex items-center gap-2 font-medium text-slate-900">
            <span>{entry.symbol}</span>
            <SideBadge side={entry.side} />
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Quantity</dt>
          <dd className="tabular-nums text-slate-900">
            {formatQuantity(entry.quantity)}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Entry price</dt>
          <dd className="tabular-nums text-slate-900">
            {formatCurrency(entry.entry_price)}
          </dd>
        </div>
        <div className="flex items-start justify-between gap-3">
          <dt className="text-slate-500">Entry time</dt>
          <dd className="tabular-nums text-right text-slate-900">
            {formatNY(entry.entry_time)}
          </dd>
        </div>
      </dl>
      {hasExits ? (
        <p className="mt-3 text-xs text-amber-800">
          This entry has recorded exits and cannot be deleted until its exits
          are deleted first.
        </p>
      ) : null}
      <p className="mt-3 text-xs text-slate-500">
        The entry is soft-deleted; it is removed from active ledger
        calculations and remains in audit history.
      </p>
    </Modal>
  );
}
