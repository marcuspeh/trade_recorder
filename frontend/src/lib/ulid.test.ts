import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const CROCKFORD = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
const ULID_PATTERN = /^[0-9A-HJKMNP-TV-Z]{26}$/;

async function freshUlid(): Promise<(now?: number) => string> {
  vi.resetModules();
  const mod = await import("./ulid");
  return mod.ulid;
}

function decodeTime(id: string): number {
  let value = 0;
  for (const ch of id.slice(0, 10)) {
    const index = CROCKFORD.indexOf(ch);
    if (index < 0) throw new Error(`invalid char ${ch}`);
    value = value * 32 + index;
  }
  return value;
}

describe("ulid", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("produces 26-character Crockford base32 identifiers", async () => {
    const ulid = await freshUlid();
    for (let i = 0; i < 100; i++) {
      const id = ulid();
      expect(id).toMatch(ULID_PATTERN);
      expect(id).toHaveLength(26);
      expect(id).not.toMatch(/[ILOU]/);
    }
  });

  it("encodes the timestamp in the first 10 characters", async () => {
    const ulid = await freshUlid();
    expect(ulid(0).slice(0, 10)).toBe("0000000000");
    const timestamp = 1_700_000_000_000;
    const id = ulid(timestamp);
    expect(decodeTime(id)).toBe(timestamp);
  });

  it("is strictly increasing and unique within the same millisecond", async () => {
    const ulid = await freshUlid();
    const now = 1_700_000_000_000;
    vi.spyOn(Date, "now").mockReturnValue(now);
    const ids = Array.from({ length: 200 }, () => ulid());
    expect(new Set(ids).size).toBe(ids.length);
    for (let i = 1; i < ids.length; i++) {
      expect(ids[i] > ids[i - 1]).toBe(true);
      expect(decodeTime(ids[i])).toBe(now);
    }
  });

  it("stays monotonic when the clock moves backwards", async () => {
    const ulid = await freshUlid();
    const first = ulid(5_000);
    const second = ulid(1_000);
    expect(second > first).toBe(true);
    expect(decodeTime(second)).toBe(5_000);
  });

  it("uses distinct random components across timestamps", async () => {
    const ulid = await freshUlid();
    const ids = [ulid(1_000), ulid(1_001), ulid(1_002)];
    expect(new Set(ids).size).toBe(3);
    expect(ids[0] < ids[1]).toBe(true);
    expect(ids[1] < ids[2]).toBe(true);
  });
});

describe("ulid crypto usage", () => {
  beforeEach(() => {
    vi.resetModules();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("fills the 80-bit random component via crypto.getRandomValues", async () => {
    const spy = vi.fn((bytes: Uint8Array) => {
      bytes.fill(0xff);
      return bytes;
    });
    vi.stubGlobal("crypto", { getRandomValues: spy });
    const { ulid } = await import("./ulid");
    const id = ulid(0);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(spy.mock.calls[0][0]).toHaveLength(10);
    expect(id).toBe(`0000000000${"Z".repeat(16)}`);
  });

  it("increments the timestamp when the 80-bit random component overflows", async () => {
    const spy = vi.fn((bytes: Uint8Array) => {
      bytes.fill(0xff);
      return bytes;
    });
    vi.stubGlobal("crypto", { getRandomValues: spy });
    const { ulid } = await import("./ulid");
    const first = ulid(1_000);
    const second = ulid(1_000);
    expect(decodeTime(first)).toBe(1_000);
    expect(decodeTime(second)).toBe(1_001);
    expect(second > first).toBe(true);
    expect(spy).toHaveBeenCalledTimes(2);
  });
});
