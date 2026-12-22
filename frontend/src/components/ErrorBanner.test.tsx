import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ErrorBanner } from "./ErrorBanner";

describe("ErrorBanner", () => {
  it("renders a role=alert message and optional retry button", () => {
    const onRetry = vi.fn();
    render(<ErrorBanner message="Could not load trackers" onRetry={onRetry} />);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Could not load trackers",
    );
    const retry = screen.getByRole("button", { name: "Retry" });
    expect(retry.className).toContain("min-h-10");
    fireEvent.click(retry);
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("omits the retry button when no handler is supplied", () => {
    render(<ErrorBanner message="Something failed" />);
    expect(screen.getByRole("alert")).toHaveTextContent("Something failed");
    expect(
      screen.queryByRole("button", { name: "Retry" }),
    ).not.toBeInTheDocument();
  });

  it("renders nothing when the message is empty or missing", () => {
    const { container, rerender } = render(<ErrorBanner message="" />);
    expect(container).toBeEmptyDOMElement();
    rerender(<ErrorBanner message={null} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<ErrorBanner />);
    expect(container).toBeEmptyDOMElement();
  });
});
