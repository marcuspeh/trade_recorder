import type { ReactElement } from "react";
import { Link, useParams } from "react-router-dom";

export function TrackerDetailPage(): ReactElement {
  const { id } = useParams<{ id: string }>();

  return (
    <section className="space-y-3">
      <Link to="/" className="text-sm font-medium text-slate-600 hover:text-slate-900">
        Back to overview
      </Link>
      <h1 className="text-2xl font-semibold tracking-tight">Tracker {id}</h1>
      <p className="text-sm text-slate-600">
        Positions, trades, ledger, and audit tabs will appear here.
      </p>
    </section>
  );
}
