import { describe, expect, it } from "vitest";
import {
  formatCurrency,
  formatDate,
  formatDurationSeconds,
  formatMonth,
  formatNY,
  formatNumber,
  formatPercent,
  formatPercentPoints,
  formatQuantity,
  formatR,
  formatReturn,
  formatSignedCurrency,
  returnToneClass,
  toneForNumber,
} from "./format";

describe("formatNY", () => {
  it("renders winter (EST) timestamps in America/New_York with an ET label", () => {
    // 21:30 UTC on Jan 15 is 16:30 EST.
    expect(formatNY("2026-01-15T21:30:00Z")).toBe("Jan 15, 2026, 4:30 PM ET");
    // Midnight in NY crosses the UTC date boundary: 05:00 UTC → 12:00 AM EST.
    expect(formatNY("2026-01-16T05:00:00Z")).toBe("Jan 16, 2026, 12:00 AM ET");
  });

  it("renders summer (EDT) timestamps with the same ET label", () => {
    // 20:30 UTC on Jul 15 is 16:30 EDT (UTC-4).
    expect(formatNY("2026-07-15T20:30:00Z")).toBe("Jul 15, 2026, 4:30 PM ET");
    // Design §10 example.
    expect(formatNY("2026-12-20T21:30:00Z")).toBe("Dec 20, 2026, 4:30 PM ET");
  });

  it("handles the spring-forward DST boundary", () => {
    expect(formatNY("2026-03-08T06:59:00Z")).toBe("Mar 8, 2026, 1:59 AM ET");
    expect(formatNY("2026-03-08T07:00:00Z")).toBe("Mar 8, 2026, 3:00 AM ET");
  });

  it("handles the fall-back DST boundary (repeated 1 AM hour, both ET)", () => {
    expect(formatNY("2026-11-01T05:30:00Z")).toBe("Nov 1, 2026, 1:30 AM ET");
    expect(formatNY("2026-11-01T06:30:00Z")).toBe("Nov 1, 2026, 1:30 AM ET");
  });

  it("supports optional seconds and custom fallback", () => {
    expect(formatNY("2026-01-15T21:30:45Z", { seconds: true })).toBe(
      "Jan 15, 2026, 4:30:45 PM ET",
    );
    expect(formatNY(null, { fallback: "never" })).toBe("never");
    expect(formatNY(new Date("2026-01-15T21:30:00Z"))).toBe(
      "Jan 15, 2026, 4:30 PM ET",
    );
  });

  it("returns an em dash for null, undefined, empty and invalid input", () => {
    expect(formatNY(null)).toBe("—");
    expect(formatNY(undefined)).toBe("—");
    expect(formatNY("")).toBe("—");
    expect(formatNY("   ")).toBe("—");
    expect(formatNY("not-a-timestamp")).toBe("—");
    expect(formatNY(new Date("invalid"))).toBe("—");
  });
});

describe("formatDate", () => {
  it("shows date-only trade_date values as-is", () => {
    expect(formatDate("2026-01-02")).toBe("2026-01-02");
    expect(formatDate(" 2026-12-31 ")).toBe("2026-12-31");
  });

  it("returns an em dash for null or blank", () => {
    expect(formatDate(null)).toBe("—");
    expect(formatDate(undefined)).toBe("—");
    expect(formatDate("")).toBe("—");
    expect(formatDate("   ")).toBe("—");
  });
});

describe("formatCurrency", () => {
  it("formats USD with the standard Intl en-US currency format", () => {
    expect(formatCurrency(1234.56)).toBe("$1,234.56");
    expect(formatCurrency("1234.5")).toBe("$1,234.50");
    expect(formatCurrency(0)).toBe("$0.00");
    expect(formatCurrency(-1234.56)).toBe("-$1,234.56");
    expect(formatCurrency(-0)).toBe("$0.00");
    expect(formatCurrency(-0.001)).toBe("$0.00");
    expect(formatCurrency(0.005)).toBe("$0.01");
  });

  it("supports custom fraction digits and fallback", () => {
    expect(
      formatCurrency(1234.5, {
        minimumFractionDigits: 0,
        maximumFractionDigits: 0,
      }),
    ).toBe("$1,235");
    expect(
      formatCurrency(1.23456, {
        minimumFractionDigits: 4,
        maximumFractionDigits: 4,
      }),
    ).toBe("$1.2346");
    expect(formatCurrency(null, { fallback: "n/a" })).toBe("n/a");
  });

  it("returns an em dash for null, blank and non-finite values", () => {
    expect(formatCurrency(null)).toBe("—");
    expect(formatCurrency(undefined)).toBe("—");
    expect(formatCurrency("")).toBe("—");
    expect(formatCurrency("abc")).toBe("—");
    expect(formatCurrency(Number.NaN)).toBe("—");
    expect(formatCurrency(Number.POSITIVE_INFINITY)).toBe("—");
  });
});

describe("formatSignedCurrency", () => {
  it("adds a plus sign only for positive values", () => {
    expect(formatSignedCurrency(1234.56)).toBe("+$1,234.56");
    expect(formatSignedCurrency(-1234.56)).toBe("-$1,234.56");
    expect(formatSignedCurrency(0)).toBe("$0.00");
    expect(formatSignedCurrency(null)).toBe("—");
  });

  it("normalizes sign after rounding to the displayed magnitude", () => {
    expect(formatSignedCurrency(0.001)).toBe("$0.00");
    expect(formatSignedCurrency(-0.001)).toBe("$0.00");
    expect(formatCurrency(-0.001)).toBe("$0.00");
  });
});

describe("formatReturn / formatPercent", () => {
  it("formats ratios as signed percentages with two decimals", () => {
    expect(formatReturn(0.05)).toBe("+5.00%");
    expect(formatReturn("0.1234")).toBe("+12.34%");
    expect(formatReturn(-0.0123)).toBe("-1.23%");
    expect(formatReturn(0)).toBe("0.00%");
    expect(formatReturn(-0)).toBe("0.00%");
    // Tiny values round to zero and do not carry a spurious plus sign.
    expect(formatReturn(0.0000001)).toBe("0.00%");
    expect(formatPercent(0.05)).toBe("+5.00%");
  });

  it("supports unsigned and custom precision formatting", () => {
    expect(formatReturn(0.05, { signed: false })).toBe("5.00%");
    expect(formatReturn(-0.05, { signed: false })).toBe("-5.00%");
    expect(formatReturn(0.1234, { fractionDigits: 1 })).toBe("+12.3%");
    expect(formatReturn(0.1234, { fractionDigits: 0 })).toBe("+12%");
    expect(formatReturn(-1e-7, { signed: false })).toBe("0.00%");
    expect(formatReturn(1e-7, { signed: false })).toBe("0.00%");
    expect(formatReturn(-1e-7)).toBe("0.00%");
  });

  it("returns an em dash for null or invalid values", () => {
    expect(formatReturn(null)).toBe("—");
    expect(formatReturn(undefined)).toBe("—");
    expect(formatReturn("")).toBe("—");
    expect(formatReturn("nope")).toBe("—");
    expect(formatReturn(Number.NaN)).toBe("—");
  });
});

describe("formatPercentPoints", () => {
  it("formats values already in percentage points", () => {
    expect(formatPercentPoints(14.2857)).toBe("14.29%");
    expect(formatPercentPoints(14.2857, { signed: true })).toBe("+14.29%");
    expect(formatPercentPoints(-3.5)).toBe("-3.50%");
    expect(formatPercentPoints(0, { signed: true })).toBe("0.00%");
    expect(formatPercentPoints(-0.0001, { signed: false })).toBe("0.00%");
    expect(formatPercentPoints(-0.0001, { signed: true })).toBe("0.00%");
    expect(formatPercentPoints(0.0001, { signed: true })).toBe("0.00%");
    expect(formatPercentPoints(null)).toBe("—");
  });
});

describe("formatNumber / formatQuantity", () => {
  it("groups thousands and trims trailing zeros up to 6 dp", () => {
    expect(formatNumber(10)).toBe("10");
    expect(formatNumber("1000.5")).toBe("1,000.5");
    expect(formatNumber(1.23456789)).toBe("1.234568");
    expect(formatNumber(0.000001)).toBe("0.000001");
    expect(formatNumber(-1234.5)).toBe("-1,234.5");
    expect(formatQuantity(10.25)).toBe("10.25");
    expect(formatNumber(-0.0000001)).toBe("0");
    expect(formatQuantity(-1e-7)).toBe("0");
    expect(formatQuantity(null)).toBe("—");
  });
});

describe("formatR", () => {
  it("formats R-multiples with a sign and suffix", () => {
    expect(formatR(2.345)).toBe("+2.35R");
    expect(formatR(-1.2)).toBe("-1.20R");
    expect(formatR(0)).toBe("0.00R");
    expect(formatR(-1e-7)).toBe("0.00R");
    expect(formatR(1e-7)).toBe("0.00R");
    expect(formatR(null)).toBe("—");
  });
});

describe("formatDurationSeconds", () => {
  it("formats seconds, minutes, hours and days compactly", () => {
    expect(formatDurationSeconds(0)).toBe("0s");
    expect(formatDurationSeconds(45)).toBe("45s");
    expect(formatDurationSeconds(60)).toBe("1m");
    expect(formatDurationSeconds(90)).toBe("1m 30s");
    expect(formatDurationSeconds(125)).toBe("2m 5s");
    expect(formatDurationSeconds(3600)).toBe("1h");
    expect(formatDurationSeconds(3660)).toBe("1h 1m");
    expect(formatDurationSeconds(90000)).toBe("1d 1h");
    expect(formatDurationSeconds(86400)).toBe("1d");
    expect(formatDurationSeconds(2 * 86400 + 3 * 3600 + 15 * 60)).toBe(
      "2d 3h 15m",
    );
    expect(formatDurationSeconds("125")).toBe("2m 5s");
  });

  it("returns an em dash for null, negative and invalid values", () => {
    expect(formatDurationSeconds(null)).toBe("—");
    expect(formatDurationSeconds(undefined)).toBe("—");
    expect(formatDurationSeconds(-1)).toBe("—");
    expect(formatDurationSeconds(Number.NaN)).toBe("—");
  });
});

describe("formatMonth", () => {
  it("formats YYYY-MM as an abbreviated month and year", () => {
    expect(formatMonth("2026-01")).toBe("Jan 2026");
    expect(formatMonth("2026-12")).toBe("Dec 2026");
    expect(formatMonth("2026-13")).toBe("2026-13");
    expect(formatMonth("2026-Q1")).toBe("2026-Q1");
    expect(formatMonth(null)).toBe("—");
    expect(formatMonth("")).toBe("—");
  });
});

describe("toneForNumber / returnToneClass", () => {
  it("maps positive, negative and neutral values to text color classes", () => {
    expect(toneForNumber(5)).toBe("text-emerald-600");
    expect(toneForNumber("0.1")).toBe("text-emerald-600");
    expect(toneForNumber(-5)).toBe("text-red-600");
    expect(toneForNumber(0)).toBe("text-slate-600");
    expect(toneForNumber(null)).toBe("text-slate-600");
    expect(returnToneClass(-1)).toBe("text-red-600");
  });
});
