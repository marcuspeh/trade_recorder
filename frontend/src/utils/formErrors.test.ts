import { describe, expect, it } from "vitest";
import { ApiError } from "../api/client";
import { mapServerError } from "./formErrors";

describe("mapServerError", () => {
  it("maps 400 validation errors to known fields and general errors otherwise", () => {
    const err = new ApiError(400, "validation_error", "quantity must be > 0", {
      field: "quantity",
    });
    expect(mapServerError(err, ["quantity", "price"])).toEqual({
      fieldErrors: { quantity: "quantity must be > 0" },
      generalMessage: null,
    });
    expect(mapServerError(err, ["price"])).toEqual({
      fieldErrors: {},
      generalMessage: "quantity must be > 0",
    });
  });

  it("maps 422 over_closing to the quantity field with available quantity when present", () => {
    const err = new ApiError(
      422,
      "over_closing",
      "over-closing: requested 10, available 2",
      { requested_quantity: "10", available_quantity: "2", entries: [] },
    );
    expect(mapServerError(err, ["quantity", "price"])).toEqual({
      fieldErrors: {
        quantity: "Requested quantity 10 exceeds available quantity 2.",
      },
      generalMessage: null,
    });
    // Forms without a quantity field (e.g. cash ledger) still get a general
    // message with the over-closing quantities folded in.
    expect(mapServerError(err, ["amount"])).toEqual({
      fieldErrors: {},
      generalMessage: "over-closing: requested 10, available 2",
    });
  });

  it("uses available_quantity alone when requested_quantity is absent", () => {
    const err = new ApiError(422, "over_closing", "over-closing", {
      available_quantity: "3.5",
    });
    expect(mapServerError(err, ["quantity"])).toEqual({
      fieldErrors: {
        quantity: "Quantity exceeds available quantity 3.5.",
      },
      generalMessage: null,
    });
  });

  it("maps 422 exit_quantity_exceeds_entry to quantity with available quantity", () => {
    const err = new ApiError(
      422,
      "exit_quantity_exceeds_entry",
      "exit quantity 20 exceeds available 5 for entry e1",
      {
        exit_id: "x1",
        entry_id: "e1",
        requested_quantity: "20",
        available_quantity: "5",
      },
    );
    expect(mapServerError(err, ["quantity", "price"])).toEqual({
      fieldErrors: {
        quantity:
          "Exit quantity 20 exceeds available quantity 5 for this entry.",
      },
      generalMessage: null,
    });
  });

  it("maps 422 entry_quantity_below_exits to quantity with closed quantity", () => {
    const err = new ApiError(
      422,
      "entry_quantity_below_exits",
      "entry quantity 2 is below closed quantity 6",
      {
        entry_id: "e1",
        requested_quantity: "2",
        closed_quantity: "6",
      },
    );
    expect(mapServerError(err, ["quantity"])).toEqual({
      fieldErrors: {
        quantity: "Quantity 2 is below the already-exited quantity 6.",
      },
      generalMessage: null,
    });
  });

  it("maps 422 entry_has_exits to a general message with active exit count", () => {
    const err = new ApiError(
      422,
      "entry_has_exits",
      "entry e1 has 2 active exit(s) and cannot be deleted",
      { entry_id: "e1", active_exits: 2 },
    );
    expect(mapServerError(err, [])).toEqual({
      fieldErrors: {},
      generalMessage:
        "Entry has 2 active exit(s) and cannot be deleted. Delete its exits first.",
    });
  });

  it("keeps 409 conflicts and transport errors as general messages", () => {
    const conflict = new ApiError(
      409,
      "idempotency_conflict",
      "Idempotency-Key was already used with a different request",
    );
    expect(mapServerError(conflict, ["quantity"])).toEqual({
      fieldErrors: {},
      generalMessage:
        "Idempotency-Key was already used with a different request",
    });

    const network = new ApiError(0, "network_error", "Network error");
    expect(mapServerError(network, ["quantity"])).toEqual({
      fieldErrors: {},
      generalMessage: "Network error",
    });
  });
});
