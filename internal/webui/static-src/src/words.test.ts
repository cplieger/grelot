import { describe, expect, it } from "vitest";

import type { FieldCode } from "./wire/types.gen.js";
import { fieldWords } from "./words.js";

const hours = { noun: "a whole number of hours", amount: (ms: number) => String(ms / 3_600_000) };

describe("fieldWords", () => {
  it("names the bounds an out_of_range field carries, in the control's own quantity", () => {
    const f = { field: "retention_ms", code: "out_of_range", min: 7_200_000, max: 345_600_000 };
    expect(fieldWords(f, hours)).toBe("Enter a whole number of hours from 2 to 96.");
    expect(fieldWords({ field: "limit", code: "out_of_range", min: 1, max: 200 })).toBe(
      "Enter a value from 1 to 200.",
    );
  });

  it("names the longest a too_long field may be", () => {
    const chars = { noun: "a subject", amount: (n: number) => `${String(n)} characters` };
    expect(fieldWords({ field: "subject", code: "too_long", max: 120 }, chars)).toBe(
      "Shorten this to 120 characters.",
    );
  });

  it("names the values a one_of field allows", () => {
    expect(fieldWords({ field: "kind", code: "one_of", allowed: ["all", "direct"] })).toBe(
      "Choose all or direct.",
    );
    expect(
      fieldWords({ field: "to", code: "one_of", allowed: ["announce", "path", "agent"] }),
    ).toBe("Choose announce, path or agent.");
  });

  it("words a bound the field does not carry without inventing one", () => {
    expect(fieldWords({ field: "limit", code: "out_of_range" })).toBe("Enter a value in range.");
    expect(fieldWords({ field: "subject", code: "too_long" })).toBe("Shorten this.");
    expect(fieldWords({ field: "kind", code: "one_of" })).toBe("Choose one of the offered values.");
  });

  it("has words for every field code the wire package declares", () => {
    const codes: Record<FieldCode, true> = {
      required: true,
      one_of: true,
      out_of_range: true,
      too_long: true,
      not_text: true,
      not_whole_minutes: true,
      person_reserved: true,
      agent_only: true,
    };
    for (const code of Object.keys(codes)) {
      expect(fieldWords({ field: "x", code })).not.toBe(fieldWords({ field: "x", code: "nope" }));
    }
  });

  it("words a field code it does not know, an inherited name included, as a refused value", () => {
    expect(fieldWords({ field: "x", code: "constructor" })).toBe("Check this value.");
    expect(fieldWords({ field: "x", code: "from_a_newer_server" })).toBe("Check this value.");
  });
});
