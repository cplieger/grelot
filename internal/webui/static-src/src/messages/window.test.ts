import { describe, expect, it } from "vitest";

import type { ApiResult } from "../transport.js";
import { rewalk, type Window } from "./window.js";

/** Ids newest first; each page answers the opaque cursor of the page after it, as the server mints. */
type Pages = Readonly<Record<string, ApiResult<Window<number, string>, string>>>;

function walk(held: Window<number, string>, fresh: Window<number, string>, pages: Pages) {
  const asked: string[] = [];
  const result = rewalk<number, string>({
    held,
    fresh,
    more: (cursor) => {
      asked.push(cursor);
      const page = pages[cursor];
      if (page === undefined) {
        throw new Error(`no page at ${cursor}`);
      }
      return Promise.resolve(page);
    },
    order: (a, b) => b - a,
    id: (n) => n,
  });
  return { asked, result };
}

const ok = (items: number[], next?: string): ApiResult<Window<number, string>, string> => ({
  ok: true,
  data: { items, next },
});
const failed = (code: string): ApiResult<Window<number, string>, string> => ({
  ok: false,
  status: code === "aborted" ? 0 : 503,
  code,
  message: code === "aborted" ? null : "The store is busy.",
  reason: null,
  fields: [],
  retryAfterMs: null,
});

describe("rewalk", () => {
  it("answers the fresh page alone when nothing is held", async () => {
    const { asked, result } = walk(
      { items: [], next: undefined },
      { items: [9, 8], next: "a" },
      {},
    );
    expect(await result).toEqual({ window: { items: [9, 8], next: "a" }, failure: null });
    expect(asked).toEqual([]);
  });

  it("reads down to the held oldest and resumes at the cursor its last page answered", async () => {
    const { asked, result } = walk(
      { items: [9, 8, 6, 5], next: "old" },
      { items: [10, 9], next: "a" },
      { a: ok([8, 5], "b"), b: ok([4, 3], "c") },
    );
    expect(await result).toEqual({ window: { items: [10, 9, 8, 5], next: "b" }, failure: null });
    expect(asked).toEqual(["a"]);
  });

  it("keeps the whole last page it read past the held oldest, and resumes at that page's cursor", async () => {
    const { asked, result } = walk(
      { items: [9, 8, 6, 5], next: "old" },
      { items: [9, 8], next: "a" },
      { a: ok([6, 4], "b") },
    );
    expect(await result).toEqual({ window: { items: [9, 8, 6, 4], next: "b" }, failure: null });
    expect(asked).toEqual(["a"]);
  });

  it("keeps the fresh page whole past the held oldest, since no cursor reads the first page", async () => {
    const { asked, result } = walk(
      { items: [9, 8], next: "old" },
      { items: [9, 7], next: "a" },
      {},
    );
    expect(await result).toEqual({ window: { items: [9, 7], next: "a" }, failure: null });
    expect(asked).toEqual([]);
  });

  it("ends with no cursor at the oldest, once the held oldest expired", async () => {
    const { result } = walk(
      { items: [9, 8, 6], next: undefined },
      { items: [9, 8], next: "a" },
      { a: ok([]) },
    );
    expect(await result).toEqual({ window: { items: [9, 8], next: undefined }, failure: null });
  });

  it("answers the fresh page with its cursor once every held item expired", async () => {
    const { asked, result } = walk(
      { items: [9, 8, 6, 5], next: "old" },
      { items: [4, 3], next: "c" },
      {},
    );
    expect(await result).toEqual({ window: { items: [4, 3], next: "c" }, failure: null });
    expect(asked).toEqual([]);
  });

  it("answers only the failure when a page fails", async () => {
    const { result } = walk(
      { items: [9, 8, 6, 5], next: "old" },
      { items: [10, 9], next: "a" },
      { a: failed("unavailable") },
    );
    const walked = await result;
    expect(walked).not.toHaveProperty("window");
    expect(walked?.failure?.message).toBe("The store is busy.");
  });

  it("answers only the failure when the page after a fresh page wholly newer than held fails", async () => {
    const { result } = walk(
      { items: [4, 3, 2, 1], next: undefined },
      { items: [8, 7], next: "a" },
      { a: failed("unavailable") },
    );
    const walked = await result;
    expect(walked).not.toHaveProperty("window");
    expect(walked?.failure?.message).toBe("The store is busy.");
  });

  it("answers null when a page's request was aborted", async () => {
    const { result } = walk(
      { items: [9, 8, 6, 5], next: "old" },
      { items: [10, 9], next: "a" },
      { a: failed("aborted") },
    );
    expect(await result).toBeNull();
  });
});
