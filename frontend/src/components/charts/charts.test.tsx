import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { EquityRow, MonthlyReturn } from "../../api/types";
import { DrawdownChart } from "./DrawdownChart";
import { EquityChart } from "./EquityChart";
import { MonthlyReturnsGrid } from "./MonthlyReturnsGrid";

function makeRow(overrides: Partial<EquityRow>): EquityRow {
  return {
    trade_date: "2026-01-02",
    cash: 10000,
    positions_value: 0,
    equity: 10000,
    external_flow: 0,
    daily_return: 0,
    cumulative_twr: 0,
    drawdown: 0,
    flags: [],
    ...overrides,
  };
}

const rows: EquityRow[] = [
  makeRow({
    trade_date: "2026-01-02",
    equity: 10000,
    external_flow: 10000,
    cumulative_twr: 0,
    drawdown: 0,
  }),
  makeRow({
    trade_date: "2026-01-03",
    equity: 10200,
    cumulative_twr: 0.02,
    drawdown: 0,
  }),
  makeRow({
    trade_date: "2026-01-04",
    equity: 9690,
    external_flow: -500,
    cumulative_twr: 0.015,
    drawdown: -0.05,
  }),
  makeRow({
    trade_date: "2026-01-05",
    equity: 9890,
    cumulative_twr: 0.035,
    drawdown: -0.03,
  }),
];

describe("EquityChart", () => {
  it("renders an empty state when there are no rows", () => {
    render(<EquityChart rows={[]} height={200} />);
    expect(screen.getByRole("status")).toHaveTextContent("No equity data yet.");
    expect(screen.queryByRole("figure")).not.toBeInTheDocument();
  });

  it("renders the TWR line, legend and deposit/withdrawal markers", () => {
    const { container } = render(
      <EquityChart rows={rows} width={640} height={280} />,
    );
    expect(screen.getByRole("figure")).toBeInTheDocument();
    expect(screen.getByText("Cumulative TWR")).toBeInTheDocument();
    expect(screen.getByText("Deposit")).toBeInTheDocument();
    expect(screen.getByText("Withdrawal")).toBeInTheDocument();
    expect(container.querySelector("svg")).not.toBeNull();

    const markers = screen.getAllByTestId("equity-flow-marker");
    expect(markers).toHaveLength(2);
    expect(markers[0]).toHaveAttribute("data-flow", "deposit");
    expect(markers[1]).toHaveAttribute("data-flow", "withdrawal");
    expect(markers[0].querySelector("polygon")).not.toBeNull();
  });

  it("renders inside a responsive container when no width is given", () => {
    const { container } = render(<EquityChart rows={rows} height={240} />);
    expect(container.querySelector(".recharts-responsive-container")).not.toBeNull();
    expect(screen.getAllByTestId("equity-flow-marker")).toHaveLength(2);
  });
});

describe("DrawdownChart", () => {
  it("renders an empty state when there are no rows", () => {
    render(<DrawdownChart rows={[]} height={160} />);
    expect(screen.getByRole("status")).toHaveTextContent(
      "No drawdown data yet.",
    );
  });

  it("renders a drawdown area chart", () => {
    const { container } = render(
      <DrawdownChart rows={rows} width={640} height={200} />,
    );
    expect(screen.getByRole("figure")).toBeInTheDocument();
    expect(container.querySelector("svg")).not.toBeNull();
    expect(container.querySelector(".recharts-area-area")).not.toBeNull();
    expect(container.querySelector(".recharts-area-curve")).not.toBeNull();
  });

  it("handles an all-zero drawdown series", () => {
    const zeroRows = rows.map((row) => ({ ...row, drawdown: 0 }));
    const { container } = render(
      <DrawdownChart rows={zeroRows} width={640} height={200} />,
    );
    expect(container.querySelector("svg")).not.toBeNull();
  });
});

describe("MonthlyReturnsGrid", () => {
  const returns: MonthlyReturn[] = [
    { month: "2026-01", return: 0.05 },
    { month: "2026-02", return: -0.025 },
    { month: "2026-03", return: 0 },
  ];

  it("renders each month with formatted signed return and tone color", () => {
    render(<MonthlyReturnsGrid returns={returns} />);
    const list = screen.getByRole("list", { name: "Monthly returns" });
    expect(list).toBeInTheDocument();

    const jan = screen.getByText("Jan 2026").parentElement as HTMLElement;
    expect(jan).toHaveTextContent("+5.00%");
    expect(jan.querySelector(".text-emerald-600")).not.toBeNull();

    const feb = screen.getByText("Feb 2026").parentElement as HTMLElement;
    expect(feb).toHaveTextContent("-2.50%");
    expect(feb.querySelector(".text-red-600")).not.toBeNull();

    const mar = screen.getByText("Mar 2026").parentElement as HTMLElement;
    expect(mar).toHaveTextContent("0.00%");
    expect(mar.querySelector(".text-slate-600")).not.toBeNull();
  });

  it("renders an empty state when there are no monthly returns", () => {
    render(<MonthlyReturnsGrid returns={[]} />);
    expect(screen.getByRole("status")).toHaveTextContent(
      "No monthly returns yet.",
    );
  });
});
