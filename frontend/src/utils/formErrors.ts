// Map typed API errors onto inline form state.
//
// The backend error envelope is {"error", "message", "details"}:
//   - 400 validation errors carry details {"field": "<request field>"};
//     those are attached to the matching form input when the field is known.
//   - 422 business-rule errors carry quantities in details:
//       * over_closing: requested_quantity, available_quantity, entries
//       * exit_quantity_exceeds_entry: exit_id, entry_id, requested_quantity,
//         available_quantity
//       * entry_quantity_below_exits: entry_id, requested_quantity,
//         closed_quantity
//       * entry_has_exits: entry_id, active_exits
//     Quantity bounds attach to the `quantity` form field when the form has
//     one (explicit available/closed quantity in the message); entry_has_exits
//     and other 422s surface as a general inline error.
//   - 409 conflicts and unknown/transport errors surface as a general inline
//     error (extractErrorMessage already folds over-closing quantities in).

import { ApiError, extractErrorMessage } from "../api/client";
import type { FieldErrors } from "./validation";

export interface ServerErrorMapping {
  fieldErrors: FieldErrors;
  generalMessage: string | null;
}

function detailString(
  details: Record<string, unknown> | null | undefined,
  key: string,
): string | null {
  if (!details) return null;
  const value = details[key];
  if (typeof value === "string" && value.trim() !== "") return value.trim();
  if (typeof value === "number" && Number.isFinite(value)) return String(value);
  return null;
}

function overClosingMessage(err: ApiError): string {
  const requested = detailString(err.details, "requested_quantity");
  const available = detailString(err.details, "available_quantity");
  if (requested !== null && available !== null) {
    return `Requested quantity ${requested} exceeds available quantity ${available}.`;
  }
  if (available !== null) {
    return `Quantity exceeds available quantity ${available}.`;
  }
  return extractErrorMessage(err);
}

function exitQuantityMessage(err: ApiError): string {
  const requested = detailString(err.details, "requested_quantity");
  const available = detailString(err.details, "available_quantity");
  if (requested !== null && available !== null) {
    return `Exit quantity ${requested} exceeds available quantity ${available} for this entry.`;
  }
  if (available !== null) {
    return `Exit quantity exceeds available quantity ${available} for this entry.`;
  }
  return extractErrorMessage(err);
}

function entryQuantityBelowExitsMessage(err: ApiError): string {
  const requested = detailString(err.details, "requested_quantity");
  const closed = detailString(err.details, "closed_quantity");
  if (closed !== null) {
    return requested !== null
      ? `Quantity ${requested} is below the already-exited quantity ${closed}.`
      : `Quantity cannot be below the already-exited quantity ${closed}.`;
  }
  return extractErrorMessage(err);
}

export function mapServerError(
  err: unknown,
  fieldNames: readonly string[],
): ServerErrorMapping {
  if (err instanceof ApiError && err.status === 422) {
    const hasQuantity = fieldNames.includes("quantity");
    if (err.error === "over_closing" && hasQuantity) {
      return {
        fieldErrors: { quantity: overClosingMessage(err) },
        generalMessage: null,
      };
    }
    if (err.error === "exit_quantity_exceeds_entry" && hasQuantity) {
      return {
        fieldErrors: { quantity: exitQuantityMessage(err) },
        generalMessage: null,
      };
    }
    if (err.error === "entry_quantity_below_exits" && hasQuantity) {
      return {
        fieldErrors: { quantity: entryQuantityBelowExitsMessage(err) },
        generalMessage: null,
      };
    }
    if (err.error === "entry_has_exits") {
      const activeExits = detailString(err.details, "active_exits");
      if (activeExits !== null) {
        return {
          fieldErrors: {},
          generalMessage: `Entry has ${activeExits} active exit(s) and cannot be deleted. Delete its exits first.`,
        };
      }
      return { fieldErrors: {}, generalMessage: extractErrorMessage(err) };
    }
  }

  const message = extractErrorMessage(err);
  const field = err instanceof ApiError ? err.details?.field : undefined;
  if (typeof field === "string" && fieldNames.includes(field)) {
    return {
      fieldErrors: { [field]: message },
      // 422 business rules may still include an envelope message alongside a
      // field hint; keep it visible above the form.
      generalMessage:
        err instanceof ApiError && err.status === 422 ? message : null,
    };
  }
  return { fieldErrors: {}, generalMessage: message };
}
