import type { ReactElement } from "react";
import { Link, Outlet } from "react-router-dom";

// App shell: header with a link back to the overview and a single main
// region. A skip-link sits at the top of the DOM for keyboard users.
export function Layout(): ReactElement {
  return (
    <div className="min-h-screen bg-slate-50">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:absolute focus:left-3 focus:top-3 focus:z-50 focus:rounded-md focus:bg-slate-900 focus:px-3 focus:py-1.5 focus:text-sm focus:font-medium focus:text-white"
      >
        Skip to main content
      </a>
      <header className="border-b border-slate-200 bg-white">
        <div className="mx-auto flex h-14 max-w-7xl items-center px-4">
          <Link to="/" className="text-base font-semibold tracking-tight text-slate-900">
            Trade Tracker
          </Link>
        </div>
      </header>
      <main id="main-content" tabIndex={-1} className="mx-auto max-w-7xl px-4 py-6 focus:outline-none">
        <Outlet />
      </main>
    </div>
  );
}
