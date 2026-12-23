import { useMemo } from "react";
import type { ReactElement } from "react";
import { extractErrorMessage } from "../api/client";
import type {
  AuditAction,
  AuditEntityType,
  AuditEntry,
  JsonValue,
} from "../api/types";
import { useAudit } from "../hooks/queries";
import { EMPTY_VALUE, formatNY } from "../lib/format";
import { Pill, type PillTone } from "./Badges";
import { ErrorBanner } from "./ErrorBanner";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "./ResponsiveTable";

// Audit history tab: every CREATE/UPDATE/DELETE audit row for a tracker,
// newest first (the backend returns rows ordered by (at, id) ASC). Each row
// renders a field-level diff of the before/after snapshots rather than a raw
// JSON blob.

const ACTION_TONES: Record<AuditAction, PillTone> = {
  CREATE: "positive",
  UPDATE: "info",
  DELETE: "warning",
};

const ENTITY_LABELS: Record<AuditEntityType, string> = {
  tracker: "Tracker",
  entry: "Entry",
  exit: "Exit",
  cash_flow: "Cash flow",
};

type JsonObject = { [key: string]: JsonValue };

function LoadingPanel({ message }: { message: string }): ReactElement {
  return (
    <div
      role="status"
      className="rounded-lg border border-slate-200 bg-white px-4 py-8 text-center text-sm text-slate-500"
    >
      {message}
    </div>
  );
}

function isJsonObject(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function normalizeValue(value: JsonValue | undefined): JsonValue {
  return value === undefined ? null : value;
}

// Recursively sort object keys so nested values render deterministically.
function canonicalize(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonicalize);
  if (isJsonObject(value)) {
    const sorted: Record<string, unknown> = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = canonicalize(value[key]);
    }
    return sorted;
  }
  return value;
}

function canonicalKey(value: JsonValue | undefined): string {
  return JSON.stringify(canonicalize(normalizeValue(value))) ?? "null";
}

function prettyStableJson(value: JsonValue | undefined): string {
  return (
    JSON.stringify(canonicalize(normalizeValue(value)), null, 2) ?? "null"
  );
}

function formatPrimitive(value: string | number | boolean | null): string {
  if (value === null) return "null";
  if (typeof value === "string") return value === "" ? '""' : value;
  if (typeof value === "number") return String(value);
  return value ? "true" : "false";
}

function abbreviateId(id: string): string {
  if (id.length <= 12) return id;
  return `${id.slice(0, 8)}…`;
}

interface SnapshotField {
  name: string;
  value: JsonValue;
}

function snapshotFields(snapshot: JsonValue | undefined): SnapshotField[] | null {
  const value = normalizeValue(snapshot);
  if (!isJsonObject(value)) return null;
  return Object.keys(value)
    .sort()
    .map((name) => ({ name, value: value[name] }));
}

type DiffChange = "added" | "changed" | "removed";

interface DiffField {
  name: string;
  change: DiffChange;
  before: JsonValue | undefined;
  after: JsonValue | undefined;
}

function buildUpdateDiff(
  before: JsonValue | undefined,
  after: JsonValue | undefined,
): DiffField[] {
  const beforeValue = normalizeValue(before);
  const afterValue = normalizeValue(after);
  if (isJsonObject(beforeValue) && isJsonObject(afterValue)) {
    const names = Array.from(
      new Set([...Object.keys(beforeValue), ...Object.keys(afterValue)]),
    ).sort();
    const rows: DiffField[] = [];
    for (const name of names) {
      const hasBefore = Object.prototype.hasOwnProperty.call(beforeValue, name);
      const hasAfter = Object.prototype.hasOwnProperty.call(afterValue, name);
      if (hasBefore && hasAfter) {
        if (canonicalKey(beforeValue[name]) === canonicalKey(afterValue[name])) {
          continue;
        }
        rows.push({
          name,
          change: "changed",
          before: beforeValue[name],
          after: afterValue[name],
        });
      } else if (hasAfter) {
        rows.push({
          name,
          change: "added",
          before: undefined,
          after: afterValue[name],
        });
      } else {
        rows.push({
          name,
          change: "removed",
          before: beforeValue[name],
          after: undefined,
        });
      }
    }
    return rows;
  }
  if (canonicalKey(beforeValue) === canonicalKey(afterValue)) return [];
  return [
    {
      name: "value",
      change: "changed",
      before: beforeValue,
      after: afterValue,
    },
  ];
}

function ValueView({
  value,
  absent = false,
}: {
  value: JsonValue | undefined;
  absent?: boolean;
}): ReactElement {
  if (absent) {
    return (
      <span className="text-slate-400" title="Field not present">
        {EMPTY_VALUE}
      </span>
    );
  }
  const normalized = normalizeValue(value);
  if (normalized === null) {
    return <span className="italic text-slate-500">null</span>;
  }
  if (typeof normalized === "object") {
    return (
      <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-words rounded bg-white p-1.5 font-mono text-[11px] leading-snug text-slate-700">
        {prettyStableJson(normalized)}
      </pre>
    );
  }
  return (
    <span className="break-words font-mono text-slate-800">
      {formatPrimitive(normalized)}
    </span>
  );
}

function SnapshotView({
  snapshot,
}: {
  snapshot: JsonValue | undefined;
}): ReactElement {
  const fields = snapshotFields(snapshot);
  if (fields === null) {
    const normalized = normalizeValue(snapshot);
    if (normalized === null) {
      return <span className="text-xs text-slate-500">No snapshot data.</span>;
    }
    return <ValueView value={normalized} />;
  }
  if (fields.length === 0) {
    return <span className="text-xs text-slate-500">Empty snapshot.</span>;
  }
  return (
    <dl className="space-y-1">
      {fields.map((field) => (
        <div key={field.name} className="text-xs">
          <dt className="break-all font-mono font-medium text-slate-600">
            {field.name}
          </dt>
          <dd className="mt-0.5 min-w-0">
            <ValueView value={field.value} />
          </dd>
        </div>
      ))}
    </dl>
  );
}

const DIFF_LABELS: Record<DiffChange, string> = {
  added: "added",
  changed: "changed",
  removed: "removed",
};

function UpdateDiffView({ rows }: { rows: DiffField[] }): ReactElement {
  if (rows.length === 0) {
    return <span className="text-xs text-slate-500">No field changes.</span>;
  }
  return (
    <ul className="space-y-2" aria-label="Changed fields">
      {rows.map((row) => (
        <li
          key={row.name}
          className="rounded-md border border-slate-200 bg-slate-50 p-2 text-xs"
        >
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="break-all font-mono font-medium text-slate-800">
              {row.name}
            </span>
            <span className="text-[11px] uppercase tracking-wide text-slate-500">
              {DIFF_LABELS[row.change]}
            </span>
          </div>
          <div className="mt-1 flex flex-wrap items-start gap-1.5">
            <div className="min-w-0">
              <span className="sr-only">before: </span>
              <ValueView value={row.before} absent={row.change === "added"} />
            </div>
            <span aria-hidden="true" className="pt-0.5 text-slate-400">
              →
            </span>
            <div className="min-w-0">
              <span className="sr-only">after: </span>
              <ValueView value={row.after} absent={row.change === "removed"} />
            </div>
          </div>
        </li>
      ))}
    </ul>
  );
}

function AuditDiff({ entry }: { entry: AuditEntry }): ReactElement {
  if (entry.action === "UPDATE") {
    return <UpdateDiffView rows={buildUpdateDiff(entry.before, entry.after)} />;
  }
  if (entry.action === "DELETE") {
    return <SnapshotView snapshot={entry.before} />;
  }
  return <SnapshotView snapshot={entry.after} />;
}

function compareNewestFirst(a: AuditEntry, b: AuditEntry): number {
  const aTime = Date.parse(a.at);
  const bTime = Date.parse(b.at);
  if (!Number.isNaN(aTime) && !Number.isNaN(bTime)) {
    if (aTime !== bTime) return bTime - aTime;
  } else if (a.at !== b.at) {
    return a.at < b.at ? 1 : -1;
  }
  if (a.id === b.id) return 0;
  return a.id < b.id ? 1 : -1;
}

function buildColumns(): ResponsiveTableColumn<AuditEntry>[] {
  return [
    {
      key: "at",
      header: "When",
      primary: true,
      className: "align-top",
      render: (row) => (
        <span className="whitespace-nowrap tabular-nums">
          {formatNY(row.at, { seconds: true })}
        </span>
      ),
    },
    {
      key: "action",
      header: "Action",
      className: "align-top",
      render: (row) => (
        <Pill tone={ACTION_TONES[row.action] ?? "neutral"}>{row.action}</Pill>
      ),
    },
    {
      key: "entity",
      header: "Entity",
      className: "align-top",
      render: (row) => (
        <div className="space-y-0.5">
          <div className="text-xs font-medium uppercase tracking-wide text-slate-500">
            {ENTITY_LABELS[row.entity_type] ?? row.entity_type}
          </div>
          <span
            className="font-mono text-xs text-slate-700"
            title={row.entity_id}
            aria-label={row.entity_id}
          >
            {abbreviateId(row.entity_id)}
          </span>
        </div>
      ),
    },
    {
      key: "actor",
      header: "Actor",
      className: "align-top",
      render: (row) => <Pill tone="neutral">{row.actor}</Pill>,
    },
    {
      key: "changes",
      header: "Changes",
      mobileLabel: "Changes",
      className: "align-top text-left",
      render: (row) => <AuditDiff entry={row} />,
    },
  ];
}

export function AuditTab({
  trackerId,
}: {
  trackerId: string;
}): ReactElement {
  const auditQuery = useAudit({ tracker_id: trackerId });
  const entries = useMemo(
    () => [...(auditQuery.data?.audit ?? [])].sort(compareNewestFirst),
    [auditQuery.data],
  );
  const columns = useMemo(() => buildColumns(), []);

  let body: ReactElement;
  if (auditQuery.isLoading && !auditQuery.data) {
    body = <LoadingPanel message="Loading audit history…" />;
  } else if (auditQuery.isError && !auditQuery.data) {
    body = (
      <ErrorBanner
        message={extractErrorMessage(auditQuery.error)}
        onRetry={() => void auditQuery.refetch()}
      />
    );
  } else if (!auditQuery.data) {
    body = <LoadingPanel message="Loading audit history…" />;
  } else {
    body = (
      <>
        {auditQuery.isError ? (
          <ErrorBanner
            message={extractErrorMessage(auditQuery.error)}
            onRetry={() => void auditQuery.refetch()}
          />
        ) : null}
        <ResponsiveTable
          columns={columns}
          rows={entries}
          rowKey={(row) => row.id}
          caption="Audit history"
          emptyMessage="No audit history yet."
        />
      </>
    );
  }

  return (
    <section aria-label="Audit history" className="space-y-4">
      <div>
        <h2 className="text-lg font-semibold tracking-tight text-slate-900">
          Audit history
        </h2>
        <p className="text-sm text-slate-600">
          Recorded creates, updates and deletes for this tracker, newest
          first.
        </p>
      </div>
      {body}
    </section>
  );
}
