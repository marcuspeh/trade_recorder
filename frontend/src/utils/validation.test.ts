import { describe, expect, it } from "vitest";
import {
  FORM_ERROR_KEY,
  entryLevelWarnings,
  normalizeTagsInput,
  nyLocalInputToRFC3339,
  parseDecimalInput,
  parseTimestampInput,
  rfc3339ToNyLocalInput,
  roundDecimal6,
  validateCashFlowCreate,
  validateCashFlowPatch,
  validateDateRange,
  validateEntryCreate,
  validateEntryPatch,
  validateExitCreate,
  validateExitPatch,
  validateTrackerPatch,
  warningMessage,
} from "./validation";

const NOW = new Date("2026-01-15T12:00:00Z");

describe("parseDecimalInput / roundDecimal6", () => {
  it("parses finite numbers and plain decimal strings", () => {
    expect(parseDecimalInput(10)).toBe(10);
    expect(parseDecimalInput(" 12.5 ")).toBe(12.5);
    expect(parseDecimalInput("-0.25")).toBe(-0.25);
    expect(parseDecimalInput("1e3")).toBe(1000);
    expect(parseDecimalInput(".5")).toBe(0.5);
    expect(parseDecimalInput("5.")).toBe(5);
  });

  it("rejects blank, malformed and non-finite input", () => {
    expect(parseDecimalInput(null)).toBeNull();
    expect(parseDecimalInput(undefined)).toBeNull();
    expect(parseDecimalInput("")).toBeNull();
    expect(parseDecimalInput("   ")).toBeNull();
    expect(parseDecimalInput("abc")).toBeNull();
    expect(parseDecimalInput("1,000")).toBeNull();
    expect(parseDecimalInput("0x10")).toBeNull();
    expect(parseDecimalInput("12abc")).toBeNull();
    expect(parseDecimalInput(Number.NaN)).toBeNull();
    expect(parseDecimalInput(Number.POSITIVE_INFINITY)).toBeNull();
  });

  it("rounds half-up to 6 decimal places", () => {
    expect(roundDecimal6(1.2345678)).toBe(1.234568);
    expect(roundDecimal6(-1.2345678)).toBe(-1.234568);
    expect(roundDecimal6(0.0000004)).toBe(0);
    expect(roundDecimal6(-0.0000004)).toBe(0);
    expect(roundDecimal6(12)).toBe(12);
  });
});

describe("NY datetime-local conversion", () => {
  it("converts winter EST wall time to RFC3339 UTC", () => {
    expect(nyLocalInputToRFC3339("2026-01-15T09:30")).toBe(
      "2026-01-15T14:30:00Z",
    );
    expect(nyLocalInputToRFC3339("2026-01-15T09:30:45")).toBe(
      "2026-01-15T14:30:45Z",
    );
  });

  it("converts summer EDT wall time to RFC3339 UTC", () => {
    expect(nyLocalInputToRFC3339("2026-07-15T09:30")).toBe(
      "2026-07-15T13:30:00Z",
    );
  });

  it("rejects malformed, invalid calendar and DST gap times", () => {
    expect(nyLocalInputToRFC3339("")).toBeNull();
    expect(nyLocalInputToRFC3339("not-a-date")).toBeNull();
    expect(nyLocalInputToRFC3339("2026-02-30T09:30")).toBeNull();
    expect(nyLocalInputToRFC3339("2026-01-15T24:00")).toBeNull();
    // 02:30 does not exist on spring-forward day.
    expect(nyLocalInputToRFC3339("2026-03-08T02:30")).toBeNull();
  });

  it("accepts the ambiguous fall-back hour and round-trips wall time", () => {
    const iso = nyLocalInputToRFC3339("2026-11-01T01:30");
    expect(iso).not.toBeNull();
    expect(rfc3339ToNyLocalInput(iso)).toBe("2026-11-01T01:30");
    expect(rfc3339ToNyLocalInput("2026-07-15T13:30:00Z")).toBe(
      "2026-07-15T09:30",
    );
    expect(rfc3339ToNyLocalInput("2026-01-15T14:30:00Z")).toBe(
      "2026-01-15T09:30",
    );
  });

  it("returns empty string for invalid rfc3339 input", () => {
    expect(rfc3339ToNyLocalInput(null)).toBe("");
    expect(rfc3339ToNyLocalInput("")).toBe("");
    expect(rfc3339ToNyLocalInput("2026-01-15")).toBe("");
    expect(rfc3339ToNyLocalInput("not-a-date")).toBe("");
  });
});

describe("parseTimestampInput", () => {
  it("accepts RFC3339 and datetime-local inputs and normalizes to UTC", () => {
    expect(parseTimestampInput("2026-01-15T14:30:00Z", NOW)).toEqual({
      ok: true,
      value: "2026-01-15T14:30:00Z",
    });
    // Explicit offset converts to UTC.
    expect(parseTimestampInput("2026-01-15T09:30:00-05:00", NOW)).toEqual({
      ok: true,
      value: "2026-01-15T14:30:00Z",
    });
    // Local datetime input is interpreted as NY (EST here).
    expect(parseTimestampInput("2026-01-15T07:00", NOW)).toEqual({
      ok: true,
      value: "2026-01-15T12:00:00Z",
    });
  });

  it("rejects blank, invalid and invalid-calendar timestamps", () => {
    expect(parseTimestampInput("", NOW)).toEqual({
      ok: false,
      message: "Date and time is required",
    });
    expect(parseTimestampInput("nope", NOW).ok).toBe(false);
    expect(parseTimestampInput("2026-02-30T10:00:00Z", NOW).ok).toBe(false);
    expect(parseTimestampInput("2026-02-30T10:00", NOW).ok).toBe(false);
    expect(parseTimestampInput("2026-01-15T25:00", NOW).ok).toBe(false);
  });

  it("rejects timestamps more than 24 hours in the future", () => {
    // NOW is 12:00Z = 07:00 EST on Jan 15. 07:00 Jan 16 is exactly +24h.
    expect(parseTimestampInput("2026-01-16T07:00", NOW).ok).toBe(true);
    const tooFar = parseTimestampInput("2026-01-16T07:01", NOW);
    expect(tooFar).toEqual({
      ok: false,
      message: "Timestamp cannot be more than 24 hours in the future",
    });
  });
});

describe("entryLevelWarnings / warningMessage", () => {
  it("returns no warnings for properly oriented levels", () => {
    expect(entryLevelWarnings("LONG", 100, 95, 110)).toEqual([]);
    expect(entryLevelWarnings("SHORT", 100, 105, 95)).toEqual([]);
  });

  it("warns on missing and mis-oriented levels in SL-then-TP order", () => {
    expect(entryLevelWarnings("LONG", 100, 100, 100)).toEqual([
      "SL_ABOVE_ENTRY",
      "TP_BELOW_ENTRY",
    ]);
    expect(entryLevelWarnings("LONG", 100, 105, 90)).toEqual([
      "SL_ABOVE_ENTRY",
      "TP_BELOW_ENTRY",
    ]);
    expect(entryLevelWarnings("SHORT", 100, 100, 100)).toEqual([
      "SL_BELOW_ENTRY",
      "TP_ABOVE_ENTRY",
    ]);
    expect(entryLevelWarnings("SHORT", 100, 90, 110)).toEqual([
      "SL_BELOW_ENTRY",
      "TP_ABOVE_ENTRY",
    ]);
    expect(entryLevelWarnings("LONG", 100, null, null)).toEqual([
      "MISSING_SL",
      "MISSING_TP",
    ]);
    expect(entryLevelWarnings("LONG", 100, 95, null)).toEqual(["MISSING_TP"]);
    expect(entryLevelWarnings("SHORT", 100, null, 95)).toEqual(["MISSING_SL"]);
  });

  it("maps warning codes to messages", () => {
    expect(warningMessage("SL_ABOVE_ENTRY")).toMatch(/Stop loss/);
    expect(warningMessage("MISSING_TP")).toMatch(/take profit/i);
    expect(warningMessage("MISSING_MARK")).toMatch(/mark price/i);
  });
});

describe("validateEntryCreate", () => {
  const base = {
    symbol: " aapl ",
    side: "LONG",
    quantity: "10",
    price: "190.1234567",
    executed_at: "2026-01-15T09:30", // 14:30Z EST, within 24h of NOW? NOW=12:00Z → 2.5h ahead
    stop_loss: "185",
    take_profit: "200",
  };

  it("normalizes a valid entry and reports no warnings", () => {
    const res = validateEntryCreate(base, NOW);
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toEqual({
      symbol: "AAPL",
      side: "LONG",
      quantity: 10,
      price: 190.123457,
      executed_at: "2026-01-15T14:30:00Z",
      commission: 0,
      stop_loss: 185,
      take_profit: 200,
    });
    expect(res.warnings).toEqual([]);
  });

  it("accepts RFC3339 timestamps and optional fields", () => {
    const res = validateEntryCreate(
      {
        ...base,
        executed_at: "2026-01-15T10:00:00Z",
        commission: "1.5",
        order_ref: " ord-1 ",
        external_id: " ext-1 ",
        source: "manual",
        notes: "  breakout  ",
        tags: "growth, tech ,growth",
      },
      NOW,
    );
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toMatchObject({
      executed_at: "2026-01-15T10:00:00Z",
      commission: 1.5,
      order_ref: "ord-1",
      external_id: "ext-1",
      source: "manual",
      notes: "breakout",
      tags: ["growth", "tech"],
    });
  });

  it("accepts missing SL/TP with warning codes and omits them from the payload", () => {
    const res = validateEntryCreate(
      { ...base, stop_loss: "", take_profit: null },
      NOW,
    );
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.warnings).toEqual(["MISSING_SL", "MISSING_TP"]);
    expect(res.value).not.toHaveProperty("stop_loss");
    expect(res.value).not.toHaveProperty("take_profit");
  });

  it("flags mis-oriented SL/TP as warnings without rejecting", () => {
    const long = validateEntryCreate(
      { ...base, side: "LONG", stop_loss: "200", take_profit: "180" },
      NOW,
    );
    expect(long.valid).toBe(true);
    expect(long.warnings).toEqual(["SL_ABOVE_ENTRY", "TP_BELOW_ENTRY"]);

    const short = validateEntryCreate(
      { ...base, side: "short", stop_loss: "180", take_profit: "200" },
      NOW,
    );
    expect(short.valid).toBe(true);
    expect(short.warnings).toEqual(["SL_BELOW_ENTRY", "TP_ABOVE_ENTRY"]);
    if (short.valid) expect(short.value.side).toBe("SHORT");
  });

  it("reports field errors for every invalid input", () => {
    const res = validateEntryCreate(
      {
        symbol: " ",
        side: "FLAT",
        quantity: "0",
        price: "-5",
        executed_at: "not-a-date",
        commission: "-1",
        stop_loss: "0",
        take_profit: "abc",
      },
      NOW,
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toEqual({
      symbol: "Symbol is required",
      side: "Side must be LONG or SHORT",
      quantity: "Quantity must be greater than 0",
      price: "Price must be greater than 0",
      commission: "Commission must be 0 or greater",
      stop_loss: "Stop loss must be greater than 0",
      take_profit: "Take profit must be a number",
      executed_at: "Enter a valid date and time",
    });
  });

  it("requires numeric fields and reports missing/invalid values", () => {
    const res = validateEntryCreate(
      {
        symbol: "MSFT",
        side: "LONG",
        quantity: "",
        price: "abc",
        executed_at: "",
        stop_loss: "-1",
      },
      NOW,
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toMatchObject({
      quantity: "Quantity is required",
      price: "Price must be a number",
      executed_at: "Executed at is required",
      stop_loss: "Stop loss must be greater than 0",
    });
  });

  it("validates optional source and future timestamps", () => {
    expect(
      validateEntryCreate({ ...base, source: "broker" }, NOW).errors.source,
    ).toBe("Source must be live, backtest or manual");
    expect(
      validateEntryCreate(
        { ...base, executed_at: "2026-01-17T09:00" },
        NOW,
      ).errors.executed_at,
    ).toBe("Timestamp cannot be more than 24 hours in the future");
  });
});

describe("validateEntryPatch", () => {
  const current = {
    side: "LONG" as const,
    price: 100,
    stop_loss: 95,
    take_profit: 110,
    initial_sl: 95,
    initial_tp: 110,
  };

  it("requires at least one field", () => {
    const res = validateEntryPatch({}, { current });
    expect(res.valid).toBe(false);
    expect(res.errors[FORM_ERROR_KEY]).toBe("No changes to save");
  });

  it("allows clearing stop_loss/take_profit/initial levels with null or empty", () => {
    const cleared = validateEntryPatch(
      { stop_loss: null, take_profit: "", initial_sl: null },
      { current, now: NOW },
    );
    expect(cleared.valid).toBe(true);
    if (!cleared.valid) return;
    expect(cleared.value).toEqual({
      stop_loss: null,
      take_profit: null,
      initial_sl: null,
    });
    expect(cleared.warnings).toEqual(["MISSING_SL", "MISSING_TP"]);
  });

  it("normalizes economic/level patches and computes merged warnings", () => {
    const res = validateEntryPatch(
      {
        price: "101.5",
        quantity: "5",
        commission: "0",
        executed_at: "2026-01-15T09:30",
        symbol: " msft ",
        side: "SHORT",
        notes: "",
        tags: ["a", "b"],
        stop_loss: "105",
        take_profit: "95",
        initial_sl: "104",
        initial_tp: "94",
      },
      { current, now: NOW },
    );
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toEqual({
      price: 101.5,
      quantity: 5,
      commission: 0,
      executed_at: "2026-01-15T14:30:00Z",
      symbol: "MSFT",
      side: "SHORT",
      notes: null,
      tags: ["a", "b"],
      stop_loss: 105,
      take_profit: 95,
      initial_sl: 104,
      initial_tp: 94,
    });
    // SHORT with SL 105 > 101.5 and TP 95 < 101.5 is correctly oriented.
    expect(res.warnings).toEqual([]);
  });

  it("uses current price/levels when only some fields change", () => {
    const res = validateEntryPatch(
      { take_profit: "99" },
      {
        current: {
          side: "LONG",
          price: 100,
          stop_loss: 95,
          take_profit: 110,
          initial_sl: 95,
          initial_tp: 110,
        },
        now: NOW,
      },
    );
    expect(res.valid).toBe(true);
    expect(res.warnings).toEqual(["TP_BELOW_ENTRY"]);
  });

  it("moves current SL when initial_sl matches the old initial level", () => {
    const res = validateEntryPatch(
      { initial_sl: "105" },
      {
        current: {
          side: "LONG",
          price: 100,
          stop_loss: 95,
          take_profit: 110,
          initial_sl: 95,
          initial_tp: 110,
        },
        now: NOW,
      },
    );
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toEqual({ initial_sl: 105 });
    expect(res.warnings).toEqual(["SL_ABOVE_ENTRY"]);
  });

  it("keeps current SL when it has moved away from initial_sl", () => {
    const res = validateEntryPatch(
      { initial_sl: "105" },
      {
        current: {
          side: "LONG",
          price: 100,
          stop_loss: 92,
          take_profit: 110,
          initial_sl: 95,
          initial_tp: 110,
        },
        now: NOW,
      },
    );
    expect(res.valid).toBe(true);
    expect(res.warnings).toEqual([]);
  });

  it("lets an explicit stop_loss override the initial auto-move", () => {
    const res = validateEntryPatch(
      { initial_sl: "105", stop_loss: "94" },
      {
        current: {
          side: "LONG",
          price: 100,
          stop_loss: 95,
          take_profit: 110,
          initial_sl: 95,
          initial_tp: 110,
        },
        now: NOW,
      },
    );
    expect(res.valid).toBe(true);
    expect(res.warnings).toEqual([]);
  });

  it("rejects invalid patch values", () => {
    const res = validateEntryPatch(
      {
        price: "0",
        quantity: "-1",
        commission: "-0.5",
        executed_at: "bad",
        symbol: "  ",
        side: "SIDEWAYS",
        stop_loss: "0",
        take_profit: "x",
        initial_sl: "-2",
        initial_tp: "0",
      },
      { current, now: NOW },
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toMatchObject({
      price: "Price must be greater than 0",
      quantity: "Quantity must be greater than 0",
      commission: "Commission must be 0 or greater",
      executed_at: "Enter a valid date and time",
      symbol: "Symbol is required",
      side: "Side must be LONG or SHORT",
      stop_loss: "Stop loss must be greater than 0",
      take_profit: "Take profit must be a number",
      initial_sl: "Initial stop loss must be greater than 0",
      initial_tp: "Initial take profit must be greater than 0",
    });
  });

  it("reports required errors for blank non-nullable patch fields", () => {
    const res = validateEntryPatch(
      { price: "", commission: null },
      { now: NOW },
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toMatchObject({
      price: "Price is required",
      commission: "Commission is required",
    });
  });

  it("returns no warnings when no current context is supplied", () => {
    const res = validateEntryPatch({ stop_loss: null }, { now: NOW });
    expect(res.valid).toBe(true);
    expect(res.warnings).toEqual([]);
  });
});

describe("validateExitCreate", () => {
  const base = {
    quantity: "5",
    price: "195.5",
    executed_at: "2026-01-15T09:30",
    entry_id: " entry-1 ",
  };

  it("normalizes a valid exit and defaults commission to 0", () => {
    const res = validateExitCreate(base, NOW);
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toEqual({
      quantity: 5,
      price: 195.5,
      executed_at: "2026-01-15T14:30:00Z",
      commission: 0,
      entry_id: "entry-1",
    });
  });

  it("accepts order_ref or symbol matchers and optional fields", () => {
    const byOrder = validateExitCreate(
      {
        ...base,
        entry_id: null,
        order_ref: " ord-9 ",
        commission: "2",
        reason: "tp",
        external_id: "ext-1",
        notes: "scale out",
        source: "manual",
      },
      NOW,
    );
    expect(byOrder.valid).toBe(true);
    if (!byOrder.valid) return;
    expect(byOrder.value).toMatchObject({
      order_ref: "ord-9",
      commission: 2,
      reason: "TP",
      external_id: "ext-1",
      notes: "scale out",
      source: "manual",
    });
    expect(byOrder.value).not.toHaveProperty("entry_id");

    const bySymbol = validateExitCreate(
      { ...base, entry_id: "", symbol: " aapl " },
      NOW,
    );
    expect(bySymbol.valid).toBe(true);
    if (bySymbol.valid) {
      expect(bySymbol.value.symbol).toBe("AAPL");
      expect(bySymbol.value).not.toHaveProperty("entry_id");
    }
  });

  it("requires a matcher", () => {
    const res = validateExitCreate(
      { ...base, entry_id: " ", order_ref: null, symbol: "" },
      NOW,
    );
    expect(res.valid).toBe(false);
    expect(res.errors[FORM_ERROR_KEY]).toMatch(/entry ID, order reference, or symbol/);
  });

  it("rejects invalid numeric, timestamp, reason and source values", () => {
    const res = validateExitCreate(
      {
        quantity: "0",
        price: "-3",
        executed_at: "bad",
        commission: "-1",
        symbol: "AAPL",
        reason: "TRAILING",
        source: "broker",
      },
      NOW,
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toEqual({
      quantity: "Quantity must be greater than 0",
      price: "Price must be greater than 0",
      commission: "Commission must be 0 or greater",
      executed_at: "Enter a valid date and time",
      reason: "Reason must be SL, TP, MANUAL or UNKNOWN",
      source: "Source must be live, backtest or manual",
    });
  });

  it("treats a blank reason as inferred", () => {
    const res = validateExitCreate({ ...base, reason: "" }, NOW);
    expect(res.valid).toBe(true);
    if (res.valid) expect(res.value).not.toHaveProperty("reason");
  });
});

describe("validateExitPatch", () => {
  it("normalizes a valid patch and clears notes with null", () => {
    const res = validateExitPatch(
      {
        price: "200",
        quantity: "3",
        commission: "0",
        executed_at: "2026-01-15T09:30",
        reason: "manual",
        notes: "",
      },
      NOW,
    );
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toEqual({
      price: 200,
      quantity: 3,
      commission: 0,
      executed_at: "2026-01-15T14:30:00Z",
      reason: "MANUAL",
      notes: null,
    });
  });

  it("requires at least one field and validates values", () => {
    const empty = validateExitPatch({}, NOW);
    expect(empty.valid).toBe(false);
    expect(empty.errors[FORM_ERROR_KEY]).toBe("No changes to save");

    const blankReason = validateExitPatch({ reason: "" }, NOW);
    expect(blankReason.valid).toBe(false);
    expect(blankReason.errors[FORM_ERROR_KEY]).toBe("No changes to save");

    const bad = validateExitPatch(
      {
        quantity: "0",
        price: "abc",
        commission: "-2",
        executed_at: "",
        reason: "OTHER",
      },
      NOW,
    );
    expect(bad.valid).toBe(false);
    expect(bad.errors).toEqual({
      quantity: "Quantity must be greater than 0",
      price: "Price must be a number",
      commission: "Commission must be 0 or greater",
      executed_at: "Executed at is required",
      reason: "Reason must be SL, TP, MANUAL or UNKNOWN",
    });
  });
});

describe("validateCashFlowCreate", () => {
  const base = {
    type: "DEPOSIT",
    amount: "1000",
    occurred_at: "2026-01-15T09:30",
  };

  it("validates and normalizes deposits", () => {
    const res = validateCashFlowCreate(base, NOW);
    expect(res.valid).toBe(true);
    if (!res.valid) return;
    expect(res.value).toEqual({
      type: "DEPOSIT",
      amount: 1000,
      occurred_at: "2026-01-15T14:30:00Z",
    });
  });

  it("enforces the cash-flow sign matrix", () => {
    const depositNegative = validateCashFlowCreate(
      { ...base, type: "DEPOSIT", amount: "-10" },
      NOW,
    );
    expect(depositNegative.valid).toBe(false);
    expect(depositNegative.errors.amount).toBe(
      "Deposit amount must be greater than 0",
    );
    expect(
      validateCashFlowCreate({ ...base, type: "DEPOSIT", amount: "0" }, NOW)
        .errors.amount,
    ).toBe("Deposit amount must be greater than 0");

    // WITHDRAWAL accepts either sign and is normalized to negative.
    const withdrawalPositive = validateCashFlowCreate(
      { ...base, type: "WITHDRAWAL", amount: "250" },
      NOW,
    );
    expect(withdrawalPositive.valid).toBe(true);
    if (withdrawalPositive.valid) {
      expect(withdrawalPositive.value.amount).toBe(-250);
    }
    const withdrawalNegative = validateCashFlowCreate(
      { ...base, type: "WITHDRAWAL", amount: "-250" },
      NOW,
    );
    expect(withdrawalNegative.valid).toBe(true);
    if (withdrawalNegative.valid) {
      expect(withdrawalNegative.value.amount).toBe(-250);
    }
    expect(
      validateCashFlowCreate({ ...base, type: "WITHDRAWAL", amount: "0" }, NOW)
        .errors.amount,
    ).toBe("Withdrawal amount must be non-zero");

    // DIVIDEND must be positive.
    const dividend = validateCashFlowCreate(
      { ...base, type: "DIVIDEND", amount: "12.5" },
      NOW,
    );
    expect(dividend.valid).toBe(true);
    expect(
      validateCashFlowCreate({ ...base, type: "DIVIDEND", amount: "-1" }, NOW)
        .errors.amount,
    ).toBe("Dividend amount must be greater than 0");
    expect(
      validateCashFlowCreate({ ...base, type: "DIVIDEND", amount: "0" }, NOW)
        .errors.amount,
    ).toBe("Dividend amount must be greater than 0");

    // ADJUSTMENT preserves either sign and rejects zero.
    const adjPositive = validateCashFlowCreate(
      { ...base, type: "ADJUSTMENT", amount: "5" },
      NOW,
    );
    expect(adjPositive.valid && adjPositive.value.amount).toBe(5);
    const adjNegative = validateCashFlowCreate(
      { ...base, type: "ADJUSTMENT", amount: "-5" },
      NOW,
    );
    expect(adjNegative.valid && adjNegative.value.amount).toBe(-5);
    expect(
      validateCashFlowCreate({ ...base, type: "ADJUSTMENT", amount: "0" }, NOW)
        .errors.amount,
    ).toBe("Adjustment amount must be non-zero");
  });

  it("normalizes optional symbol/note/external_id and validates type/amount/date", () => {
    const res = validateCashFlowCreate(
      {
        type: "adjustment",
        amount: " -25 ",
        occurred_at: "2026-01-15T10:00:00Z",
        symbol: " spy ",
        note: "  fee  ",
        external_id: " ext ",
      },
      NOW,
    );
    expect(res.valid).toBe(true);
    if (res.valid) {
      expect(res.value).toEqual({
        type: "ADJUSTMENT",
        amount: -25,
        occurred_at: "2026-01-15T10:00:00Z",
        symbol: "SPY",
        note: "fee",
        external_id: "ext",
      });
    }

    const bad = validateCashFlowCreate(
      { type: "TRANSFER", amount: "abc", occurred_at: "" },
      NOW,
    );
    expect(bad.valid).toBe(false);
    expect(bad.errors).toMatchObject({
      type: "Type must be DEPOSIT, WITHDRAWAL, DIVIDEND or ADJUSTMENT",
      amount: "Amount must be a number",
      occurred_at: "Occurred at is required",
    });

    const missing = validateCashFlowCreate(
      { type: "", amount: "", occurred_at: "" },
      NOW,
    );
    expect(missing.errors).toMatchObject({
      type: "Type is required",
      amount: "Amount is required",
    });
  });

  it("rejects amounts that round to zero at 6 dp", () => {
    const res = validateCashFlowCreate(
      { ...base, type: "ADJUSTMENT", amount: "0.0000004" },
      NOW,
    );
    expect(res.valid).toBe(false);
    expect(res.errors.amount).toBe("Adjustment amount must be non-zero");
  });
});

describe("validateCashFlowPatch", () => {
  it("uses the current type to validate and normalize amount-only patches", () => {
    const deposit = validateCashFlowPatch(
      { amount: "-50" },
      { currentType: "DEPOSIT", now: NOW },
    );
    expect(deposit.valid).toBe(false);
    expect(deposit.errors.amount).toBe("Deposit amount must be greater than 0");

    const withdrawal = validateCashFlowPatch(
      { amount: "50" },
      { currentType: "WITHDRAWAL", now: NOW },
    );
    expect(withdrawal.valid).toBe(true);
    if (withdrawal.valid) {
      expect(withdrawal.value).toEqual({ amount: -50 });
    }
  });

  it("applies a patched type to the patched amount", () => {
    const res = validateCashFlowPatch(
      { type: "WITHDRAWAL", amount: "-75" },
      { currentType: "DEPOSIT", now: NOW },
    );
    expect(res.valid).toBe(true);
    if (res.valid) {
      expect(res.value).toEqual({ type: "WITHDRAWAL", amount: -75 });
    }
  });

  it("falls back to non-zero validation when no type is known", () => {
    const res = validateCashFlowPatch({ amount: "10" }, { now: NOW });
    expect(res.valid).toBe(true);
    if (res.valid) expect(res.value.amount).toBe(10);
    const zero = validateCashFlowPatch({ amount: "0" }, { now: NOW });
    expect(zero.valid).toBe(false);
    expect(zero.errors.amount).toBe("Amount must be non-zero");
  });

  it("validates the merged stored amount when only type changes", () => {
    const res = validateCashFlowPatch(
      { type: "DEPOSIT" },
      { current: { type: "WITHDRAWAL", amount: -100 }, now: NOW },
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toEqual({
      amount: "Deposit amount must be greater than 0",
    });

    const ok = validateCashFlowPatch(
      { type: "DEPOSIT" },
      { currentType: "WITHDRAWAL", currentAmount: 100, now: NOW },
    );
    expect(ok.valid).toBe(true);
    if (ok.valid) expect(ok.value).toEqual({ type: "DEPOSIT" });
  });

  it("rejects negative amount-only patches using the current deposit type", () => {
    const res = validateCashFlowPatch(
      { amount: "-50" },
      { currentType: "DEPOSIT", currentAmount: 100, now: NOW },
    );
    expect(res.valid).toBe(false);
    expect(res.errors.amount).toBe("Deposit amount must be greater than 0");
  });

  it("does not emit a spurious amount error alongside an invalid type", () => {
    const res = validateCashFlowPatch(
      { type: "NOPE", amount: "-5" },
      { currentType: "DEPOSIT", currentAmount: 100, now: NOW },
    );
    expect(res.valid).toBe(false);
    expect(res.errors).toEqual({
      type: "Type must be DEPOSIT, WITHDRAWAL, DIVIDEND or ADJUSTMENT",
    });
  });

  it("supports clearing symbol/note and validates other fields", () => {
    const res = validateCashFlowPatch(
      {
        type: "DEPOSIT",
        amount: "10",
        occurred_at: "2026-01-15T09:30",
        symbol: "",
        note: " ",
      },
      { now: NOW },
    );
    expect(res.valid).toBe(true);
    if (res.valid) {
      expect(res.value).toEqual({
        type: "DEPOSIT",
        amount: 10,
        occurred_at: "2026-01-15T14:30:00Z",
        symbol: null,
        note: null,
      });
    }

    const empty = validateCashFlowPatch({}, { now: NOW });
    expect(empty.valid).toBe(false);
    expect(empty.errors[FORM_ERROR_KEY]).toBe("No changes to save");

    const bad = validateCashFlowPatch(
      { type: "NOPE", amount: "10", occurred_at: "bad" },
      { now: NOW },
    );
    expect(bad.valid).toBe(false);
    expect(bad.errors).toMatchObject({
      type: "Type must be DEPOSIT, WITHDRAWAL, DIVIDEND or ADJUSTMENT",
      occurred_at: "Enter a valid date and time",
    });
  });
});

describe("validateTrackerPatch", () => {
  it("normalizes notes, tags and archived", () => {
    const res = validateTrackerPatch({
      notes: "  thesis  ",
      tags: " momentum, swing , momentum ",
      archived: true,
    });
    expect(res.valid).toBe(true);
    if (res.valid) {
      expect(res.value).toEqual({
        notes: "thesis",
        tags: ["momentum", "swing"],
        archived: true,
      });
    }
  });

  it("clears notes and tags with empty values", () => {
    const res = validateTrackerPatch({ notes: "", tags: [] });
    expect(res.valid).toBe(true);
    if (res.valid) {
      expect(res.value).toEqual({ notes: null, tags: null });
    }
  });

  it("validates types and requires at least one field", () => {
    const empty = validateTrackerPatch({});
    expect(empty.valid).toBe(false);
    expect(empty.errors[FORM_ERROR_KEY]).toBe("No changes to save");

    const bad = validateTrackerPatch({
      archived: "yes" as unknown as boolean,
    });
    expect(bad.valid).toBe(false);
    expect(bad.errors.archived).toBe("Archived must be true or false");
  });
});

describe("validateDateRange", () => {
  it("allows blank, single-sided and ordered ranges", () => {
    expect(validateDateRange("", "")).toEqual({});
    expect(validateDateRange("2026-01-01", "")).toEqual({});
    expect(validateDateRange("", "2026-01-31")).toEqual({});
    expect(validateDateRange("2026-01-01", "2026-01-01")).toEqual({});
    expect(validateDateRange("2026-01-01", "2026-01-31")).toEqual({});
  });

  it("rejects inverted ranges on the to-date field", () => {
    expect(validateDateRange("2026-02-01", "2026-01-01")).toEqual({
      to: "To date must be on or after from date",
    });
  });

  it("rejects malformed and impossible dates", () => {
    expect(validateDateRange("01/02/2026", "")).toEqual({
      from: "Enter a valid date",
    });
    expect(validateDateRange("", "2026-02-30")).toEqual({
      to: "Enter a valid date",
    });
    expect(validateDateRange("2026-13-01", "2026-12-31")).toEqual({
      from: "Enter a valid date",
    });
  });
});

describe("normalizeTagsInput", () => {
  it("trims, drops blanks and dedupes", () => {
    expect(normalizeTagsInput(" a, b ,a, , c ")).toEqual(["a", "b", "c"]);
    expect(normalizeTagsInput([" x ", "", "x", "y"])).toEqual(["x", "y"]);
    expect(normalizeTagsInput("")).toBeNull();
    expect(normalizeTagsInput([])).toBeNull();
    expect(normalizeTagsInput(null)).toBeNull();
  });
});
