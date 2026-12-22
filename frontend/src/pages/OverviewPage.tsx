import type { ReactElement } from "react";

export function OverviewPage(): ReactElement {
  return (
    <section className="space-y-3">
      <h1 className="text-2xl font-semibold tracking-tight">Overview</h1>
      <p className="text-sm text-slate-600">
        Aggregate performance and the tracker list will appear here.
      </p>
    </section>
  );
}
