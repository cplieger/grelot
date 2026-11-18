import type { FieldFailure } from "./transport.js";
import type { FieldCode } from "./wire/types.gen.js";

/** How a control names its value: what to enter, and one amount in its unit. */
export interface Quantity {
  readonly noun: string;
  readonly amount: (n: number) => string;
}

const plain: Quantity = { noun: "a value", amount: String };

function either(allowed: readonly string[]): string {
  const last = allowed.at(-1) ?? "";
  return allowed.length < 2 ? last : `${allowed.slice(0, -1).join(", ")} or ${last}`;
}

const fieldRows: Record<FieldCode, (f: FieldFailure, q: Quantity) => string> = {
  required: () => "Fill this in.",
  one_of: (f) =>
    f.allowed === undefined || f.allowed.length === 0
      ? "Choose one of the offered values."
      : `Choose ${either(f.allowed)}.`,
  out_of_range: (f, q) =>
    f.min === undefined || f.max === undefined
      ? `Enter ${q.noun} in range.`
      : `Enter ${q.noun} from ${q.amount(f.min)} to ${q.amount(f.max)}.`,
  too_long: (f, q) =>
    f.max === undefined ? "Shorten this." : `Shorten this to ${q.amount(f.max)}.`,
  not_text: () => "Use plain text, with no control characters.",
  not_whole_minutes: () => "Enter a whole number of minutes.",
  person_reserved: () => "Only a person signed in here can change this.",
  agent_only: () => "Only an agent can send this.",
};

/**
 * The words for one refused field, read from its code and the bounds it
 * carries; q names the control's value and unit. A code this client does
 * not know reads as a refused value.
 */
export function fieldWords(f: FieldFailure, q: Quantity = plain): string {
  return Object.hasOwn(fieldRows, f.code)
    ? fieldRows[f.code as FieldCode](f, q)
    : "Check this value.";
}
