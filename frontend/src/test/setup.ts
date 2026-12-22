import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach } from "vitest";

// Vitest runs without globals; register RTL's DOM cleanup explicitly so
// portals and rendered trees do not leak between tests.
afterEach(() => {
  cleanup();
});
