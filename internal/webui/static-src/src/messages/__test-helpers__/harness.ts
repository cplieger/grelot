import { signal } from "@cplieger/reactive/signal";
import { installAnchors } from "@cplieger/ui/anchor";
import { installAnnouncer } from "@cplieger/ui/announce";
import { installDialogs } from "@cplieger/ui/dialog";
import { createTheme } from "@cplieger/ui/theme";
import { http, HttpResponse } from "msw";
import { setupWorker } from "msw/browser";
import { afterEach, beforeAll, beforeEach, expect } from "vitest";

import {
  refuse,
  serveGetAgent,
  serveGetConversation,
  serveGetSettings,
  serveListAgents,
  serveListConversationPosts,
  serveListConversations,
  serveListReservations,
  serveMarkConversationRead,
  type Refusal,
} from "../../__test-helpers__/fakes.js";
import { meAnswer } from "../../__test-helpers__/me.js";
import { until } from "../../__test-helpers__/until.js";
import type { Connection, Live } from "../../live.js";
import { startRouter } from "../../router.js";
import { startShell, type FrameScreen, type ScreenMount, type Screens } from "../../shell.js";
import type {
  Agent,
  Changed,
  Conversation,
  Conversations,
  ConversationSummary,
  ConversationThread,
  Post,
  Settings,
} from "../../wire/types.gen.js";
import { mountAgent } from "../agent.js";
import { messagesScreen } from "../screen.js";

type Watcher = Parameters<Live["watch"]>[0];
/** One answer of GET /v1/conversations: a page, a refusal, or either once a test lets it go. */
export type Answer = () => Conversations | Refusal | Promise<Conversations | Refusal>;

export const worker = setupWorker();
export const hour = 3_600_000;
export const at = Date.parse("2026-11-13T09:40:00Z");

/** The RFC 3339 instant ms after the epoch, as the server writes one. */
export const iso = (ms: number): string => new Date(ms).toISOString();

/** What the Messages tests share: the page, the fake stream and the fake server's answers. */
export const h = {
  page: new AbortController(),
  root: document.createElement("div"),
  watchers: [] as Watcher[],
  /** The query of each GET /v1/conversations request, in order. */
  asked: [] as URLSearchParams[],
  /** The answers GET /v1/conversations gives in turn; the last one repeats. */
  answers: [] as Answer[],
  /** Each listed row's thread, which GET /v1/conversations/{id} answers by default. */
  threads: new Map<number, ConversationThread>(),
};

const live: Live = {
  connection: signal<Connection>({ kind: "live" }),
  watch: (w, lifetime) => {
    h.watchers.push(w);
    lifetime.addEventListener("abort", () => {
      h.watchers = h.watchers.filter((x) => x !== w);
    });
  },
  reconnect: () => undefined,
};

export function row(id: number, over: Partial<ConversationSummary> = {}): ConversationSummary {
  const r: ConversationSummary = {
    id,
    kind: "path",
    title: `/workspace/r${String(id)}`,
    path: `/workspace/r${String(id)}`,
    last: { id: id * 10, from: "bravo", subject: "s", preview: `p${String(id)}`, at: iso(at) },
    participants: 2,
    unread: 0,
    ...over,
  };
  const { kind, title, path, agents } = r;
  h.threads.set(id, {
    id,
    kind,
    title,
    ...(path === undefined ? {} : { path }),
    ...(agents === undefined ? {} : { agents }),
  });
  return r;
}

/** A page of rows; over sets next_cursor, total or counts. */
export function pageOf(
  items: ConversationSummary[],
  over: Partial<Conversations> = {},
): Conversations {
  return { items, total: items.length, counts: { threads: items.length, direct: 0 }, ...over };
}

export function answer(...pages: Conversations[]): void {
  h.answers = pages.map((p) => () => p);
}

/** The refusal a store that cannot answer in time gives, in the server's words. */
export const busy = (error = "The store is busy."): Refusal =>
  refuse("timeout", 503, { error, retry_after_ms: 1000 });

export function settingsOf(over: Partial<Settings> = {}): Settings {
  return {
    revision: 0,
    retention_ms: 72 * hour,
    retention_min_ms: hour,
    retention_max_ms: 2160 * hour,
    methods: { password: true, passkeys: true, oidc: false },
    oidc_configured: false,
    ...over,
  };
}

/** A live agent as GET /v1/agents lists it to the person: no relation, nothing held. */
export function agentOf(name: string, over: Partial<Agent> = {}): Agent {
  return {
    name,
    description: "d",
    state: "live",
    host: "",
    os: "",
    arch: "",
    relation: "unknown",
    paths: [],
    follows: [],
    reservations: [],
    queued: [],
    delegates: [],
    online: false,
    registered_at: iso(at),
    expires_at: iso(at + hour),
    ...over,
  };
}

/** The thread of row id with nothing around it. */
export function conversationOf(id: number, over: Partial<Conversation> = {}): Conversation {
  const thread = h.threads.get(id) ?? { id, kind: "path", title: `/workspace/r${String(id)}` };
  return { ...thread, followers: [], remaining: [], ...over };
}

/** A post of thread 1 from @bravo, minutes before at by its id. */
export function postOf(id: number, over: Partial<Post> = {}): Post {
  return {
    id,
    thread: 1,
    from: "bravo",
    from_kind: "agent",
    subject: `s${String(id)}`,
    body: `b${String(id)}`,
    read: { read: 1, total: 2 },
    at: iso(at - (10 - id) * 60_000),
    ...over,
  };
}

/** Starts the app at href; screens replaces any screen, such as the pending Statistics. */
export function start(
  href: string,
  screens: Partial<Screens> = {},
): ReturnType<typeof startRouter> {
  history.replaceState(null, "", href);
  const router = startRouter(h.page.signal);
  const pending =
    <S extends FrameScreen>(): ScreenMount<S> =>
    (host) => {
      host.append(document.createElement("h1"));
      return {};
    };
  startShell({
    root: h.root,
    router,
    live,
    theme: createTheme({
      storageKey: "grelot.test.theme",
      storage: { get: () => null, set: () => undefined },
      signal: h.page.signal,
    }),
    resolvedTheme: signal<"light" | "dark">("light"),
    signal: h.page.signal,
    screens: {
      messages: messagesScreen(),
      agent: mountAgent,
      statistics: pending(),
      settings: pending(),
      ...screens,
    },
  });
  return router;
}

/** Ends the page and clears it, so a test can start a second one. */
export function restart(): void {
  h.page.abort();
  h.page = new AbortController();
  h.root.replaceChildren();
}

/** The live stream reports change to every open view. */
export function emit(change: Changed): void {
  for (const w of h.watchers) {
    w.changed?.(change);
  }
}

export function button(word: string, within: ParentNode = h.root): HTMLButtonElement {
  const found = [...within.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent === word,
  );
  if (found === undefined) {
    throw new Error(`no button reads ${word}`);
  }
  return found;
}

/**
 * The button reading word once it is at rest: a busy button reads its busy
 * words for at least busyMin after slow work, which a loaded runner hits.
 */
export function rested(word: string, within: ParentNode = h.root): Promise<HTMLButtonElement> {
  return until(() => button(word, within));
}

export const links = (): HTMLAnchorElement[] => [
  ...h.root.querySelectorAll<HTMLAnchorElement>("a.cp-list-row"),
];

export const titles = (): string[] =>
  links().map((a) => a.querySelector(".cp-truncate")?.textContent ?? "");

export async function rowsShown(want: string[]): Promise<void> {
  await until(() => {
    expect(titles()).toEqual(want);
  });
}

/** Registers the hooks every Messages test file runs under. */
export function useMessagesHarness(): void {
  beforeAll(async () => {
    await worker.start({ quiet: true, onUnhandledFrame: "error" });
  });

  beforeEach(() => {
    h.root = document.createElement("div");
    document.body.append(h.root);
    installAnnouncer({ signal: h.page.signal });
    installDialogs({ signal: h.page.signal });
    installAnchors({ signal: h.page.signal });
    h.watchers = [];
    h.asked = [];
    h.threads = new Map();
    answer(pageOf([]));
    worker.resetHandlers();
    worker.use(
      http.get("/v1/auth/me", () => HttpResponse.json(meAnswer("mika"))),
      serveGetSettings(settingsOf()),
      serveListAgents({ items: [agentOf("alpha")], total: 1 }),
      serveGetAgent(({ params }) => {
        const name = params["name"] ?? "";
        return name === "alpha" ? agentOf(name) : refuse("not_found", 404, { reason: "agent" });
      }),
      serveListReservations({ items: [], total: 0 }),
      serveListConversations(({ query }) => {
        h.asked.push(query);
        const next = h.answers.length > 1 ? h.answers.shift() : h.answers[0];
        return next === undefined ? pageOf([]) : next();
      }),
      serveGetConversation(({ params }) => {
        const id = Number(params["id"]);
        return h.threads.has(id)
          ? conversationOf(id)
          : refuse("not_found", 404, { reason: "conversation" });
      }),
      serveListConversationPosts({ items: [], total: 0 }),
      serveMarkConversationRead({ read: 0 }),
    );
  });

  afterEach(() => {
    sessionStorage.clear();
    h.page.abort();
    h.page = new AbortController();
    document.body.replaceChildren();
  });
}
