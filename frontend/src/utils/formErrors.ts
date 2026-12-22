// Map typed API errors onto inline form state.
//
// The backend error envelope is {"error", "message", "details"}:
//   - 400 validation errors carry details {"field": "<request field>"};
//     those are attached to the matching form input when the field is known.
//   - 409 conflicts and 422 business-rule errors (e.g. over-closing) carry no
//     field, or carry quantities in details; they surface as a general inline
//     error (extractErrorMessage already folds over-closing quantities in).
//   - unknown/transport errors also surface as a general inline error.

import { ApiError, extractErrorMessage } from "../api/client";
import type { FieldErrors } from "./validation";

export interface ServerErrorMapping {
  fieldErrors: FieldErrors;
  generalMessage: string | null;
}

export function mapServerError(
  err: unknown,
  fieldNames: readonly string[],
): ServerErrorMapping {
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
