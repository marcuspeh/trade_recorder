import type { ReactElement } from "react";
import { Link, Outlet } from "react-router-dom";
import { TrendingUp } from "lucide-react";

// App shell: header with a link back to the overview and a single main
// region. A skip-link sits at the top of the DOM for keyboard users. The
// header link and any nav controls keep >=40px touch targets for phones.
export function Layout(): ReactElement {
  return (
    <div className="flex min-h-screen flex-col bg-slate-50">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:absolute focus:left-3 focus:top-3 focus:z-50 focus:rounded-md focus:bg-slate-900 focus:px-3 focus:py-1.5 focus:text-sm focus:font-medium focus:text-white"
      >
        Skip to main content
      </a>
      <header className="sticky top-0 z-40 border-b border-slate-200 bg-white/95 backdrop-blur">
        <div className="mx-auto flex h-14 max-w-7xl items-center justify-between gap-4 px-4 sm:px-6">
          <nav aria-label="Primary" className="flex min-w-0 items-center">
            <Link
              to="/"
              className="inline-flex min-h-10 items-center gap-2 rounded-md px-1 text-base font-semibold tracking-tight text-slate-900 hover:text-blue-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-blue-500"
            >
              <span
                className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md bg-blue-600 text-white"
                aria-hidden="true"
              >
                <TrendingUp className="h-4 w-4" />
              </span>
              <span className="truncate">Trade Tracker</span>
            </Link>
          </nav>
          <span className="hidden shrink-0 text-xs text-slate-500 sm:inline">
            Times shown in ET
          </span>
        </div>
      </header>
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-7xl flex-1 px-4 py-6 focus:outline-none sm:px-6"
      >
        <Outlet />
      </main>
    </div>
  );
}
