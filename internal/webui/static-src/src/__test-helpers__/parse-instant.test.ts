import { parseInstant } from "@cplieger/httpwire";
import { describe, expect, it } from "vitest";

// parseInstant's published signature: Unix milliseconds of an RFC 3339
// instant, any offset, any fraction truncated to the millisecond.
describe("parseInstant", () => {
  const at = Date.UTC(2026, 10, 17, 10, 0, 5);

  it.each([
    ["a millisecond fraction", "2026-11-17T10:00:05.123Z", at + 123],
    ["a fraction with trailing zeros", "2026-11-17T10:00:05.100Z", at + 100],
    ["a one-digit fraction", "2026-11-17T10:00:05.1Z", at + 100],
    ["no fraction", "2026-11-17T10:00:05Z", at],
    ["a nanosecond fraction, truncated", "2026-11-17T10:00:05.123999999Z", at + 123],
    ["a positive offset", "2026-11-17T11:00:05.123+01:00", at + 123],
    ["a negative half-hour offset", "2026-11-17T04:30:05-05:30", at],
    ["a zero offset", "2026-11-17T10:00:05+00:00", at],
    ["a fraction before the epoch, truncated", "1969-12-31T23:59:59.9999Z", -1],
    ["the zero time", "0001-01-01T00:00:00Z", -62135596800000],
  ])("reads %s", (_, text, ms) => {
    expect(parseInstant(text)).toBe(ms);
  });
});
