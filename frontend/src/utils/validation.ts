// Client-side form validation mirroring the backend ledger rules (§5.1) and
// the request decoding rules (backend/app/api/decode.go). Validators accept
// form values (numeric fields may be strings) and return either a normalized
// request payload or a field -> message error map.
//
// Timestamps: the API wire format is RFC3339 UTC. Forms use
// <input type="datetime-local"> whose wall-clock value is interpreted as
// America/New_York (the app's display timezone) and converted to UTC via
// nyLocalInputToRFC3339. Validators also accept a full RFC3339 string as-is.
// rfc3339ToNyLocalInput converts the other way when prefilling an edit form.

import { formatInTimeZone, fromZonedTime } from "date-fns-tz";
import type {
  CashFlowCreateRequest,
  CashFlowPatchRequest,
  CashFlowType,
  DecimalInput,
  EntryCreateRequest,
  EntryPatchRequest,
  ExitCreateRequest,
  ExitPatchRequest,
  ExitReason,
  Side,
  Source,
  TrackerPatchRequest,
  WarningCode,
} from "../api/types";
import { NY_TIME_ZONE } from "../lib/format";

/** Error key for cross-field / form-level errors. */
export const FORM_ERROR_KEY = "_form";

/** Server MaxFutureSkew: timestamps may be at most 24h ahead of the server clock. */
export const MAX_FUTURE_SKEW_MS = 24 * 60 * 60 * 1000;

export type FieldErrors = Record<string, string>;

export interface ValidationSuccess<T> {
  valid: true;
  errors: FieldErrors;
  value: T;
  warnings: WarningCode[];
}

export interface ValidationFailure {
  valid: false;
  errors: FieldErrors;
  value: null;
  warnings: WarningCode[];
}

export type ValidationResult<T> = ValidationSuccess<T> | ValidationFailure;

export type ParseResult<T> =
  | { ok: true; value: T }
  | { ok: false; message: string };

// --- numeric input parsing ---

const DECIMAL_PATTERN = /^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/;

/**
 * Parse a form decimal/number input. Accepts a finite number or a plain
 * decimal string (no grouping separators, no hex); returns null for empty,
 * non-numeric or non-finite input.
 */
export function parseDecimalInput(
  raw: string | number | null | undefined,
): number | null {
  if (raw === null || raw === undefined) return null;
  if (typeof raw === "number") return Number.isFinite(raw) ? raw : null;
  const trimmed = raw.trim();
  if (trimmed === "" || !DECIMAL_PATTERN.test(trimmed)) return null;
  const value = Number(trimmed);
  return Number.isFinite(value) ? value : null;
}

/** Round half-up to 6 decimal places, matching the server's DECIMAL(20,6) rounding. */
export function roundDecimal6(value: number): number {
  if (!Number.isFinite(value)) return value;
  if (value === 0) return 0;
  const sign = value < 0 ? -1 : 1;
  const scaled = Math.abs(value) * 1e6;
  const rounded =
    (sign * Math.round(scaled + Number.EPSILON * Math.max(1, scaled))) / 1e6;
  return Object.is(rounded, -0) ? 0 : rounded;
}

// --- timezone-aware timestamp helpers ---

const RFC3339_PATTERN =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/i;
const LOCAL_DATETIME_PATTERN = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2})?$/;

function hasValidDateTimeParts(value: string): boolean {
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?/.exec(
    value,
  );
  if (!match) return false;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = match[6] === undefined ? 0 : Number(match[6]);
  if (hour > 23 || minute > 59 || second > 59) return false;
  if (month < 1 || month > 12 || day < 1 || day > 31) return false;
  const calendar = new Date(Date.UTC(year, month - 1, day));
  return (
    calendar.getUTCFullYear() === year &&
    calendar.getUTCMonth() === month - 1 &&
    calendar.getUTCDate() === day
  );
}

function toRfc3339Utc(date: Date): string {
  const iso = date.toISOString();
  return iso.endsWith(".000Z") ? `${iso.slice(0, -5)}Z` : iso;
}

/**
 * Convert a datetime-local input value ("YYYY-MM-DDTHH:mm" or with ":ss")
 * interpreted as America/New_York wall-clock time into an RFC3339 UTC string.
 * Returns null for malformed, non-existent calendar dates, and DST
 * spring-forward gap times (e.g. 02:30 on the second Sunday of March).
 */
export function nyLocalInputToRFC3339(
  input: string | null | undefined,
): string | null {
  const trimmed = (input ?? "").trim();
  if (!LOCAL_DATETIME_PATTERN.test(trimmed)) return null;
  if (!hasValidDateTimeParts(trimmed)) return null;
  const withSeconds = trimmed.length === 16 ? `${trimmed}:00` : trimmed;
  const date = fromZonedTime(withSeconds, NY_TIME_ZONE);
  if (Number.isNaN(date.getTime())) return null;
  // Round-trip rejects DST gap times that date-fns-tz shifts backward.
  const roundTrip = formatInTimeZone(
    date,
    NY_TIME_ZONE,
    "yyyy-MM-dd'T'HH:mm:ss",
  );
  if (roundTrip !== withSeconds) return null;
  return toRfc3339Utc(date);
}

/**
 * Convert an RFC3339 timestamp to a "YYYY-MM-DDTHH:mm" America/New_York
 * wall-clock value for prefilling a datetime-local input. Invalid input → "".
 */
export function rfc3339ToNyLocalInput(
  timestamp: string | null | undefined,
): string {
  const trimmed = (timestamp ?? "").trim();
  if (!RFC3339_PATTERN.test(trimmed)) return "";
  const date = new Date(trimmed);
  if (Number.isNaN(date.getTime())) return "";
  return formatInTimeZone(date, NY_TIME_ZONE, "yyyy-MM-dd'T'HH:mm");
}

/**
 * Parse a timestamp input: either RFC3339 (with offset/UTC) or a
 * datetime-local value interpreted as America/New_York. Normalizes to
 * RFC3339 UTC and rejects timestamps more than 24h in the future.
 */
export function parseTimestampInput(
  input: string | null | undefined,
  now: Date = new Date(),
): ParseResult<string> {
  const trimmed = (input ?? "").trim();
  if (trimmed === "") {
    return { ok: false, message: "Date and time is required" };
  }
  let iso: string | null = null;
  if (RFC3339_PATTERN.test(trimmed)) {
    if (hasValidDateTimeParts(trimmed)) {
      const date = new Date(trimmed);
      if (!Number.isNaN(date.getTime())) iso = toRfc3339Utc(date);
    }
  } else {
    iso = nyLocalInputToRFC3339(trimmed);
  }
  if (iso === null) {
    return { ok: false, message: "Enter a valid date and time" };
  }
  if (new Date(iso).getTime() > now.getTime() + MAX_FUTURE_SKEW_MS) {
    return {
      ok: false,
      message: "Timestamp cannot be more than 24 hours in the future",
    };
  }
  return { ok: true, value: iso };
}

const DATE_ONLY_PATTERN = /^\d{4}-\d{2}-\d{2}$/;

function isValidCalendarDate(value: string): boolean {
  if (!DATE_ONLY_PATTERN.test(value)) return false;
  const [year, month, day] = value.split("-").map(Number);
  const calendar = new Date(Date.UTC(year, month - 1, day));
  return (
    calendar.getUTCFullYear() === year &&
    calendar.getUTCMonth() === month - 1 &&
    calendar.getUTCDate() === day
  );
}

/**
 * Validate an optional date-only range (YYYY-MM-DD, as used by date filters).
 * Blank bounds are allowed; non-blank bounds must be real calendar dates and
 * the range must satisfy from <= to.
 */
export function validateDateRange(
  from: string | null | undefined,
  to: string | null | undefined,
): FieldErrors {
  const errors: FieldErrors = {};
  const fromValue = (from ?? "").trim();
  const toValue = (to ?? "").trim();
  if (fromValue !== "" && !isValidCalendarDate(fromValue)) {
    errors.from = "Enter a valid date";
  }
  if (toValue !== "" && !isValidCalendarDate(toValue)) {
    errors.to = "Enter a valid date";
  } else if (
    errors.from === undefined &&
    fromValue !== "" &&
    toValue !== "" &&
    fromValue > toValue
  ) {
    errors.to = "To date must be on or after from date";
  }
  return errors;
}

// --- warnings (mirror backend WarningCode) ---

export const WARNING_MESSAGES: Record<WarningCode, string> = {
  SL_ABOVE_ENTRY: "Stop loss is at or above the entry price for a LONG position.",
  TP_BELOW_ENTRY: "Take profit is at or below the entry price for a LONG position.",
  SL_BELOW_ENTRY: "Stop loss is at or below the entry price for a SHORT position.",
  TP_ABOVE_ENTRY: "Take profit is at or above the entry price for a SHORT position.",
  MISSING_SL: "No stop loss set.",
  MISSING_TP: "No take profit set.",
  MISSING_MARK: "No current mark price available.",
};

export function warningMessage(code: WarningCode): string {
  return WARNING_MESSAGES[code];
}

/**
 * SL-then-TP warnings for missing or mis-oriented levels, matching
 * core.entryLevelWarnings: LONG expects SL < entry < TP, SHORT expects
 * TP < entry < SL; equality counts as mis-oriented; missing levels warn.
 */
export function entryLevelWarnings(
  side: Side,
  price: number,
  sl: number | null | undefined,
  tp: number | null | undefined,
): WarningCode[] {
  const warnings: WarningCode[] = [];
  if (sl === null || sl === undefined) {
    warnings.push("MISSING_SL");
  } else if (side === "LONG" ? sl >= price : sl <= price) {
    warnings.push(side === "LONG" ? "SL_ABOVE_ENTRY" : "SL_BELOW_ENTRY");
  }
  if (tp === null || tp === undefined) {
    warnings.push("MISSING_TP");
  } else if (side === "LONG" ? tp <= price : tp >= price) {
    warnings.push(side === "LONG" ? "TP_BELOW_ENTRY" : "TP_ABOVE_ENTRY");
  }
  return warnings;
}

// --- shared field helpers ---

type NumberRule = "positive" | "nonNegative" | "nonzero";

function readNumberField(
  errors: FieldErrors,
  field: string,
  raw: DecimalInput | null | undefined,
  label: string,
  opts: {
    required?: boolean;
    rule?: NumberRule;
    fallback?: number | null;
  } = {},
): number | null {
  const missing =
    raw === null ||
    raw === undefined ||
    (typeof raw === "string" && raw.trim() === "");
  if (missing) {
    if (opts.required) {
      errors[field] = `${label} is required`;
      return null;
    }
    return opts.fallback ?? null;
  }
  const parsed = parseDecimalInput(raw);
  if (parsed === null) {
    errors[field] = `${label} must be a number`;
    return null;
  }
  const value = roundDecimal6(parsed);
  if (opts.rule === "positive" && !(value > 0)) {
    errors[field] = `${label} must be greater than 0`;
    return null;
  }
  if (opts.rule === "nonNegative" && value < 0) {
    errors[field] = `${label} must be 0 or greater`;
    return null;
  }
  if (opts.rule === "nonzero" && value === 0) {
    errors[field] = `${label} must be non-zero`;
    return null;
  }
  return value;
}

function readNullablePositiveField(
  errors: FieldErrors,
  field: string,
  raw: DecimalInput | null | undefined,
  label: string,
): number | null {
  if (raw === null || raw === undefined) return null;
  if (typeof raw === "string" && raw.trim() === "") return null;
  const parsed = parseDecimalInput(raw);
  if (parsed === null) {
    errors[field] = `${label} must be a number`;
    return null;
  }
  const value = roundDecimal6(parsed);
  if (!(value > 0)) {
    errors[field] = `${label} must be greater than 0`;
    return null;
  }
  return value;
}

function readTimestampField(
  errors: FieldErrors,
  field: string,
  raw: string | null | undefined,
  label: string,
  now: Date,
): string | null {
  if (raw === null || raw === undefined || raw.trim() === "") {
    errors[field] = `${label} is required`;
    return null;
  }
  const parsed = parseTimestampInput(raw, now);
  if (!parsed.ok) {
    errors[field] = parsed.message;
    return null;
  }
  return parsed.value;
}

function normalizeNullableText(raw: string | null | undefined): string | null {
  if (raw === null || raw === undefined) return null;
  const trimmed = raw.trim();
  return trimmed === "" ? null : trimmed;
}

function normalizeNullableUpper(raw: string | null | undefined): string | null {
  const trimmed = normalizeNullableText(raw);
  return trimmed === null ? null : trimmed.toUpperCase();
}

/** Normalize tags from a string array or comma-separated string: trim, drop blanks, dedupe. */
export function normalizeTagsInput(
  raw: string[] | string | null | undefined,
): string[] | null {
  if (raw === null || raw === undefined) return null;
  const parts = Array.isArray(raw) ? raw : raw.split(",");
  const out: string[] = [];
  for (const part of parts) {
    const trimmed = part.trim();
    if (trimmed !== "" && !out.includes(trimmed)) out.push(trimmed);
  }
  return out.length === 0 ? null : out;
}

function validSide(raw: string | null | undefined): Side | null {
  if (typeof raw !== "string") return null;
  const upper = raw.trim().toUpperCase();
  return upper === "LONG" || upper === "SHORT" ? upper : null;
}

const EXIT_REASONS: readonly ExitReason[] = ["SL", "TP", "MANUAL", "UNKNOWN"];
function validReason(raw: string | null | undefined): ExitReason | null {
  if (typeof raw !== "string") return null;
  const upper = raw.trim().toUpperCase();
  return (EXIT_REASONS as readonly string[]).includes(upper)
    ? (upper as ExitReason)
    : null;
}

const SOURCES: readonly Source[] = ["live", "backtest", "manual"];
function validSource(raw: string | null | undefined): Source | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  return (SOURCES as readonly string[]).includes(trimmed)
    ? (trimmed as Source)
    : null;
}

const CASH_FLOW_TYPES: readonly CashFlowType[] = [
  "DEPOSIT",
  "WITHDRAWAL",
  "DIVIDEND",
  "ADJUSTMENT",
];
const CASH_FLOW_TYPE_MESSAGE =
  "Type must be DEPOSIT, WITHDRAWAL, DIVIDEND or ADJUSTMENT";

function failure(errors: FieldErrors): ValidationFailure {
  return { valid: false, errors, value: null, warnings: [] };
}

function success<T>(
  value: T,
  warnings: WarningCode[] = [],
): ValidationSuccess<T> {
  return { valid: true, errors: {}, value, warnings };
}

// --- entries ---

export interface EntryCreateFormValues {
  symbol: string;
  side: Side | string;
  quantity: DecimalInput | null | undefined;
  price: DecimalInput | null | undefined;
  executed_at: string | null | undefined;
  commission?: DecimalInput | null;
  stop_loss?: DecimalInput | null;
  take_profit?: DecimalInput | null;
  order_ref?: string | null;
  external_id?: string | null;
  source?: Source | string | null;
  notes?: string | null;
  tags?: string[] | string | null;
}

export function validateEntryCreate(
  input: EntryCreateFormValues,
  now: Date = new Date(),
): ValidationResult<EntryCreateRequest> {
  const errors: FieldErrors = {};

  const symbol =
    typeof input.symbol === "string" ? input.symbol.trim().toUpperCase() : "";
  if (symbol === "") errors.symbol = "Symbol is required";

  const side = validSide(input.side);
  if (side === null) errors.side = "Side must be LONG or SHORT";

  const quantity = readNumberField(errors, "quantity", input.quantity, "Quantity", {
    required: true,
    rule: "positive",
  });
  const price = readNumberField(errors, "price", input.price, "Price", {
    required: true,
    rule: "positive",
  });
  const commission = readNumberField(
    errors,
    "commission",
    input.commission,
    "Commission",
    { rule: "nonNegative", fallback: 0 },
  );
  const stopLoss = readNullablePositiveField(
    errors,
    "stop_loss",
    input.stop_loss,
    "Stop loss",
  );
  const takeProfit = readNullablePositiveField(
    errors,
    "take_profit",
    input.take_profit,
    "Take profit",
  );
  const executedAt = readTimestampField(
    errors,
    "executed_at",
    input.executed_at,
    "Executed at",
    now,
  );

  let source: Source | undefined;
  if (
    input.source !== undefined &&
    input.source !== null &&
    String(input.source).trim() !== ""
  ) {
    const parsed = validSource(String(input.source));
    if (parsed === null) {
      errors.source = "Source must be live, backtest or manual";
    } else {
      source = parsed;
    }
  }

  if (Object.keys(errors).length > 0) return failure(errors);
  if (
    side === null ||
    quantity === null ||
    price === null ||
    commission === null ||
    executedAt === null
  ) {
    return failure(errors);
  }

  const warnings = entryLevelWarnings(side, price, stopLoss, takeProfit);
  const value: EntryCreateRequest = {
    symbol,
    side,
    quantity,
    price,
    executed_at: executedAt,
    commission,
  };
  if (stopLoss !== null) value.stop_loss = stopLoss;
  if (takeProfit !== null) value.take_profit = takeProfit;
  const orderRef = normalizeNullableText(input.order_ref);
  if (orderRef !== null) value.order_ref = orderRef;
  const externalId = normalizeNullableText(input.external_id);
  if (externalId !== null) value.external_id = externalId;
  if (source !== undefined) value.source = source;
  const notes = normalizeNullableText(input.notes);
  if (notes !== null) value.notes = notes;
  const tags = normalizeTagsInput(input.tags);
  if (tags !== null) value.tags = tags;
  return success(value, warnings);
}

export interface EntryPatchFormValues {
  price?: DecimalInput | null;
  quantity?: DecimalInput | null;
  commission?: DecimalInput | null;
  executed_at?: string | null;
  symbol?: string | null;
  side?: Side | string | null;
  notes?: string | null;
  tags?: string[] | string | null;
  stop_loss?: DecimalInput | null;
  take_profit?: DecimalInput | null;
  initial_sl?: DecimalInput | null;
  initial_tp?: DecimalInput | null;
}

export interface EntryPatchContext {
  side: Side;
  price: number;
  /** Current stop loss (current_sl). */
  stop_loss: number | null;
  /** Current take profit (current_tp). */
  take_profit: number | null;
  /** Initial stop loss (initial_sl) as stored before the patch. */
  initial_sl: number | null;
  /** Initial take profit (initial_tp) as stored before the patch. */
  initial_tp: number | null;
}

export interface EntryPatchOptions {
  now?: Date;
  /** Current entry state; when supplied, warnings are computed on the merged result. */
  current?: EntryPatchContext;
}

/**
 * Validate/merge an entry patch. Validation only needs the patch itself, but
 * warning codes require `opts.current` because the backend merges the patch
 * into the stored entry (including auto-moving current_sl/current_tp when an
 * initial level still equals its current level) and then re-derives warnings
 * from the post-patch current levels. Without `current` the returned
 * `warnings` are empty; forms must surface the server's `warnings` from the
 * PATCH response in that case.
 */
export function validateEntryPatch(
  input: EntryPatchFormValues,
  opts: EntryPatchOptions = {},
): ValidationResult<EntryPatchRequest> {
  const now = opts.now ?? new Date();
  const errors: FieldErrors = {};
  const patch: EntryPatchRequest = {};
  let provided = 0;

  if (input.price !== undefined) {
    provided++;
    const v = readNumberField(errors, "price", input.price, "Price", {
      required: true,
      rule: "positive",
    });
    if (v !== null) patch.price = v;
  }
  if (input.quantity !== undefined) {
    provided++;
    const v = readNumberField(errors, "quantity", input.quantity, "Quantity", {
      required: true,
      rule: "positive",
    });
    if (v !== null) patch.quantity = v;
  }
  if (input.commission !== undefined) {
    provided++;
    const v = readNumberField(
      errors,
      "commission",
      input.commission,
      "Commission",
      { required: true, rule: "nonNegative" },
    );
    if (v !== null) patch.commission = v;
  }
  if (input.executed_at !== undefined) {
    provided++;
    const v = readTimestampField(
      errors,
      "executed_at",
      input.executed_at,
      "Executed at",
      now,
    );
    if (v !== null) patch.executed_at = v;
  }
  if (input.symbol !== undefined) {
    provided++;
    const symbol =
      typeof input.symbol === "string" ? input.symbol.trim().toUpperCase() : "";
    if (symbol === "") errors.symbol = "Symbol is required";
    else patch.symbol = symbol;
  }
  if (input.side !== undefined) {
    provided++;
    const side = validSide(input.side);
    if (side === null) errors.side = "Side must be LONG or SHORT";
    else patch.side = side;
  }
  if (input.notes !== undefined) {
    provided++;
    patch.notes = normalizeNullableText(input.notes);
  }
  if (input.tags !== undefined) {
    provided++;
    patch.tags = normalizeTagsInput(input.tags);
  }
  if (input.stop_loss !== undefined) {
    provided++;
    patch.stop_loss = readNullablePositiveField(
      errors,
      "stop_loss",
      input.stop_loss,
      "Stop loss",
    );
  }
  if (input.take_profit !== undefined) {
    provided++;
    patch.take_profit = readNullablePositiveField(
      errors,
      "take_profit",
      input.take_profit,
      "Take profit",
    );
  }
  if (input.initial_sl !== undefined) {
    provided++;
    patch.initial_sl = readNullablePositiveField(
      errors,
      "initial_sl",
      input.initial_sl,
      "Initial stop loss",
    );
  }
  if (input.initial_tp !== undefined) {
    provided++;
    patch.initial_tp = readNullablePositiveField(
      errors,
      "initial_tp",
      input.initial_tp,
      "Initial take profit",
    );
  }

  if (provided === 0) errors[FORM_ERROR_KEY] = "No changes to save";
  if (Object.keys(errors).length > 0) return failure(errors);

  let warnings: WarningCode[] = [];
  if (opts.current) {
    const cur = opts.current;
    const side = patch.side ?? cur.side;
    const price = typeof patch.price === "number" ? patch.price : cur.price;
    let effectiveSl = cur.stop_loss;
    let effectiveTp = cur.take_profit;

    // Backend PatchEntry: an initial-level correction moves the matching
    // current level when the current level still equals the old initial level.
    if (patch.initial_sl !== undefined) {
      const newSl = patch.initial_sl as number | null;
      if (newSl !== cur.initial_sl) {
        if (cur.stop_loss === cur.initial_sl && effectiveSl !== newSl) {
          effectiveSl = newSl;
        }
      }
    }
    if (patch.initial_tp !== undefined) {
      const newTp = patch.initial_tp as number | null;
      if (newTp !== cur.initial_tp) {
        if (cur.take_profit === cur.initial_tp && effectiveTp !== newTp) {
          effectiveTp = newTp;
        }
      }
    }
    // Explicit current-level patches apply after the initial auto-move and win.
    if (patch.stop_loss !== undefined) {
      effectiveSl = patch.stop_loss as number | null;
    }
    if (patch.take_profit !== undefined) {
      effectiveTp = patch.take_profit as number | null;
    }

    warnings = entryLevelWarnings(side, price, effectiveSl, effectiveTp);
  }
  return success(patch, warnings);
}

// --- exits ---

export interface ExitCreateFormValues {
  quantity: DecimalInput | null | undefined;
  price: DecimalInput | null | undefined;
  executed_at: string | null | undefined;
  commission?: DecimalInput | null;
  external_id?: string | null;
  entry_id?: string | null;
  order_ref?: string | null;
  symbol?: string | null;
  reason?: ExitReason | string | null;
  notes?: string | null;
  source?: Source | string | null;
}

export function validateExitCreate(
  input: ExitCreateFormValues,
  now: Date = new Date(),
): ValidationResult<ExitCreateRequest> {
  const errors: FieldErrors = {};

  const quantity = readNumberField(errors, "quantity", input.quantity, "Quantity", {
    required: true,
    rule: "positive",
  });
  const price = readNumberField(errors, "price", input.price, "Price", {
    required: true,
    rule: "positive",
  });
  const commission = readNumberField(
    errors,
    "commission",
    input.commission,
    "Commission",
    { rule: "nonNegative", fallback: 0 },
  );
  const executedAt = readTimestampField(
    errors,
    "executed_at",
    input.executed_at,
    "Executed at",
    now,
  );

  const entryId = normalizeNullableText(input.entry_id);
  const orderRef = normalizeNullableText(input.order_ref);
  const symbol = normalizeNullableUpper(input.symbol);
  if (entryId === null && orderRef === null && symbol === null) {
    errors[FORM_ERROR_KEY] =
      "Provide an entry ID, order reference, or symbol to match an entry";
  }

  let reason: ExitReason | undefined;
  if (
    input.reason !== undefined &&
    input.reason !== null &&
    String(input.reason).trim() !== ""
  ) {
    const parsed = validReason(String(input.reason));
    if (parsed === null) {
      errors.reason = "Reason must be SL, TP, MANUAL or UNKNOWN";
    } else {
      reason = parsed;
    }
  }

  let source: Source | undefined;
  if (
    input.source !== undefined &&
    input.source !== null &&
    String(input.source).trim() !== ""
  ) {
    const parsed = validSource(String(input.source));
    if (parsed === null) {
      errors.source = "Source must be live, backtest or manual";
    } else {
      source = parsed;
    }
  }

  if (Object.keys(errors).length > 0) return failure(errors);
  if (
    quantity === null ||
    price === null ||
    commission === null ||
    executedAt === null
  ) {
    return failure(errors);
  }

  const value: ExitCreateRequest = {
    quantity,
    price,
    executed_at: executedAt,
    commission,
  };
  if (entryId !== null) value.entry_id = entryId;
  if (orderRef !== null) value.order_ref = orderRef;
  if (symbol !== null) value.symbol = symbol;
  if (reason !== undefined) value.reason = reason;
  const externalId = normalizeNullableText(input.external_id);
  if (externalId !== null) value.external_id = externalId;
  const notes = normalizeNullableText(input.notes);
  if (notes !== null) value.notes = notes;
  if (source !== undefined) value.source = source;
  return success(value);
}

export interface ExitPatchFormValues {
  price?: DecimalInput | null;
  quantity?: DecimalInput | null;
  commission?: DecimalInput | null;
  executed_at?: string | null;
  reason?: ExitReason | string | null;
  notes?: string | null;
}

export function validateExitPatch(
  input: ExitPatchFormValues,
  now: Date = new Date(),
): ValidationResult<ExitPatchRequest> {
  const errors: FieldErrors = {};
  const patch: ExitPatchRequest = {};
  let provided = 0;

  if (input.price !== undefined) {
    provided++;
    const v = readNumberField(errors, "price", input.price, "Price", {
      required: true,
      rule: "positive",
    });
    if (v !== null) patch.price = v;
  }
  if (input.quantity !== undefined) {
    provided++;
    const v = readNumberField(errors, "quantity", input.quantity, "Quantity", {
      required: true,
      rule: "positive",
    });
    if (v !== null) patch.quantity = v;
  }
  if (input.commission !== undefined) {
    provided++;
    const v = readNumberField(
      errors,
      "commission",
      input.commission,
      "Commission",
      { required: true, rule: "nonNegative" },
    );
    if (v !== null) patch.commission = v;
  }
  if (input.executed_at !== undefined) {
    provided++;
    const v = readTimestampField(
      errors,
      "executed_at",
      input.executed_at,
      "Executed at",
      now,
    );
    if (v !== null) patch.executed_at = v;
  }
  if (
    input.reason !== undefined &&
    input.reason !== null &&
    String(input.reason).trim() !== ""
  ) {
    provided++;
    const parsed = validReason(String(input.reason));
    if (parsed === null) {
      errors.reason = "Reason must be SL, TP, MANUAL or UNKNOWN";
    } else {
      patch.reason = parsed;
    }
  }
  if (input.notes !== undefined) {
    provided++;
    patch.notes = normalizeNullableText(input.notes);
  }

  if (provided === 0) errors[FORM_ERROR_KEY] = "No changes to save";
  if (Object.keys(errors).length > 0) return failure(errors);
  return success(patch);
}

// --- cash flows ---

function parseCashFlowAmount(
  errors: FieldErrors,
  raw: DecimalInput | null | undefined,
): number | null {
  const missing =
    raw === null ||
    raw === undefined ||
    (typeof raw === "string" && raw.trim() === "");
  if (missing) {
    errors.amount = "Amount is required";
    return null;
  }
  const parsed = parseDecimalInput(raw);
  if (parsed === null) {
    errors.amount = "Amount must be a number";
    return null;
  }
  return roundDecimal6(parsed);
}

function normalizeCashFlowAmount(
  errors: FieldErrors,
  value: number,
  type: CashFlowType | null,
): number | null {
  if (type === null) {
    if (value === 0) {
      errors.amount = "Amount must be non-zero";
      return null;
    }
    return value;
  }
  switch (type) {
    case "DEPOSIT":
      if (!(value > 0)) {
        errors.amount = "Deposit amount must be greater than 0";
        return null;
      }
      return value;
    case "WITHDRAWAL":
      if (value === 0) {
        errors.amount = "Withdrawal amount must be non-zero";
        return null;
      }
      // Either sign is accepted and normalized to negative.
      return -Math.abs(value);
    case "DIVIDEND":
      if (!(value > 0)) {
        errors.amount = "Dividend amount must be greater than 0";
        return null;
      }
      return value;
    case "ADJUSTMENT":
      if (value === 0) {
        errors.amount = "Adjustment amount must be non-zero";
        return null;
      }
      return value;
  }
}

function applyCashFlowAmount(
  errors: FieldErrors,
  raw: DecimalInput | null | undefined,
  type: CashFlowType | null,
): number | null {
  const value = parseCashFlowAmount(errors, raw);
  if (value === null) return null;
  return normalizeCashFlowAmount(errors, value, type);
}

export interface CashFlowCreateFormValues {
  type: CashFlowType | string;
  amount: DecimalInput | null | undefined;
  occurred_at: string | null | undefined;
  note?: string | null;
  symbol?: string | null;
  external_id?: string | null;
}

export function validateCashFlowCreate(
  input: CashFlowCreateFormValues,
  now: Date = new Date(),
): ValidationResult<CashFlowCreateRequest> {
  const errors: FieldErrors = {};

  const rawType =
    typeof input.type === "string" ? input.type.trim().toUpperCase() : "";
  let type: CashFlowType | null = null;
  if (rawType === "") {
    errors.type = "Type is required";
  } else if ((CASH_FLOW_TYPES as readonly string[]).includes(rawType)) {
    type = rawType as CashFlowType;
  } else {
    errors.type = CASH_FLOW_TYPE_MESSAGE;
  }

  const amount = applyCashFlowAmount(errors, input.amount, type);
  const occurredAt = readTimestampField(
    errors,
    "occurred_at",
    input.occurred_at,
    "Occurred at",
    now,
  );

  if (Object.keys(errors).length > 0) return failure(errors);
  if (type === null || amount === null || occurredAt === null) {
    return failure(errors);
  }

  const value: CashFlowCreateRequest = {
    type,
    amount,
    occurred_at: occurredAt,
  };
  const note = normalizeNullableText(input.note);
  if (note !== null) value.note = note;
  const symbol = normalizeNullableUpper(input.symbol);
  if (symbol !== null) value.symbol = symbol;
  const externalId = normalizeNullableText(input.external_id);
  if (externalId !== null) value.external_id = externalId;
  return success(value);
}

export interface CashFlowPatchFormValues {
  type?: CashFlowType | string | null;
  amount?: DecimalInput | null;
  occurred_at?: string | null;
  symbol?: string | null;
  note?: string | null;
}

export interface CashFlowPatchOptions {
  now?: Date;
  /** Current stored row (`{type, amount}`); shorthand for currentType/currentAmount. */
  current?: { type: CashFlowType; amount: number };
  /** Current stored row type; needed to validate/normalize an amount-only patch
   * and to merge with a type-only patch. */
  currentType?: CashFlowType;
  /** Current stored row amount. When supplied, a type-only patch validates the
   * stored amount against the new type (backend re-validates the merged row). */
  currentAmount?: number;
}

/**
 * Validate a cash flow patch by merging it into the stored `{type, amount}`
 * (`opts.currentType` / `opts.currentAmount`) and re-running the same sign
 * rules as backend ValidateCashFlowInput. When the current type is absent and
 * no type is patched, an amount patch falls back to non-zero validation. When
 * the type changes without `currentAmount`, the stored amount cannot be
 * checked client-side; forms must surface the server error in that case.
 */
export function validateCashFlowPatch(
  input: CashFlowPatchFormValues,
  opts: CashFlowPatchOptions = {},
): ValidationResult<CashFlowPatchRequest> {
  const now = opts.now ?? new Date();
  const currentType = opts.current?.type ?? opts.currentType;
  const currentAmount = opts.current?.amount ?? opts.currentAmount;
  const errors: FieldErrors = {};
  const patch: CashFlowPatchRequest = {};
  let provided = 0;
  let patchType: CashFlowType | undefined;
  let typeInvalid = false;

  if (
    input.type !== undefined &&
    input.type !== null &&
    String(input.type).trim() !== ""
  ) {
    provided++;
    const rawType = String(input.type).trim().toUpperCase();
    if ((CASH_FLOW_TYPES as readonly string[]).includes(rawType)) {
      patchType = rawType as CashFlowType;
      patch.type = patchType;
    } else {
      typeInvalid = true;
      errors.type = CASH_FLOW_TYPE_MESSAGE;
    }
  }
  if (input.amount !== undefined) {
    provided++;
    const value = parseCashFlowAmount(errors, input.amount);
    if (value !== null) {
      // Backend ValidateCashFlowInput rejects the type alone; avoid a spurious
      // amount sign error alongside an invalid type.
      if (!typeInvalid) {
        const effectiveType = patchType ?? currentType ?? null;
        const amount = normalizeCashFlowAmount(errors, value, effectiveType);
        if (amount !== null) patch.amount = amount;
      }
    }
  } else if (patchType !== undefined && currentAmount !== undefined) {
    // Merged row: patched type + stored amount must satisfy the sign rules.
    normalizeCashFlowAmount(errors, roundDecimal6(currentAmount), patchType);
  }
  if (input.occurred_at !== undefined) {
    provided++;
    const v = readTimestampField(
      errors,
      "occurred_at",
      input.occurred_at,
      "Occurred at",
      now,
    );
    if (v !== null) patch.occurred_at = v;
  }
  if (input.symbol !== undefined) {
    provided++;
    patch.symbol = normalizeNullableUpper(input.symbol);
  }
  if (input.note !== undefined) {
    provided++;
    patch.note = normalizeNullableText(input.note);
  }

  if (provided === 0) errors[FORM_ERROR_KEY] = "No changes to save";
  if (Object.keys(errors).length > 0) return failure(errors);
  return success(patch);
}

// --- trackers ---

export interface TrackerPatchFormValues {
  notes?: string | null;
  tags?: string[] | string | null;
  archived?: boolean;
}

export function validateTrackerPatch(
  input: TrackerPatchFormValues,
): ValidationResult<TrackerPatchRequest> {
  const errors: FieldErrors = {};
  const patch: TrackerPatchRequest = {};
  let provided = 0;

  if (input.notes !== undefined) {
    provided++;
    patch.notes = normalizeNullableText(input.notes);
  }
  if (input.tags !== undefined) {
    provided++;
    patch.tags = normalizeTagsInput(input.tags);
  }
  if (input.archived !== undefined) {
    provided++;
    if (typeof input.archived !== "boolean") {
      errors.archived = "Archived must be true or false";
    } else {
      patch.archived = input.archived;
    }
  }

  if (provided === 0) errors[FORM_ERROR_KEY] = "No changes to save";
  if (Object.keys(errors).length > 0) return failure(errors);
  return success(patch);
}
