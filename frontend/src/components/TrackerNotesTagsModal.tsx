import { useRef, useState } from "react";
import type { FormEvent, ReactElement } from "react";
import { toast } from "sonner";
import type { TrackerDetail } from "../api/types";
import { usePatchTracker } from "../hooks/mutations";
import { mapServerError } from "../utils/formErrors";
import {
  FORM_ERROR_KEY,
  normalizeTagsInput,
  validateTrackerPatch,
  type FieldErrors,
  type TrackerPatchFormValues,
} from "../utils/validation";
import { ErrorBanner } from "./ErrorBanner";
import { Button } from "./ui/Button";
import { Input, Textarea } from "./ui/Input";
import { Modal } from "./ui/Modal";

const TRACKER_PATCH_FIELDS = ["notes", "tags", "archived"] as const;

function stringsEqual(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value, index) => value === b[index]);
}

function normalizeNullableText(raw: string | null | undefined): string | null {
  if (raw === null || raw === undefined) return null;
  const trimmed = raw.trim();
  return trimmed === "" ? null : trimmed;
}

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

export function TrackerNotesTagsModal({
  tracker,
  onClose,
}: {
  tracker: TrackerDetail;
  onClose: () => void;
}): ReactElement {
  const patchMutation = usePatchTracker();
  const [notes, setNotes] = useState(tracker.notes ?? "");
  const [tags, setTags] = useState((tracker.tags ?? []).join(", "));
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const pending = patchMutation.isPending;

  function clearError(field: "notes" | "tags"): void {
    if (fieldErrors[field] !== undefined) {
      setFieldErrors((prev) => {
        if (prev[field] === undefined) return prev;
        const next = { ...prev };
        delete next[field];
        return next;
      });
    }
    if (formError !== null) setFormError(null);
  }

  function handleClose(): void {
    if (!pending) onClose();
  }

  function buildPatchInput(): TrackerPatchFormValues {
    const patchInput: TrackerPatchFormValues = {};
    if (normalizeNullableText(notes) !== normalizeNullableText(tracker.notes)) {
      patchInput.notes = notes;
    }
    const normalizedTags = normalizeTagsInput(tags) ?? [];
    const normalizedTrackerTags = normalizeTagsInput(tracker.tags) ?? [];
    if (!stringsEqual(normalizedTags, normalizedTrackerTags)) {
      patchInput.tags = tags;
    }
    return patchInput;
  }

  async function handleSubmit(): Promise<void> {
    if (submittingRef.current) return;
    const result = validateTrackerPatch(buildPatchInput());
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
        id: tracker.id,
        body: result.value,
      });
      toast.success("Notes and tags updated");
      onClose();
    } catch (err) {
      const mapped = mapServerError(err, TRACKER_PATCH_FIELDS);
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
      title="Edit notes & tags"
      description="Update the tracker notes and tags; only changed fields are saved."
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
        <Textarea
          label="Notes"
          rows={4}
          value={notes}
          error={fieldErrors.notes}
          hint="Leave blank to clear notes."
          onChange={(event) => {
            setNotes(event.target.value);
            clearError("notes");
          }}
        />
        <Input
          label="Tags"
          autoComplete="off"
          placeholder="momentum, swing"
          value={tags}
          error={fieldErrors.tags}
          hint="Comma-separated; whitespace is trimmed and duplicates are removed. Clear to remove all tags."
          onChange={(event) => {
            setTags(event.target.value);
            clearError("tags");
          }}
        />
      </form>
    </Modal>
  );
}
