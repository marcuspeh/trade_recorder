import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { Layout } from "./Layout";

describe("Layout", () => {
  it("renders the header nav, skip link and routed content", () => {
    render(
      <MemoryRouter initialEntries={["/"]}>
        <Routes>
          <Route element={<Layout />}>
            <Route index element={<p>Overview content</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );

    const skip = screen.getByRole("link", { name: "Skip to main content" });
    expect(skip).toHaveAttribute("href", "#main-content");

    const navigation = screen.getByRole("navigation", { name: "Primary" });
    const home = navigation.querySelector("a");
    expect(home).not.toBeNull();
    expect(home).toHaveAttribute("href", "/");
    expect(home).toHaveTextContent("Trade Tracker");
    expect(home?.className).toContain("min-h-10");

    expect(screen.getByText("Times shown in ET")).toBeInTheDocument();
    const main = screen.getByRole("main");
    expect(main).toHaveAttribute("id", "main-content");
    expect(main).toHaveTextContent("Overview content");
  });
});
