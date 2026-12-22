import type { ReactElement } from "react";
import { AlertCircle, RefreshCw } from "lucide-react";
import { cn } from "../lib/utils";

export interface ErrorBannerProps {
  message?: string | null;
  onRetry?: () => void;
  className?: string;
}

/** Inline error banner with optional retry action. Hidden when message is empty. */
export function ErrorBanner({
  message,
  onRetry,
  className,
}: ErrorBannerProps): ReactElement | null {
  if (!message) return null;
  return (
    <div
      role="alert"
      className={cn(
        "flex flex-col gap-3 rounded-md border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-800 sm:flex-row sm:items-center sm:justify-between",
        className,
      )}
    >
      <div className="flex items-start gap-2 sm:items-center">
        <AlertCircle
          className="mt-0.5 h-4 w-4 shrink-0 sm:mt-0"
          aria-hidden="true"
        />
        <span className="break-words">{message}</span>
      </div>
      {onRetry ? (
        <button
          type="button"
          onClick={onRetry}
          className="inline-flex min-h-10 shrink-0 items-center justify-center gap-1.5 rounded-md border border-red-300 bg-white px-3 py-1.5 text-xs font-medium text-red-800 hover:bg-red-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-red-500"
        >
          <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
          Retry
        </button>
      ) : null}
    </div>
  );
}
