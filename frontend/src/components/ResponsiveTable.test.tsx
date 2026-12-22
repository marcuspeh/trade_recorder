import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Button } from "./ui/Button";
import {
  ResponsiveTable,
  type ResponsiveTableColumn,
} from "./ResponsiveTable";

interface Row {
  id: string;
  symbol: string;
  pnl: number;
  secret: string;
  actions: string;
}

const rows: Row[] = [
  { id: "1", symbol: "AAPL", pnl: 1200.5, secret: "hidden-1", actions: "Edit" },
  { id: "2", symbol: "MSFT", pnl: -250, secret: "hidden-2", actions: "Edit" },
];

const columns: ResponsiveTableColumn<Row>[] = [
  {
    key: "symbol",
    header: "Symbol",
    primary: true,
    render: (row) => <strong>{row.symbol}</strong>,
  },
  { key: "pnl", header: "P&L", mobileLabel: "Net P&L", align: "right", render: (row) => `$${row.pnl}` },
  { key: "secret", header: "Secret", hideOnMobile: true, render: (row) => row.secret },
  {
    key: "actions",
    header: "Actions",
    render: () => <Button size="sm">Edit</Button>,
  },
];

describe("ResponsiveTable", () => {
  it("renders a desktop table and a mobile card list with responsive switch classes", () => {
    const { container } = render(
      <ResponsiveTable
        columns={columns}
        rows={rows}
        rowKey={(row) => row.id}
        caption="Trades"
      />,
    );

    const table = screen.getByRole("table", { name: "Trades" });
    expect(within(table).getByText("Symbol")).toBeInTheDocument();
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
    expect(within(table).getByText("MSFT")).toBeInTheDocument();
    expect(within(table).getByText("hidden-1")).toBeInTheDocument();
    expect(within(table).getAllByRole("button", { name: "Edit" })).toHaveLength(2);

    const desktopWrap = table.parentElement;
    expect(desktopWrap?.className).toContain("hidden");
    expect(desktopWrap?.className).toContain("sm:block");

    const mobileList = container.querySelector("ul");
    expect(mobileList).not.toBeNull();
    expect(mobileList?.className).toContain("sm:hidden");
    const cards = within(mobileList as HTMLElement).getAllByRole("listitem");
    expect(cards).toHaveLength(2);

    // Primary column is the card heading; non-primary columns get labels.
    expect(within(cards[0]).getByText("AAPL")).toBeInTheDocument();
    expect(within(cards[0]).getByText("Net P&L")).toBeInTheDocument();
    expect(within(cards[0]).getByText("$1200.5")).toBeInTheDocument();
    expect(within(cards[0]).getByText("Actions")).toBeInTheDocument();
    // hideOnMobile column is omitted from cards.
    expect(within(cards[0]).queryByText("hidden-1")).not.toBeInTheDocument();
    expect(within(cards[1]).queryByText("hidden-2")).not.toBeInTheDocument();
  });

  it("defaults the first column as the card heading and falls back to key for labels", () => {
    const simple: ResponsiveTableColumn<Row>[] = [
      { key: "symbol", header: "Symbol", render: (row) => row.symbol },
      { key: "pnl", header: <span>P&L</span>, render: (row) => row.pnl },
    ];
    const { container } = render(
      <ResponsiveTable columns={simple} rows={[rows[0]]} rowKey={(r) => r.id} />,
    );
    const card = within(container.querySelector("ul") as HTMLElement).getByRole(
      "listitem",
    );
    expect(within(card).getByText("AAPL")).toBeInTheDocument();
    expect(within(card).getByText("pnl")).toBeInTheDocument();
    expect(within(card).getByText("1200.5")).toBeInTheDocument();
  });

  it("shows empty and loading states", () => {
    const { rerender, container } = render(
      <ResponsiveTable
        columns={columns}
        rows={[]}
        rowKey={(row) => row.id}
        emptyMessage="No trades found"
      />,
    );
    expect(screen.getByRole("status")).toHaveTextContent("No trades found");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();

    rerender(
      <ResponsiveTable
        columns={columns}
        rows={rows}
        rowKey={(row) => row.id}
        loading
      />,
    );
    expect(screen.getByRole("status")).toHaveTextContent("Loading");
    expect(container.querySelector("table")).toBeNull();
  });
});
