import { delay } from "msw";
import { beforeEach, describe, expect, it } from "vitest";

import {
  refuse,
  serveCreatePost,
  serveGetAgent,
  serveGetHistory,
  serveListReservations,
  type Refusal,
} from "../__test-helpers__/fakes.js";
import { until } from "../__test-helpers__/until.js";
import type {
  Agent,
  ConversationThread,
  Entry,
  History,
  Reservation,
  Reservations,
} from "../wire/types.gen.js";
import {
  agentOf,
  at,
  busy,
  button,
  emit,
  h,
  hour,
  iso,
  rested,
  start,
  useMessagesHarness,
  worker,
} from "./__test-helpers__/harness.js";

useMessagesHarness();

const minute = 60_000;

/** A server's answer, or a Response no server sends. */
type Reply<T> = T | Refusal | Response;
/** One answer: a value, or one computed when its request lands. */
type Answer<T> = Reply<T> | (() => Reply<T> | Promise<Reply<T>>);

const reply = <T>(a: Answer<T>): Reply<T> | Promise<Reply<T>> =>
  typeof a === "function" ? (a as () => Reply<T> | Promise<Reply<T>>)() : a;

/** @alpha as GET /v1/agents/alpha answers the person: registered five hours ago. */
function agent(over: Partial<Agent> = {}): Agent {
  return agentOf("alpha", { description: "", registered_at: iso(at - 5 * hour), ...over });
}

const gone = (): Refusal =>
  refuse("not_found", 404, { error: "no agent is called @alpha", reason: "agent" });

/** GET /v1/agents/alpha answers each in turn, the last one repeating; returns the request count. */
function card(...answers: Answer<Agent>[]): { n: number } {
  const count = { n: 0 };
  worker.use(
    serveGetAgent(({ params }) => {
      if (params["name"] !== "alpha") {
        return refuse("not_found", 404, { reason: "agent" });
      }
      count.n++;
      const next = answers.length > 1 ? answers.shift() : answers[0];
      return next === undefined ? gone() : reply(next);
    }),
  );
  return count;
}

/** A reservation of @alpha's as the person reads it: no relation to anyone. */
function reservation(over: Partial<Reservation> = {}): Reservation {
  return {
    id: 1,
    path: "/workspace/demo",
    holder: "alpha",
    host: "",
    reason: "",
    state: "held",
    relation: "unknown",
    since: iso(at - hour),
    expires_at: iso(at + hour),
    ttl_ms: 2 * hour,
    ...over,
  };
}

const reservationsOf = (items: Reservation[], next?: string): Reservations => ({
  items,
  total: items.length,
  ...(next === undefined ? {} : { next_cursor: next }),
});

/** GET /v1/reservations answers each in turn, the last one repeating; returns each query asked. */
function holds(...answers: Answer<Reservations>[]): URLSearchParams[] {
  const asked: URLSearchParams[] = [];
  worker.use(
    serveListReservations(({ query }) => {
      asked.push(query);
      const next = answers.length > 1 ? answers.shift() : answers[0];
      return next === undefined ? reservationsOf([]) : reply(next);
    }),
  );
  return asked;
}

const direct: ConversationThread = {
  id: 7,
  kind: "direct",
  title: "@alpha and @user",
  agents: ["alpha", "user"],
};
const demo: ConversationThread = {
  id: 3,
  kind: "path",
  title: "/workspace/demo",
  path: "/workspace/demo",
};

/** Post id of @alpha's direct thread, written minutes before at by its id. */
function entry(id: number, over: Partial<Entry> = {}): Entry {
  return {
    kind: "direct",
    message: id,
    thread: 7,
    from: "alpha",
    from_kind: "agent",
    subject: `s${String(id)}`,
    body: `b${String(id)}`,
    read: { read: 0, total: 1 },
    written: iso(at - (10 - id) * minute),
    conversation: direct,
    wake: false,
    ...over,
  };
}

/** A history page, its entries oldest first as the server writes them; next is the older page's cursor. */
function page(items: Entry[], next?: string): History {
  return { items, total: items.length, ...(next === undefined ? {} : { next_cursor: next }) };
}

/** GET /v1/history answers by its cursor ("newest" for none); returns each query asked. */
function history(pages: Readonly<Record<string, Answer<History>>>): URLSearchParams[] {
  const asked: URLSearchParams[] = [];
  worker.use(
    serveGetHistory(({ query }) => {
      asked.push(query);
      const key = query.get("cursor") ?? "newest";
      const answer = Object.hasOwn(pages, key) ? pages[key] : undefined;
      return answer === undefined
        ? refuse("invalid", 400, { error: "no such page" })
        : reply(answer);
    }),
  );
  return asked;
}

beforeEach(() => {
  holds(reservationsOf([]));
  history({ newest: page([]) });
});

const main = (): HTMLElement => h.root.querySelector("main") as HTMLElement;
const facts = (): Record<string, HTMLElement> =>
  Object.fromEntries(
    [...main().querySelectorAll("dl.cp-facts > dt")].map((dt) => [
      dt.textContent,
      dt.nextElementSibling as HTMLElement,
    ]),
  );
const entries = (): HTMLElement[] => [
  ...main().querySelectorAll<HTMLElement>("li.cp-feed-entry:not([data-skeleton])"),
];
const subjects = (): string[] => entries().map((e) => e.querySelector("h3")?.textContent ?? "");
const stateLine = (): HTMLElement => main().querySelector(".cp-heading-row p") as HTMLElement;
const table = (): HTMLTableElement | null => main().querySelector("table.cp-table");

async function loaded(): Promise<void> {
  await until(() => {
    expect(main().querySelector("dl.cp-facts")).not.toBeNull();
  });
}

async function shown(n: number): Promise<void> {
  await until(() => {
    expect(entries().length).toBe(n);
  });
}

describe("the agent page", () => {
  it("heads the page with the name, its way back to Messages, its state and Message @name", async () => {
    card(agent({ online: true }));
    start("/agents/alpha");
    expect(main().querySelector("h1")?.textContent).toBe("@alpha");
    expect(document.title).toBe("@alpha · grelot");
    expect(h.root.querySelector('.cp-nav a[href="/messages"]')?.getAttribute("aria-current")).toBe(
      "true",
    );
    const crumbs = main().querySelector("nav.cp-crumbs") as HTMLElement;
    expect(crumbs.getAttribute("aria-label")).toBe("Breadcrumb");
    expect(crumbs.querySelector("a")?.getAttribute("href")).toBe("/messages");
    expect(crumbs.querySelector("a")?.textContent).toBe("Messages");
    expect(crumbs.querySelector('[aria-current="page"]')?.textContent).toBe("@alpha");

    await loaded();
    const live = stateLine().querySelector(".cp-state") as HTMLElement;
    expect(live.textContent).toBe("Live");
    expect(live.getAttribute("data-tone")).toBe("success");
    expect(stateLine().querySelector(".cp-dot")?.hasAttribute("data-live")).toBe(true);
    expect(stateLine().textContent).toContain("Online");
    expect(button("Message @alpha", main()).hidden).toBe(false);
  });

  it("shows each fact the card has, and leaves out the ones it lacks", async () => {
    card(
      agent({
        description: "Builds the web UI",
        host: "borgcube",
        provider: "kiro-cli",
        paths: ["/workspace/grelot", "/workspace/ui"],
        follows: ["/workspace/docs"],
        last_seen: iso(at - 2 * minute),
        expires_at: iso(at + 3 * hour),
        delegates: [{ name: "alpha/review", description: "reviews", online: true }],
      }),
    );
    start("/agents/alpha");
    await loaded();
    const f = facts();
    expect(Object.keys(f)).toEqual([
      "Description",
      "Machine",
      "Registered",
      "Last seen",
      "Lease ends",
      "Paths",
      "Follows",
      "Delegates",
    ]);
    expect(f["Description"]?.textContent).toBe("Builds the web UI");
    expect(f["Machine"]?.textContent).toBe("borgcube (kiro-cli)");
    expect(f["Registered"]?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(at - 5 * hour).toISOString(),
    );
    expect(f["Last seen"]?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(at - 2 * minute).toISOString(),
    );
    expect(f["Lease ends"]?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(at + 3 * hour).toISOString(),
    );
    const paths = [...(f["Paths"]?.querySelectorAll("li") ?? [])];
    expect(paths.map((li) => li.textContent)).toEqual(["/workspace/grelot", "/workspace/ui"]);
    expect(paths.every((li) => li.classList.contains("cp-mono"))).toBe(true);
    expect(f["Follows"]?.textContent).toBe("/workspace/docs");
    expect(f["Delegates"]?.textContent).toBe("@alpha/review");
    expect(f["Delegates"]?.querySelector("a")).toBeNull();
    expect(stateLine().querySelector(".cp-dot")).toBeNull();
    expect(stateLine().textContent).not.toContain("Online");
  });

  it("says a dormant agent is dormant and since when, in place of its lease", async () => {
    card(agent({ state: "dormant", dormant_since: iso(at - hour) }));
    start("/agents/alpha");
    await loaded();
    expect(Object.keys(facts())).toEqual(["Registered", "Dormant since"]);
    expect(facts()["Dormant since"]?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(at - hour).toISOString(),
    );
    const dormant = stateLine().querySelector(".cp-state") as HTMLElement;
    expect(dormant.textContent).toBe("Dormant");
    expect(dormant.getAttribute("data-tone")).toBe("neutral");
  });

  it("reads its reservations as the reservations it holds, and its history as the posts it sent or received", async () => {
    card(agent());
    const reservations = holds(reservationsOf([]));
    const asked = history({ newest: page([]) });
    start("/agents/alpha");
    await loaded();
    await until(() => {
      expect(asked.length).toBe(1);
    });
    expect(reservations.map((q) => q.get("holder"))).toEqual(["alpha"]);
    expect(reservations[0]?.has("path")).toBe(false);
    expect(asked[0]?.get("from")).toBe("alpha");
    expect(asked[0]?.get("full")).toBe("1");
    expect(asked[0]?.has("cursor")).toBe(false);
  });

  it("lists its reservations in a table whose Until and Reason leave first on a narrow box", async () => {
    card(agent());
    holds(
      reservationsOf([
        reservation({ reason: "fixing the feed" }),
        reservation({
          id: 2,
          path: "/workspace/ui",
          state: "queued",
          place: 2,
          expires_at: iso(at + 2 * hour),
        }),
      ]),
    );
    start("/agents/alpha");
    await until(() => {
      expect(table()).not.toBeNull();
    });
    const t = table() as HTMLTableElement;
    const label = document.getElementById(t.getAttribute("aria-labelledby") ?? "");
    expect(label?.textContent).toBe("Reservations");
    expect([...t.tHead!.rows[0]!.cells].map((c) => [c.textContent, c.dataset["priority"]])).toEqual(
      [
        ["Path", undefined],
        ["State", undefined],
        ["Until", "mid"],
        ["Reason", "low"],
      ],
    );
    const rows = [...t.tBodies[0]!.rows].map((r) => [...r.cells]);
    expect(rows.map((cells) => cells.map((c) => c.dataset["priority"]))).toEqual([
      [undefined, undefined, "mid", "low"],
      [undefined, undefined, "mid", "low"],
    ]);
    expect(rows[0]?.[0]?.tagName).toBe("TH");
    expect(rows[0]?.[0]?.getAttribute("scope")).toBe("row");
    expect(rows[0]?.[0]?.querySelector(".cp-mono")?.textContent).toBe("/workspace/demo");
    expect(rows[0]?.[1]?.textContent).toBe("Held");
    expect(rows[1]?.[1]?.textContent).toBe("Queued, 2nd");
    expect(rows[0]?.[2]?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(at + hour).toISOString(),
    );
    expect(rows[0]?.[3]?.textContent).toBe("fixing the feed");
    expect(rows[1]?.[3]?.textContent).toBe("");
  });

  it("shows its grants before its queue in place order, across every page of its reservations", async () => {
    card(agent());
    const asked: URLSearchParams[] = [];
    worker.use(
      serveListReservations(({ query }) => {
        asked.push(query);
        return query.get("cursor") === "r2"
          ? reservationsOf([
              reservation({ id: 3, path: "/workspace/c", state: "queued", place: 1 }),
              reservation({ id: 4, path: "/workspace/d" }),
            ])
          : reservationsOf(
              [
                reservation({ id: 1, path: "/workspace/a", state: "queued", place: 3 }),
                reservation({ id: 2, path: "/workspace/b" }),
              ],
              "r2",
            );
      }),
    );
    start("/agents/alpha");
    await until(() => {
      expect(table()?.tBodies[0]?.rows.length).toBe(4);
    });
    const rows = [...(table() as HTMLTableElement).tBodies[0]!.rows];
    expect(rows.map((r) => r.cells[0]?.textContent)).toEqual([
      "/workspace/b",
      "/workspace/d",
      "/workspace/c",
      "/workspace/a",
    ]);
    expect(rows.map((r) => r.cells[1]?.textContent)).toEqual([
      "Held",
      "Held",
      "Queued, 1st",
      "Queued, 3rd",
    ]);
    expect(asked.map((q) => q.get("cursor"))).toEqual([null, "r2"]);
    expect(asked.every((q) => q.get("holder") === "alpha")).toBe(true);
  });

  it("says when it holds no reservations", async () => {
    card(agent());
    start("/agents/alpha");
    await loaded();
    await until(() => {
      expect(main().textContent).toContain("Holds no reservations.");
    });
    expect(table()).toBeNull();
  });

  it("shows the server's words when its reservations fail, and Retry loads them", async () => {
    card(agent());
    holds(busy(), reservationsOf([reservation()]));
    start("/agents/alpha");
    await until(() => {
      expect(main().querySelector('.cp-notice[data-tone="danger"]')?.textContent).toContain(
        "Reservations could not be loaded. The store is busy.",
      );
    });
    expect(facts()["Registered"]).toBeDefined();
    button("Retry", main()).click();
    await until(() => {
      expect(table()).not.toBeNull();
    });
    expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
  });

  it("says when no agent has the name, with a way back to Messages and no Message button", async () => {
    card(gone);
    start("/agents/alpha");
    await until(() => {
      expect(main().querySelector(".cp-empty strong")?.textContent).toBe("No agent called @alpha.");
    });
    const back = main().querySelector(".cp-empty a.cp-button") as HTMLAnchorElement;
    expect(back.textContent).toBe("Back to messages");
    expect(back.getAttribute("href")).toBe("/messages");
    expect(button("Message @alpha", main()).hidden).toBe(true);
    expect(stateLine().textContent).toBe("");
  });

  it("turns to the empty state when the agent leaves while its page is open", async () => {
    card(agent(), gone);
    start("/agents/alpha");
    await loaded();
    expect(button("Message @alpha", main()).hidden).toBe(false);
    emit({ conversations: [], agents: true });
    await until(() => {
      expect(main().querySelector(".cp-empty strong")?.textContent).toBe("No agent called @alpha.");
    });
    expect(main().querySelector("dl.cp-facts")).toBeNull();
    expect(button("Message @alpha", main()).hidden).toBe(true);
    expect(stateLine().textContent).toBe("");
  });

  it("shows the server's words when the card fails, and Retry loads it", async () => {
    const asked = card(busy(), agent());
    start("/agents/alpha");
    await until(() => {
      expect(
        main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')?.textContent,
      ).toContain("@alpha could not be loaded. The store is busy.");
    });
    expect(button("Message @alpha", main()).hidden).toBe(true);
    button("Retry", main()).click();
    await loaded();
    expect(asked.n).toBe(2);
    expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
  });

  it("lists what it sent and received newest first, each naming its conversation as a link", async () => {
    card(agent());
    history({
      newest: page([
        entry(2, { written: iso(at - 2 * 24 * hour) }),
        entry(8, { conversation: demo, thread: 3, kind: "path", read: { read: 0, total: 0 } }),
        entry(9, { from: "user", from_kind: "user", read: { read: 1, total: 1 } }),
      ]),
    });
    start("/agents/alpha");
    await shown(3);
    expect(main().querySelector("section h2:not([id])")?.textContent).toBe("History");
    expect(subjects()).toEqual(["s9", "s8", "s2"]);
    const [own, path, old] = entries();
    expect(own?.hasAttribute("data-own")).toBe(true);
    expect(own?.querySelector("header")?.firstElementChild?.textContent).toBe("You");
    const chip = (e: HTMLElement | undefined): HTMLAnchorElement | null | undefined =>
      e?.querySelector(".cp-chip a");
    expect(chip(own)?.textContent).toBe("You and @alpha");
    expect(chip(own)?.getAttribute("href")).toBe("/messages/7");
    expect(chip(own)?.classList.contains("cp-mono")).toBe(false);
    expect(chip(path)?.textContent).toBe("/workspace/demo");
    expect(chip(path)?.getAttribute("href")).toBe("/messages/3");
    expect(chip(path)?.classList.contains("cp-mono")).toBe(true);
    expect(path?.querySelector("header a")?.getAttribute("href")).toBe("/agents/alpha");
    expect(own?.querySelector("footer")?.textContent).toBe("Read by 1 of 1");
    expect(path?.querySelector("footer")?.textContent).toBe("Reached no one.");
    expect(old?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(at - 2 * 24 * hour).toISOString(),
    );
    const days = [...main().querySelectorAll("li.cp-feed-day")];
    expect(days.length).toBe(2);
    expect(days[1]?.nextElementSibling).toBe(old);
    expect(main().querySelector(".cp-feed")?.nextElementSibling).toBeNull();
  });

  it("says when it has no messages, in the retention's words", async () => {
    card(agent());
    start("/agents/alpha");
    await until(() => {
      expect(main().querySelector("section .cp-empty")?.textContent).toBe(
        "No messages in the last 72 hours.",
      );
    });
  });

  it("Show older adds the next page after the oldest, then leaves for its first message", async () => {
    card(agent());
    const asked = history({
      newest: page([entry(8), entry(9)], "c8"),
      c8: page([entry(4), entry(5)]),
    });
    start("/agents/alpha");
    await shown(2);
    const older = await rested("Show older", main());
    const foot = older.closest(".cp-list-foot");
    expect(foot?.tagName).toBe("DIV");
    expect(main().querySelector(".cp-feed")?.nextElementSibling).toBe(foot);
    older.focus();
    older.click();
    await shown(4);
    expect(subjects()).toEqual(["s9", "s8", "s5", "s4"]);
    expect(asked.at(-1)?.get("cursor")).toBe("c8");
    expect(asked.at(-1)?.get("from")).toBe("alpha");
    await until(() => {
      expect(older.isConnected).toBe(false);
    });
    expect(document.activeElement).toBe(entries()[2]);
    await until(() => {
      expect(document.body.querySelector('[aria-live="polite"]')?.textContent).toBe(
        "2 older messages",
      );
    });
  });

  it("says a failed Show older, keeps what it shows, and its button reads Retry", async () => {
    card(agent());
    history({ newest: page([entry(9)], "c9"), c9: busy() });
    start("/agents/alpha");
    await shown(1);
    (await rested("Show older", main())).click();
    await until(() => {
      expect(document.body.querySelector('[aria-live="polite"]')?.textContent).toBe(
        "Older messages could not be loaded.",
      );
    });
    expect(subjects()).toEqual(["s9"]);
    expect((await rested("Retry", main())).closest(".cp-list-foot")).not.toBeNull();
  });

  it("shows the server's words when the history fails, and Retry loads it", async () => {
    card(agent());
    let first = true;
    history({
      newest: () => {
        if (first) {
          first = false;
          return busy();
        }
        return page([entry(9)]);
      },
    });
    start("/agents/alpha");
    await until(() => {
      expect(main().querySelector('section .cp-notice[data-tone="danger"]')?.textContent).toContain(
        "History could not be loaded. The store is busy.",
      );
    });
    button("Retry", main()).click();
    await shown(1);
    expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
  });

  it("loads a failed history again when the stream reports a change to a conversation", async () => {
    card(agent());
    let first = true;
    const asked = history({
      newest: () => {
        if (first) {
          first = false;
          return busy();
        }
        return page([entry(9)]);
      },
    });
    start("/agents/alpha");
    await until(() => {
      expect(main().querySelector('section .cp-notice[data-tone="danger"]')?.textContent).toContain(
        "History could not be loaded.",
      );
    });
    emit({ conversations: [7], agents: false });
    await shown(1);
    expect(asked.length).toBe(2);
    expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
  });

  it("draws the history a returning card loads, over a refresh it replaced that fails late", async () => {
    card(agent(), gone, agent());
    const held = Promise.withResolvers<undefined>();
    let call = 0;
    history({
      newest: async () => {
        call++;
        if (call === 1) {
          return page([entry(9)]);
        }
        if (call === 2) {
          await held.promise;
          return busy();
        }
        return page([entry(9), entry(10)]);
      },
    });
    start("/agents/alpha");
    await shown(1);
    emit({ conversations: [7], agents: false });
    await until(() => {
      expect(call).toBe(2);
    });
    emit({ conversations: [], agents: true });
    await until(() => {
      expect(main().querySelector(".cp-empty strong")?.textContent).toBe("No agent called @alpha.");
    });
    emit({ conversations: [], agents: true });
    await shown(2);
    held.resolve(undefined);
    await delay(50);
    expect(subjects()).toEqual(["s10", "s9"]);
    expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
  });

  it("follows the live stream: an agents change reads the card and reservations again and redraws only what moved, a post folds in on top", async () => {
    const asked = card(agent({ description: "first" }));
    const reservations = holds(reservationsOf([]), reservationsOf([reservation()]));
    let newest = page([entry(8), entry(9)], "c8");
    const queries = history({
      newest: () => newest,
      c8: page([entry(5)], "c5"),
      c5: page([entry(4)]),
    });
    start("/agents/alpha");
    await shown(2);
    (await rested("Show older", main())).click();
    await shown(3);
    const panel = main().querySelector("dl.cp-facts");
    const historyReads = queries.length;

    emit({ conversations: [], agents: true });
    await until(() => {
      expect(table()).not.toBeNull();
    });
    expect(asked.n).toBe(2);
    expect(reservations.length).toBe(2);
    expect(queries.length).toBe(historyReads);
    expect(main().querySelector("dl.cp-facts")).toBe(panel);

    const kept = entries()[2];
    newest = page([entry(8), entry(9), entry(10)], "c8");
    emit({ conversations: [7], agents: false });
    await shown(4);
    expect(subjects()).toEqual(["s10", "s9", "s8", "s5"]);
    expect(entries()[3]).toBe(kept);
    expect(asked.n).toBe(2);
    (await rested("Show older", main())).click();
    await shown(5);
    expect(queries.at(-1)?.get("cursor")).toBe("c5");
  });

  it("a refresh reads the older pages again: an expired message leaves, a changed one is redrawn in place", async () => {
    card(agent());
    let changed = false;
    const asked = history({
      newest: page([entry(8), entry(9)], "c8"),
      c8: () =>
        changed
          ? page([entry(3), entry(4, { read: { read: 1, total: 1 } })], "c3")
          : page([entry(4), entry(5)], "c4"),
      c3: page([entry(2)]),
    });
    start("/agents/alpha");
    await shown(2);
    (await rested("Show older", main())).click();
    await shown(4);
    const fourth = entries()[3];
    expect(fourth?.querySelector("footer")?.textContent).toBe("Read by 0 of 1");

    changed = true;
    emit({ conversations: [7], agents: false });
    await until(() => {
      expect(subjects()).toEqual(["s9", "s8", "s4", "s3"]);
    });
    expect(entries()[2]).toBe(fourth);
    expect(fourth?.querySelector("footer")?.textContent).toBe("Read by 1 of 1");
    expect(asked.at(-1)?.get("cursor")).toBe("c8");

    (await rested("Show older", main())).click();
    await shown(5);
    expect(asked.at(-1)?.get("cursor")).toBe("c3");
  });

  it("fetches a post that lands while the first history page loads, once that page is shown", async () => {
    card(agent());
    const held = Promise.withResolvers<undefined>();
    let newest = page([entry(9)]);
    const asked = history({
      newest: async () => {
        const answer = newest;
        await held.promise;
        return answer;
      },
    });
    start("/agents/alpha");
    await until(() => {
      expect(asked.length).toBe(1);
    });
    newest = page([entry(9), entry(10)]);
    emit({ conversations: [7], agents: false });
    held.resolve(undefined);
    await shown(2);
    expect(subjects()).toEqual(["s10", "s9"]);
  });

  it("draws a change that lands while the card first loads, and keeps it over the older answer", async () => {
    const held = Promise.withResolvers<undefined>();
    const asked = card(
      async () => {
        await held.promise;
        return agent({ description: "first" });
      },
      agent({ description: "second" }),
    );
    start("/agents/alpha");
    await until(() => {
      expect(main().querySelector('div[aria-busy="true"]')).not.toBeNull();
    });
    emit({ conversations: [], agents: true });
    held.resolve(undefined);
    await until(() => {
      expect(main().querySelector("div[aria-busy]")).toBeNull();
      expect(facts()["Description"]?.textContent).toBe("second");
    });
    expect(asked.n).toBe(2);
  });

  it("draws a card refresh that finishes while more agents changes arrive, then reads once more for them", async () => {
    const second = Promise.withResolvers<undefined>();
    const third = Promise.withResolvers<undefined>();
    const asked = card(
      agent({ description: "first" }),
      async () => {
        await second.promise;
        return agent({ description: "second" });
      },
      async () => {
        await third.promise;
        return agent({ description: "third" });
      },
      agent({ description: "fourth" }),
    );
    start("/agents/alpha");
    await loaded();
    expect(facts()["Description"]?.textContent).toBe("first");

    emit({ conversations: [], agents: true });
    await until(() => {
      expect(asked.n).toBe(2);
    });
    emit({ conversations: [], agents: true });
    emit({ conversations: [], agents: true });
    second.resolve(undefined);
    await until(() => {
      expect(facts()["Description"]?.textContent).toBe("second");
    });
    await until(() => {
      expect(asked.n).toBe(3);
    });
    third.resolve(undefined);
    await until(() => {
      expect(facts()["Description"]?.textContent).toBe("third");
    });

    emit({ conversations: [], agents: true });
    await until(() => {
      expect(facts()["Description"]?.textContent).toBe("fourth");
    });
    expect(asked.n).toBe(4);
  });

  it("a resync during the card's first load replaces it, and settles once its own card is shown", async () => {
    const first = Promise.withResolvers<undefined>();
    const second = Promise.withResolvers<undefined>();
    const asked = card(
      async () => {
        await first.promise;
        return agent({ description: "first" });
      },
      async () => {
        await second.promise;
        return agent({ description: "second" });
      },
    );
    start("/agents/alpha");
    await until(() => {
      expect(asked.n).toBe(1);
    });
    let settled = false;
    const resynced = Promise.all(
      h.watchers.map((w) => w.resync?.(new AbortController().signal)),
    ).then(() => {
      settled = true;
    });
    await until(() => {
      expect(asked.n).toBe(2);
    });
    first.resolve(undefined);
    await delay(50);
    expect(settled).toBe(false);
    expect(main().querySelector("dl.cp-facts")).toBeNull();

    second.resolve(undefined);
    await resynced;
    expect(facts()["Description"]?.textContent).toBe("second");
  });

  it("keeps the card under a notice when a refresh fails, and its Retry refreshes it", async () => {
    card(agent({ description: "first" }), busy(), agent({ description: "second" }));
    start("/agents/alpha");
    await loaded();

    emit({ conversations: [], agents: true });
    await until(() => {
      expect(
        main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')?.textContent,
      ).toBe("@alpha could not be refreshed. The store is busy.Retry");
    });
    expect(facts()["Description"]?.textContent).toBe("first");
    button("Retry", main()).click();
    await until(() => {
      expect(facts()["Description"]?.textContent).toBe("second");
    });
    expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
  });

  it("keeps the history under a notice when a refresh fails", async () => {
    card(agent());
    let fail = false;
    history({ newest: () => (fail ? busy() : page([entry(9)])) });
    start("/agents/alpha");
    await shown(1);
    fail = true;
    emit({ conversations: [7], agents: false });
    await until(() => {
      expect(main().querySelector('section .cp-notice[data-tone="danger"]')?.textContent).toContain(
        "History could not be refreshed. The store is busy.",
      );
    });
    expect(subjects()).toEqual(["s9"]);
    fail = false;
    button("Retry", main()).click();
    await until(() => {
      expect(main().querySelector('.cp-notice[data-tone="danger"]:not([hidden])')).toBeNull();
    });
  });

  it("Message @name opens the New message dialog to it, and a send opens the conversation", async () => {
    card(agent());
    worker.use(
      serveCreatePost({
        notices: [],
        recipients: { total: 1, same_environment: 0, other: 1 },
        message: 70,
        thread: 7,
      }),
    );
    start("/agents/alpha");
    await loaded();
    const write = button("Message @alpha", main());
    write.focus();
    write.click();
    const dialog = document.getElementById("new-message") as HTMLDialogElement;
    await until(() => {
      expect(dialog.open).toBe(true);
    });
    expect((document.getElementById("new-message-to") as HTMLInputElement).value).toBe("@alpha");
    expect(document.activeElement).toBe(document.getElementById("new-message-subject"));
    (document.getElementById("new-message-subject") as HTMLInputElement).value = "Hello";
    button("Send", dialog).click();
    await until(() => {
      expect(location.pathname).toBe("/messages/7");
    });
  });
});

describe("the user's own page", () => {
  it("is no agent's page, so it offers no Message button and reads no history", async () => {
    const asked = history({ newest: page([]) });
    start("/agents/user");
    await until(() => {
      expect(main().querySelector(".cp-empty strong")?.textContent).toBe("No agent called @user.");
    });
    expect(button("Message @user", main()).hidden).toBe(true);
    await delay(50);
    expect(asked.length).toBe(0);
  });
});

describe("the agent page under a right-to-left page", () => {
  const direction = (n: Element | null | undefined): string =>
    n === null || n === undefined ? "missing" : getComputedStyle(n).direction;

  it("keeps the name, the card's facts, the reservations and the history in their own direction", async () => {
    document.documentElement.dir = "rtl";
    try {
      card(
        agent({ description: "Builds the web UI", host: "borgcube", paths: ["/workspace/grelot"] }),
      );
      holds(reservationsOf([reservation({ reason: "fixing the feed" })]));
      history({ newest: page([entry(1)]) });
      start("/agents/alpha");
      await loaded();
      await shown(1);
      await until(() => {
        expect(table()).not.toBeNull();
      });
      const f = facts();
      const cells = main().querySelectorAll("table.cp-table tbody tr > *");
      const [first] = entries();

      expect({
        name: direction(main().querySelector("h1")),
        crumb: direction(main().querySelector('nav.cp-crumbs [aria-current="page"]')),
        description: direction(f["Description"]?.firstElementChild),
        machine: direction(f["Machine"]?.firstElementChild),
        path: direction(f["Paths"]?.querySelector("li")),
        reservedPath: direction(cells[0]?.querySelector("code")),
        reason: direction(cells[3]),
        subject: direction(first?.querySelector("h3")),
        body: direction(first?.querySelector(".cp-prose")),
      }).toEqual({
        name: "ltr",
        crumb: "ltr",
        description: "ltr",
        machine: "ltr",
        path: "ltr",
        reservedPath: "ltr",
        reason: "ltr",
        subject: "ltr",
        body: "ltr",
      });
      expect(direction(main())).toBe("rtl");
    } finally {
      document.documentElement.removeAttribute("dir");
    }
  });

  it("keeps the name in a failed card's notice in its own direction", async () => {
    document.documentElement.dir = "rtl";
    try {
      card(busy());
      start("/agents/alpha");
      await until(() => {
        expect(main().querySelector('.cp-notice[data-tone="danger"] p')).not.toBeNull();
      });
      const words = main().querySelector('.cp-notice[data-tone="danger"] p');
      expect(words?.textContent).toBe("@alpha could not be loaded. The store is busy.");
      expect(direction(words?.querySelector("bdi"))).toBe("ltr");
    } finally {
      document.documentElement.removeAttribute("dir");
    }
  });
});
