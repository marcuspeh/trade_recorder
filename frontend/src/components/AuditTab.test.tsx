import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { AuditEntry } from "../api/types";
import {
  installMockApiAdapter,
  mockRequests,
  restoreMockApiAdapter,
} from "../test/mockAxios";
import { AuditTab } from "./AuditTab";

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 0 } },
  });
}

function renderAudit(trackerId = "t1"): void {
  render(
    <QueryClientProvider client={makeClient()}>
      <AuditTab trackerId={trackerId} />
    </QueryClientProvider>,
  );
}

function makeAuditEntry(overrides: Partial<AuditEntry> = {}): AuditEntry {
  return {
    id: "a1",
    tracker_id: "t1",
    entity_type: "entry",
    entity_id: "e1",
    action: "CREATE",
    before: null,
    after: { id: "e1", symbol: "AAPL", quantity: 10 },
    at: "2026-01-05T14:30:00Z",
    actor: "ui",
    ...overrides,
  };
}

function installAudit(entries: AuditEntry[]): void {
  installMockApiAdapter((config) => {
    if ((config.url ?? "").startsWith("/v1/audit")) {
      return { data: { audit: entries } };
    }
    return { data: {} };
  });
}

function diffItem(list: HTMLElement, field: string): HTMLElement {
  const item = within(list).getByText(field).closest("li");
  if (!(item instanceof HTMLElement)) {
    throw new Error(`diff item for ${field} not found`);
  }
  return item;
}

describe("AuditTab", () => {
  beforeEach(() => {
    installMockApiAdapter();
  });

  afterEach(() => {
    restoreMockApiAdapter();
  });

  it("fetches tracker audit and renders record metadata for create, update and delete", async () => {
    const longId = "01HQ8Z9W0A1B2C3D4E5F6G7H8J";
    installAudit([
      makeAuditEntry({
        id: "a-create",
        entity_type: "entry",
        entity_id: longId,
        action: "CREATE",
        actor: "framework",
        before: null,
        after: { id: longId, symbol: "AAPL", note: null },
        at: "2026-01-05T14:30:00Z",
      }),
      makeAuditEntry({
        id: "a-update",
        entity_type: "exit",
        entity_id: "x1",
        action: "UPDATE",
        actor: "ui",
        before: { price: 100, quantity: 10 },
        after: { price: 105, quantity: 10 },
        at: "2026-01-05T15:00:00Z",
      }),
      makeAuditEntry({
        id: "a-delete",
        entity_type: "cash_flow",
        entity_id: "cf1",
        action: "DELETE",
        actor: "api",
        before: { amount: 500, type: "DEPOSIT" },
        after: null,
        at: "2026-01-05T16:00:00Z",
      }),
    ]);
    renderAudit();

    const table = await screen.findByRole("table", { name: "Audit history" });
    expect(mockRequests[0].url).toBe("/v1/audit?tracker_id=t1");

    // Timestamps in America/New_York with seconds and the ET label.
    expect(within(table).getByText("Jan 5, 2026, 9:30:00 AM ET")).toBeInTheDocument();
    expect(within(table).getByText("Jan 5, 2026, 10:00:00 AM ET")).toBeInTheDocument();
    expect(within(table).getByText("Jan 5, 2026, 11:00:00 AM ET")).toBeInTheDocument();

    expect(within(table).getByText("CREATE")).toBeInTheDocument();
    expect(within(table).getByText("UPDATE")).toBeInTheDocument();
    expect(within(table).getByText("DELETE")).toBeInTheDocument();
    expect(within(table).getByText("Entry")).toBeInTheDocument();
    expect(within(table).getByText("Exit")).toBeInTheDocument();
    expect(within(table).getByText("Cash flow")).toBeInTheDocument();
    expect(within(table).getByText("framework")).toBeInTheDocument();
    expect(within(table).getByText("ui")).toBeInTheDocument();
    expect(within(table).getByText("api")).toBeInTheDocument();

    // Long entity ids are abbreviated with the full id accessible/title.
    const abbreviated = within(table).getByText("01HQ8Z9W…");
    expect(abbreviated).toHaveAttribute("title", longId);
    expect(abbreviated).toHaveAttribute("aria-label", longId);
    expect(within(table).getByText("x1")).toBeInTheDocument();
    expect(within(table).getByText("cf1")).toBeInTheDocument();

    // CREATE shows the after snapshot, including explicit nulls.
    expect(within(table).getByText("symbol")).toBeInTheDocument();
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
    expect(within(table).getByText("null")).toBeInTheDocument();

    // DELETE shows the before snapshot.
    expect(within(table).getByText("amount")).toBeInTheDocument();
    expect(within(table).getByText("500")).toBeInTheDocument();
    expect(within(table).getByText("DEPOSIT")).toBeInTheDocument();

    // UPDATE shows changed fields only.
    const list = within(table).getByRole("list", { name: "Changed fields" });
    const priceItem = diffItem(list, "price");
    expect(priceItem).toHaveTextContent("100");
    expect(priceItem).toHaveTextContent("105");
    expect(within(table).queryByText("quantity")).not.toBeInTheDocument();
  });

  it("renders a changed-field diff with added, removed and null values and omits unchanged fields", async () => {
    installAudit([
      makeAuditEntry({
        id: "a-update",
        action: "UPDATE",
        before: {
          id: "e1",
          symbol: "AAPL",
          quantity: 10,
          current_sl: 95,
          old_field: "legacy",
          keep_null: null,
          tags: ["a", "b"],
          meta: { alpha: 1, beta: 2 },
        },
        after: {
          id: "e1",
          symbol: "AAPL",
          quantity: 12,
          current_sl: null,
          new_field: "fresh",
          keep_null: null,
          tags: ["a", "b"],
          meta: { alpha: 1, beta: 2 },
        },
      }),
    ]);
    renderAudit();

    const table = await screen.findByRole("table", { name: "Audit history" });
    const list = within(table).getByRole("list", { name: "Changed fields" });
    expect(within(list).getByText("quantity")).toBeInTheDocument();
    expect(within(list).getByText("current_sl")).toBeInTheDocument();
    expect(within(list).getByText("old_field")).toBeInTheDocument();
    expect(within(list).getByText("new_field")).toBeInTheDocument();

    const quantityItem = diffItem(list, "quantity");
    expect(quantityItem).toHaveTextContent("changed");
    expect(quantityItem).toHaveTextContent("10");
    expect(quantityItem).toHaveTextContent("→");
    expect(quantityItem).toHaveTextContent("12");

    const slItem = diffItem(list, "current_sl");
    expect(slItem).toHaveTextContent("95");
    expect(slItem).toHaveTextContent("null");

    const removedItem = diffItem(list, "old_field");
    expect(removedItem).toHaveTextContent("removed");
    expect(removedItem).toHaveTextContent("legacy");
    expect(removedItem).toHaveTextContent("—");

    const addedItem = diffItem(list, "new_field");
    expect(addedItem).toHaveTextContent("added");
    expect(addedItem).toHaveTextContent("—");
    expect(addedItem).toHaveTextContent("fresh");

    expect(within(list).getAllByText("changed")).toHaveLength(2);
    expect(within(list).getByText("added")).toBeInTheDocument();
    expect(within(list).getByText("removed")).toBeInTheDocument();

    // Unchanged fields are omitted from the visible table row.
    expect(within(list).queryByText("id")).not.toBeInTheDocument();
    expect(within(list).queryByText("symbol")).not.toBeInTheDocument();
    expect(within(list).queryByText("tags")).not.toBeInTheDocument();
    expect(within(list).queryByText("meta")).not.toBeInTheDocument();
    expect(within(list).queryByText("keep_null")).not.toBeInTheDocument();
    expect(within(table).queryByText("AAPL")).not.toBeInTheDocument();
  });

  it("renders nested objects/arrays deterministically and formats primitives safely", async () => {
    installAudit([
      makeAuditEntry({
        id: "a-update-nested",
        action: "UPDATE",
        before: {
          meta: { z: 1, a: { d: 4, c: 3 } },
          tags: ["x", "y"],
        },
        after: {
          meta: { z: 2, a: { d: 4, c: 3 } },
          tags: ["x", "y"],
        },
        at: "2026-01-05T15:00:00Z",
      }),
      makeAuditEntry({
        id: "a-create-nested",
        action: "CREATE",
        before: null,
        after: {
          zeta: { b: 2, a: [1, { y: 2, x: 1 }] },
          active: true,
          note: null,
          symbol: "MSFT",
          empty: "",
          quantity: 10,
        },
        at: "2026-01-05T14:30:00Z",
      }),
    ]);
    renderAudit();

    const table = await screen.findByRole("table", { name: "Audit history" });

    // Nested object keys are sorted (including inside arrays) in both blocks.
    const nestedList = within(table).getByRole("list", {
      name: "Changed fields",
    });
    const metaItem = diffItem(nestedList, "meta");
    const metaPres = metaItem.querySelectorAll("pre");
    expect(metaPres).toHaveLength(2);
    expect(metaPres[0].textContent).toBe(
      JSON.stringify({ a: { c: 3, d: 4 }, z: 1 }, null, 2),
    );
    expect(metaPres[1].textContent).toBe(
      JSON.stringify({ a: { c: 3, d: 4 }, z: 2 }, null, 2),
    );
    expect(within(table).queryByText("tags")).not.toBeInTheDocument();

    // CREATE snapshot fields render alphabetically with safe primitive/null
    // formatting and nested pretty JSON.
    const dts = Array.from(table.querySelectorAll("dt")).map(
      (node) => node.textContent,
    );
    expect(dts).toEqual(["active", "empty", "note", "quantity", "symbol", "zeta"]);
    expect(within(table).getByText("true")).toBeInTheDocument();
    expect(within(table).getByText("null")).toBeInTheDocument();
    expect(within(table).getByText('""')).toBeInTheDocument();
    expect(within(table).getByText("MSFT")).toBeInTheDocument();
    expect(within(table).getByText("10")).toBeInTheDocument();
    const zeta = within(table).getByText("zeta").closest("div");
    const zetaPre = zeta?.querySelector("pre");
    expect(zetaPre?.textContent).toBe(
      JSON.stringify({ a: [1, { x: 1, y: 2 }], b: 2 }, null, 2),
    );
  });

  it("shows an empty state when there are no audit rows", async () => {
    installAudit([]);
    renderAudit();

    expect(await screen.findByText("No audit history yet.")).toBeInTheDocument();
    expect(
      screen.queryByRole("table", { name: "Audit history" }),
    ).not.toBeInTheDocument();
  });

  it("shows an error banner and retries on failure", async () => {
    let fail = true;
    installMockApiAdapter((config) => {
      if ((config.url ?? "").startsWith("/v1/audit")) {
        if (fail) {
          return {
            status: 500,
            data: { error: "internal_error", message: "Audit unavailable" },
          };
        }
        return {
          data: {
            audit: [
              makeAuditEntry({
                after: { symbol: "TSLA" },
              }),
            ],
          },
        };
      }
      return { data: {} };
    });
    renderAudit();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Audit unavailable");

    fail = false;
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    const table = await screen.findByRole("table", { name: "Audit history" });
    expect(within(table).getByText("TSLA")).toBeInTheDocument();
    expect(mockRequests).toHaveLength(2);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("orders entries newest first by at then id descending", async () => {
    // Backend returns rows ordered by (at, id) ASC.
    installAudit([
      makeAuditEntry({
        id: "a00000000000000000000000A",
        at: "2026-01-05T14:30:00Z",
        after: { marker: "oldest" },
      }),
      makeAuditEntry({
        id: "a00000000000000000000000B",
        at: "2026-01-05T15:00:00Z",
        after: { marker: "middle B" },
      }),
      makeAuditEntry({
        id: "a00000000000000000000000C",
        at: "2026-01-05T15:00:00Z",
        after: { marker: "middle C" },
      }),
      makeAuditEntry({
        id: "a00000000000000000000000D",
        at: "2026-01-05T16:00:00Z",
        after: { marker: "newest" },
      }),
    ]);
    renderAudit();

    const table = await screen.findByRole("table", { name: "Audit history" });
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(4);
    expect(rows[0]).toHaveTextContent("newest");
    expect(rows[1]).toHaveTextContent("middle C");
    expect(rows[2]).toHaveTextContent("middle B");
    expect(rows[3]).toHaveTextContent("oldest");
  });

  it("shows a loading state before the audit response arrives", async () => {
    let resolveAudit!: (value: { data: { audit: AuditEntry[] } }) => void;
    const pending = new Promise<{ data: { audit: AuditEntry[] } }>((resolve) => {
      resolveAudit = resolve;
    });
    installMockApiAdapter((config) => {
      if ((config.url ?? "").startsWith("/v1/audit")) return pending;
      return { data: {} };
    });
    renderAudit();

    expect(screen.getByRole("status")).toHaveTextContent(
      "Loading audit history…",
    );
    resolveAudit({ data: { audit: [makeAuditEntry()] } });
    const table = await screen.findByRole("table", { name: "Audit history" });
    expect(within(table).getByText("AAPL")).toBeInTheDocument();
  });
});
