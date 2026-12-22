import type { ReactElement, ReactNode } from "react";
import type { EntryStatus, Mode, Side } from "../api/types";
import { cn } from "../lib/utils";

export type PillTone = "info" | "positive" | "warning" | "neutral";

const PILL_TONES: Record<PillTone, string> = {
  info: "bg-blue-50 text-blue-700",
  positive: "bg-emerald-50 text-emerald-700",
  warning: "bg-amber-100 text-amber-800",
  neutral: "bg-slate-100 text-slate-700",
};

export function Pill({
  tone,
  title,
  children,
}: {
  tone: PillTone;
  title?: string;
  children: ReactNode;
}): ReactElement {
  return (
    <span
      title={title}
      className={cn(
        "inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium",
        PILL_TONES[tone],
      )}
    >
      {children}
    </span>
  );
}

export function ModeBadge({ mode }: { mode: Mode }): ReactElement {
  return (
    <Pill tone={mode === "live" ? "info" : "neutral"}>
      {mode === "live" ? "Live" : "Backtest"}
    </Pill>
  );
}

export function SideBadge({ side }: { side: Side }): ReactElement {
  return (
    <Pill tone={side === "LONG" ? "info" : "neutral"}>
      {side === "LONG" ? "Long" : "Short"}
    </Pill>
  );
}

export function EntryStatusBadge({
  status,
}: {
  status: EntryStatus;
}): ReactElement {
  if (status === "PARTIALLY_CLOSED") {
    return <Pill tone="warning">Partially closed</Pill>;
  }
  return <Pill tone="neutral">{status === "OPEN" ? "Open" : "Closed"}</Pill>;
}
