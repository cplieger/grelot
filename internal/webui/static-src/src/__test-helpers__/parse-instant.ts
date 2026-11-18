// What the tests resolve @cplieger/httpwire to until its tag is published:
// parseInstant's signature, pinned by parse-instant.test.ts. Shipped code
// imports the package itself.
const rfc3339 =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:(Z)|([+-])(\d{2}):(\d{2}))$/;

/** The Unix milliseconds of an RFC 3339 instant, its fraction truncated. */
export function parseInstant(text: string): number {
  const m = rfc3339.exec(text);
  if (m === null) {
    throw new TypeError(`not an RFC 3339 instant: ${text}`);
  }
  const [, y, mo, d, h, mi, s, frac = "", , sign = "+", oh = "0", om = "0"] = m;
  const day = new Date(0);
  day.setUTCFullYear(Number(y), Number(mo) - 1, Number(d));
  const offset = (sign === "-" ? -1 : 1) * (Number(oh) * 60 + Number(om));
  const ms = Number(frac.padEnd(3, "0").slice(0, 3));
  return day.getTime() + ((Number(h) * 60 + Number(mi) - offset) * 60 + Number(s)) * 1000 + ms;
}
