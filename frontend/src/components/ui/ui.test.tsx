import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Button } from "./Button";
import { Input, Select, Textarea } from "./Input";
import { Drawer } from "./Drawer";
import { Modal } from "./Modal";

describe("Button", () => {
  it("renders with safe defaults and handles clicks", () => {
    const onClick = vi.fn();
    render(<Button onClick={onClick}>Save</Button>);
    const button = screen.getByRole("button", { name: "Save" });
    expect(button).toHaveAttribute("type", "button");
    expect(button.className).toContain("min-h-10");
    fireEvent.click(button);
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  it("applies variants, sizes and submit type", () => {
    render(
      <>
        <Button variant="danger" size="lg" type="submit">
          Delete
        </Button>
        <Button variant="secondary" size="sm">
          Cancel
        </Button>
        <Button variant="ghost">Close</Button>
      </>,
    );
    const del = screen.getByRole("button", { name: "Delete" });
    expect(del).toHaveAttribute("type", "submit");
    expect(del.className).toContain("bg-red-50");
    expect(del.className).toContain("min-h-11");
    expect(screen.getByRole("button", { name: "Cancel" }).className).toContain(
      "bg-white",
    );
    expect(screen.getByRole("button", { name: "Close" }).className).toContain(
      "bg-transparent",
    );
  });

  it("shows a spinner and disables itself while loading", () => {
    const onClick = vi.fn();
    render(
      <Button loading onClick={onClick}>
        Saving
      </Button>,
    );
    const button = screen.getByRole("button", { name: "Saving" });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("aria-busy", "true");
    fireEvent.click(button);
    expect(onClick).not.toHaveBeenCalled();
  });
});

describe("Input / Textarea / Select", () => {
  it("wires label, hint and error through ids and aria attributes", () => {
    render(
      <Input
        label="Quantity"
        hint="Up to 6 decimals"
        error="Quantity must be greater than 0"
        required
      />,
    );
    const input = screen.getByLabelText(/Quantity/);
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(input).toBeRequired();
    const describedBy = input.getAttribute("aria-describedby");
    expect(describedBy).toBeTruthy();
    const ids = (describedBy ?? "").split(" ");
    expect(ids).toHaveLength(2);
    expect(document.getElementById(ids[0])).toHaveTextContent(
      "Quantity must be greater than 0",
    );
    expect(document.getElementById(ids[1])).toHaveTextContent(
      "Up to 6 decimals",
    );
    expect(input.className).toContain("border-red-400");
  });

  it("omits error wiring when valid and allows id overrides", () => {
    render(<Input id="price" label="Price" hint="USD" />);
    const input = screen.getByLabelText("Price");
    expect(input).toHaveAttribute("id", "price");
    expect(input).not.toHaveAttribute("aria-invalid");
    expect(input.getAttribute("aria-describedby")).toBe("price-hint");
    expect(input.className).toContain("h-10");
  });

  it("supports Textarea and Select with the same field wiring", () => {
    render(
      <>
        <Textarea label="Notes" error="Too long" />
        <Select label="Side" error="Side is required" defaultValue="LONG">
          <option value="LONG">Long</option>
          <option value="SHORT">Short</option>
        </Select>
      </>,
    );
    const notes = screen.getByLabelText("Notes");
    expect(notes.tagName).toBe("TEXTAREA");
    expect(notes).toHaveAttribute("aria-invalid", "true");

    const side = screen.getByLabelText("Side");
    expect(side.tagName).toBe("SELECT");
    expect(side).toHaveValue("LONG");
    expect(side).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("Side is required")).toBeInTheDocument();
  });
});

describe("Modal", () => {
  it("renders nothing when closed", () => {
    render(
      <Modal isOpen={false} onClose={() => {}} title="Add entry">
        body
      </Modal>,
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByText("body")).not.toBeInTheDocument();
  });

  it("renders an accessible dialog with title, description, content and footer", () => {
    render(
      <Modal
        isOpen
        onClose={() => {}}
        title="Add entry"
        description="Record a manual fill"
        footer={<Button>Save</Button>}
      >
        <Input label="Symbol" />
      </Modal>,
    );
    const dialog = screen.getByRole("dialog", { name: "Add entry" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveAccessibleDescription("Record a manual fill");
    expect(screen.getByLabelText("Symbol")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Close" })).toBeInTheDocument();
  });

  it("closes on Escape (including from a focused input) and on backdrop click, not panel click", () => {
    const onClose = vi.fn();
    render(
      <Modal isOpen onClose={onClose} title="Edit">
        <Input label="Price" />
      </Modal>,
    );
    const input = screen.getByLabelText("Price");
    input.focus();
    fireEvent.keyDown(input, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByText("Edit"));
    expect(onClose).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByTestId("modal-backdrop"));
    expect(onClose).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledTimes(3);
  });

  it("moves focus into the dialog, traps Tab, locks scroll and restores focus on close", () => {
    function Harness() {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            Open modal
          </button>
          <Modal isOpen={open} onClose={() => setOpen(false)} title="Confirm">
            <button type="button">First</button>
            <button type="button">Second</button>
          </Modal>
        </>
      );
    }
    render(<Harness />);
    const trigger = screen.getByRole("button", { name: "Open modal" });
    trigger.focus();
    fireEvent.click(trigger);

    const dialog = screen.getByRole("dialog", { name: "Confirm" });
    expect(dialog).toHaveFocus();
    expect(document.body.style.overflow).toBe("hidden");

    const close = screen.getByRole("button", { name: "Close" });
    const first = screen.getByRole("button", { name: "First" });
    const second = screen.getByRole("button", { name: "Second" });

    // From the panel, Tab lands on the first focusable control.
    fireEvent.keyDown(dialog, { key: "Tab" });
    expect(close).toHaveFocus();

    // Shift+Tab from the first focusable wraps to the last.
    fireEvent.keyDown(close, { key: "Tab", shiftKey: true });
    expect(second).toHaveFocus();

    // Tab from the last focusable wraps to the first.
    fireEvent.keyDown(second, { key: "Tab" });
    expect(close).toHaveFocus();
    expect(first).not.toHaveFocus();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.body.style.overflow).toBe("");
    expect(trigger).toHaveFocus();
  });
});

describe("Drawer", () => {
  it("renders nothing when closed", () => {
    render(
      <Drawer isOpen={false} onClose={() => {}} title="Trade details">
        body
      </Drawer>,
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByText("body")).not.toBeInTheDocument();
  });

  it("renders an accessible dialog with title, description, content and footer", () => {
    render(
      <Drawer
        isOpen
        onClose={() => {}}
        title="AAPL trade details"
        description="Closed long trade"
        footer={<Button>Done</Button>}
      >
        <p>Summary</p>
      </Drawer>,
    );
    const dialog = screen.getByRole("dialog", { name: "AAPL trade details" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveAccessibleDescription("Closed long trade");
    expect(screen.getByText("Summary")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Done" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Close" })).toBeInTheDocument();
  });

  it("closes on Escape and backdrop click, not panel click", () => {
    const onClose = vi.fn();
    render(
      <Drawer isOpen onClose={onClose} title="Trade details">
        <button type="button">Inner</button>
      </Drawer>,
    );
    const inner = screen.getByRole("button", { name: "Inner" });
    inner.focus();
    fireEvent.keyDown(inner, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByText("Trade details"));
    expect(onClose).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByTestId("drawer-backdrop"));
    expect(onClose).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledTimes(3);
  });

  it("moves focus into the drawer, traps Tab, locks scroll and restores focus on close", () => {
    function Harness() {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            Open drawer
          </button>
          <Drawer
            isOpen={open}
            onClose={() => setOpen(false)}
            title="Trade details"
          >
            <button type="button">First</button>
            <button type="button">Second</button>
          </Drawer>
        </>
      );
    }
    render(<Harness />);
    const trigger = screen.getByRole("button", { name: "Open drawer" });
    trigger.focus();
    fireEvent.click(trigger);

    const dialog = screen.getByRole("dialog", { name: "Trade details" });
    expect(dialog).toHaveFocus();
    expect(document.body.style.overflow).toBe("hidden");

    const close = screen.getByRole("button", { name: "Close" });
    const second = screen.getByRole("button", { name: "Second" });

    fireEvent.keyDown(dialog, { key: "Tab" });
    expect(close).toHaveFocus();

    fireEvent.keyDown(close, { key: "Tab", shiftKey: true });
    expect(second).toHaveFocus();

    fireEvent.keyDown(second, { key: "Tab" });
    expect(close).toHaveFocus();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.body.style.overflow).toBe("");
    expect(trigger).toHaveFocus();
  });
});
