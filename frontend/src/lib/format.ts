import { formatInTimeZone } from "date-fns-tz";

// Display rules (tech design §10):
//   - All timestamps are UTC on the wire; formatNY renders America/New_York
//     with an explicit "ET" label (EST/EDT are both labelled ET).
//   - Date-only values (trade_date) are already NY dates and shown as-is.
//   - Money is Intl.NumberFormat("en-US", {style:"currency",currency:"USD"}).
//   - Returns/ratios are API numbers (0.05 = +5%) formatted as signed percents.

export const NY_TIME_ZONE = "America/New_York";
export const EMPTY_VALUE = "—";

export interface FormatNYOptions {
  /** Include seconds (e.g. for audit timestamps). Defaults to false. */
  seconds?: boolean;
  fallback?: string;
}

function parseDateValue(value: string | Date | null | undefined): Date | null {
  if (value === null || value === undefined) return null;
  if (value instanceof Date) {
    return Number.isNaN(value.getTime()) ? null : value;
  }
  const trimmed = value.trim();
  if (trimmed === "") return null;
  const date = new Date(trimmed);
  return Number.isNaN(date.getTime()) ? null : date;
}

/**
 * Render a wire timestamp (RFC3339 UTC string or Date) in America/New_York
 * with an explicit "ET" label, e.g. "Dec 20, 2026, 4:30 PM ET". Both EST and
 * EDT wall times carry the same "ET" label per design §10. Null, empty or
 * invalid inputs render the fallback ("—").
 */
export function formatNY(
  timestamp: string | Date | null | undefined,
  opts: FormatNYOptions = {},
): string {
  const date = parseDateValue(timestamp);
  if (date === null) return opts.fallback ?? EMPTY_VALUE;
  const pattern = opts.seconds
    ? "MMM d, yyyy, h:mm:ss a"
    : "MMM d, yyyy, h:mm a";
  return `${formatInTimeZone(date, NY_TIME_ZONE, pattern)} ET`;
}

/**
 * Date-only values (trade_date, YYYY-MM-DD) are already America/New_York
 * calendar dates, so they are displayed as-is. Null/empty render "—".
 */
export function formatDate(
  dateOnly: string | null | undefined,
  fallback: string = EMPTY_VALUE,
): string {
  if (dateOnly === null || dateOnly === undefined) return fallback;
  const trimmed = dateOnly.trim();
  return trimmed === "" ? fallback : trimmed;
}

function toFiniteNumber(
  value: number | string | null | undefined,
): number | null {
  if (value === null || value === undefined) return null;
  if (typeof value === "number") return Number.isFinite(value) ? value : null;
  const trimmed = value.trim();
  if (trimmed === "") return null;
  const parsed = Number(trimmed);
  return Number.isFinite(parsed) ? parsed : null;
}

const numberFormatters = new Map<string, Intl.NumberFormat>();

function numberFormatter(options: Intl.NumberFormatOptions): Intl.NumberFormat {
  const key = JSON.stringify(options);
  let formatter = numberFormatters.get(key);
  if (formatter === undefined) {
    formatter = new Intl.NumberFormat("en-US", options);
    numberFormatters.set(key, formatter);
  }
  return formatter;
}

export interface CurrencyFormatOptions {
  /** Defaults to 2. */
  minimumFractionDigits?: number;
  /** Defaults to 2 (never below minimumFractionDigits). */
  maximumFractionDigits?: number;
  fallback?: string;
}

/**
 * Format with Intl while normalizing sign from the rounded magnitude: values
 * whose formatted magnitude is zero (e.g. -0.001 at 2 dp) render without a
 * sign instead of "-$0.00" / "+$0.00" / "-0.00%".
 */
function formatSignSafe(
  options: Intl.NumberFormatOptions,
  value: number,
): { text: string; zero: boolean } {
  const magnitudeFormatter = numberFormatter({
    ...options,
    signDisplay: "auto",
  });
  const zeroText = magnitudeFormatter.format(0);
  if (magnitudeFormatter.format(Math.abs(value)) === zeroText) {
    return { text: zeroText, zero: true };
  }
  return { text: numberFormatter(options).format(value), zero: false };
}

function currencyOptions(opts: CurrencyFormatOptions): Intl.NumberFormatOptions {
  const min = opts.minimumFractionDigits ?? 2;
  const max = Math.max(opts.maximumFractionDigits ?? 2, min);
  return {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: min,
    maximumFractionDigits: max,
  };
}

/**
 * Format USD money with Intl.NumberFormat("en-US", {style:"currency",
 * currency:"USD"}). Default is 2 decimal places; negatives use the standard
 * Intl form "-$1,234.56". Values that round to zero render "$0.00". Null/invalid render "—".
 */
export function formatCurrency(
  value: number | string | null | undefined,
  opts: CurrencyFormatOptions = {},
): string {
  const n = toFiniteNumber(value);
  if (n === null) return opts.fallback ?? EMPTY_VALUE;
  return formatSignSafe(currencyOptions(opts), n).text;
}

/** Currency with an explicit "+" prefix for positive values ("+$1,234.56", "-$1,234.56", "$0.00"). */
export function formatSignedCurrency(
  value: number | string | null | undefined,
  opts: CurrencyFormatOptions = {},
): string {
  const n = toFiniteNumber(value);
  if (n === null) return opts.fallback ?? EMPTY_VALUE;
  const result = formatSignSafe(currencyOptions(opts), n);
  if (result.zero) return result.text;
  return n > 0 ? `+${result.text}` : result.text;
}

export interface PercentFormatOptions {
  /** Decimal places. Defaults to 2. */
  fractionDigits?: number;
  /** Show "+" for positive values (default true). */
  signed?: boolean;
  fallback?: string;
}

/**
 * Format a ratio as a signed percent: 0.05 → "+5.00%", -0.0123 → "-1.23%",
 * zero → "0.00%". Null/invalid render "—".
 */
export function formatReturn(
  value: number | string | null | undefined,
  opts: PercentFormatOptions = {},
): string {
  const n = toFiniteNumber(value);
  if (n === null) return opts.fallback ?? EMPTY_VALUE;
  const digits = opts.fractionDigits ?? 2;
  const signed = opts.signed ?? true;
  return formatSignSafe(
    {
      style: "percent",
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
      signDisplay: signed ? "exceptZero" : "auto",
    },
    n,
  ).text;
}

/** Alias for formatReturn (ratios: 0.1234 → "+12.34%"). */
export const formatPercent = formatReturn;

/**
 * Format a value already expressed in percentage points, e.g. the API's
 * distance_to_sl_pct = 14.2857 → "14.29%" (or "+14.29%" when signed).
 */
export function formatPercentPoints(
  value: number | string | null | undefined,
  opts: PercentFormatOptions = {},
): string {
  const n = toFiniteNumber(value);
  if (n === null) return opts.fallback ?? EMPTY_VALUE;
  const digits = opts.fractionDigits ?? 2;
  const signed = opts.signed ?? false;
  const formatted = formatSignSafe(
    {
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
      signDisplay: signed ? "exceptZero" : "auto",
    },
    n,
  ).text;
  return `${formatted}%`;
}

export interface NumberFormatOptions {
  minimumFractionDigits?: number;
  maximumFractionDigits?: number;
  fallback?: string;
}

/** Grouped decimal with up to 6 dp by default and trailing zeros trimmed. */
export function formatNumber(
  value: number | string | null | undefined,
  opts: NumberFormatOptions = {},
): string {
  const n = toFiniteNumber(value);
  if (n === null) return opts.fallback ?? EMPTY_VALUE;
  const min = opts.minimumFractionDigits ?? 0;
  const max = Math.max(opts.maximumFractionDigits ?? 6, min);
  return formatSignSafe(
    {
      minimumFractionDigits: min,
      maximumFractionDigits: max,
    },
    n,
  ).text;
}

/** Quantity display: up to 6 dp, trailing zeros trimmed (alias of formatNumber defaults). */
export const formatQuantity = formatNumber;

/** Signed R-multiple: 2.345 → "+2.35R", -1.2 → "-1.20R", null → "—". */
export function formatR(
  value: number | string | null | undefined,
  opts: { fractionDigits?: number; fallback?: string } = {},
): string {
  const n = toFiniteNumber(value);
  if (n === null) return opts.fallback ?? EMPTY_VALUE;
  const digits = opts.fractionDigits ?? 2;
  const formatted = formatSignSafe(
    {
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
      signDisplay: "exceptZero",
    },
    n,
  ).text;
  return `${formatted}R`;
}

/**
 * Holding duration in seconds → compact human text, e.g. 183300 → "2d 2h 55m".
 * Under an hour seconds are included ("2m 5s"); at or above an hour seconds
 * are omitted. Null/negative/invalid render "—".
 */
export function formatDurationSeconds(
  seconds: number | string | null | undefined,
  fallback: string = EMPTY_VALUE,
): string {
  const n = toFiniteNumber(seconds);
  if (n === null || n < 0) return fallback;
  const total = Math.round(n);
  if (total < 60) return `${total}s`;
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  const parts: string[] = [];
  if (days > 0) parts.push(`${days}d`);
  if (hours > 0) parts.push(`${hours}h`);
  if (minutes > 0) parts.push(`${minutes}m`);
  if (total < 3600 && secs > 0) parts.push(`${secs}s`);
  return parts.join(" ");
}

const MONTH_ABBREVIATIONS = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
];

/** "2026-01" → "Jan 2026". Non-matching values are returned trimmed/as-is. */
export function formatMonth(
  month: string | null | undefined,
  fallback: string = EMPTY_VALUE,
): string {
  if (month === null || month === undefined) return fallback;
  const trimmed = month.trim();
  if (trimmed === "") return fallback;
  const match = /^(\d{4})-(\d{2})$/.exec(trimmed);
  if (!match) return trimmed;
  const monthIndex = Number(match[2]) - 1;
  if (monthIndex < 0 || monthIndex > 11) return trimmed;
  return `${MONTH_ABBREVIATIONS[monthIndex]} ${match[1]}`;
}

export type Tone = "positive" | "negative" | "neutral";

export function toneOfNumber(
  value: number | string | null | undefined,
): Tone {
  const n = toFiniteNumber(value);
  if (n === null || n === 0) return "neutral";
  return n > 0 ? "positive" : "negative";
}

const TONE_CLASSES: Record<Tone, string> = {
  positive: "text-emerald-600",
  negative: "text-red-600",
  neutral: "text-slate-600",
};

/** Tailwind text color class for a signed number (positive/negative/neutral). */
export function toneForNumber(
  value: number | string | null | undefined,
): string {
  return TONE_CLASSES[toneOfNumber(value)];
}

/** Alias of toneForNumber for return/PnL values. */
export const returnToneClass = toneForNumber;
