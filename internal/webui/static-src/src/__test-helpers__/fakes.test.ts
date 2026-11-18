import { setupWorker } from "msw/browser";
import { afterEach, beforeAll, describe, expect, it } from "vitest";

import {
  getConversation,
  getSettings,
  getSettingsEndpoint,
  listConversations,
  putSettings,
} from "../wire/client.gen.js";
import type { Settings } from "../wire/types.gen.js";
import {
  refuse,
  serveGetConversation,
  serveGetSettings,
  serveListConversations,
  servePutSettings,
} from "./fakes.js";

const worker = setupWorker();

beforeAll(async () => {
  await worker.start({ quiet: true, onUnhandledFrame: "error" });
});

afterEach(() => {
  worker.resetHandlers();
});

const settings: Settings = {
  revision: 3,
  retention_ms: 72 * 3_600_000,
  retention_min_ms: 3_600_000,
  retention_max_ms: 2160 * 3_600_000,
  methods: { password: true, passkeys: true, oidc: false },
  oidc_configured: false,
};

const withoutRevision = (): Settings => {
  const { revision: _, ...rest } = settings;
  return rest as Settings;
};

describe("a fake built from the wire package", () => {
  it("answers the generated client at its endpoint's path", async () => {
    expect(getSettingsEndpoint.path).toBe("/v1/settings");
    worker.use(serveGetSettings(settings));
    await expect(getSettings()).resolves.toEqual({ ok: true, data: settings });
  });

  it("refuses to build from an answer the decoder refuses", () => {
    expect(() => serveGetSettings(withoutRevision())).toThrow(TypeError);
  });

  it("fails the request when a computed answer is one the decoder refuses", async () => {
    worker.use(serveGetSettings(() => withoutRevision()));
    const got = await getSettings();
    expect(got.ok).toBe(false);
    expect(got.ok ? 0 : got.status).toBe(500);
  });

  it("hands a computed answer the request's path parameters and query", async () => {
    const seen: string[] = [];
    worker.use(
      serveGetConversation(({ params }) => {
        seen.push(`id=${params["id"] ?? ""}`);
        return refuse("not_found", 404, { reason: "conversation" });
      }),
      serveListConversations(({ query }) => {
        seen.push(`kind=${query.get("kind") ?? ""}`);
        return refuse("invalid", 400);
      }),
    );
    await getConversation({ id: 7 });
    await listConversations({ kind: "direct" });
    expect(seen).toEqual(["id=7", "kind=direct"]);
  });
});

describe("a refusal fake", () => {
  it("reaches the client with its code, status and reason", async () => {
    worker.use(serveGetConversation(refuse("not_found", 404, { reason: "conversation" })));
    const got = await getConversation({ id: 7 });
    expect(got).toMatchObject({
      ok: false,
      status: 404,
      code: "not_found",
      reason: "conversation",
    });
  });

  it("reaches the client with its field errors", async () => {
    const fields = [{ field: "retention_ms", code: "out_of_range" as const, min: 1, max: 2 }];
    worker.use(servePutSettings(refuse("invalid", 400, { fields })));
    const got = await putSettings({
      body: { revision: 3, retention_ms: 0, methods: settings.methods },
    });
    expect(got).toMatchObject({ ok: false, code: "invalid", fields });
  });

  it("reaches the client with the wait its envelope names", async () => {
    worker.use(serveGetSettings(refuse("rate_limited", 429, { retry_after_ms: 1500 })));
    const got = await getSettings();
    expect(got).toMatchObject({ ok: false, code: "rate_limited", retryAfterMs: 1500 });
  });

  it("names only the codes its endpoint answers", () => {
    // @ts-expect-error getSettings never answers not_found.
    expect(() => serveGetSettings(refuse("not_found", 404))).toThrow(TypeError);
  });

  it("carries only field codes the wire package declares", () => {
    expect(() =>
      // @ts-expect-error nope is no wire.FieldCode.
      servePutSettings(refuse("invalid", 400, { fields: [{ field: "x", code: "nope" }] })),
    ).toThrow(TypeError);
  });
});
