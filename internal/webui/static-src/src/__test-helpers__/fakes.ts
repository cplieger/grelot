import { http, HttpResponse, type HttpHandler } from "msw";

import {
  createPostEndpoint,
  getAgentEndpoint,
  getConversationEndpoint,
  getHistoryEndpoint,
  getReceiptsEndpoint,
  getSettingsEndpoint,
  getStatsEndpoint,
  listAgentsEndpoint,
  listConversationPostsEndpoint,
  listConversationsEndpoint,
  listReservationsEndpoint,
  markConversationReadEndpoint,
  putSettingsEndpoint,
} from "../wire/client.gen.js";
import { decodeError } from "../wire/decoders.gen.js";
import type { FieldError, Error as WireError } from "../wire/types.gen.js";

const refusalMark = Symbol("refusal");

/** An error answer: an envelope the generated decoder accepted, and its status. */
export interface Refusal<C extends string = string> {
  readonly [refusalMark]: true;
  readonly status: number;
  readonly body: WireError;
  // A method keeps C bivariant: a bare Refusal fits any endpoint and is
  // checked when served, while refuse("x") fits only endpoints that answer x.
  forCode?(code: C): void;
}

/** The members a refusal may carry beside its code; error defaults to a placeholder. */
interface RefusalMembers {
  readonly error?: string;
  readonly reason?: string;
  readonly fields?: readonly FieldError[];
  readonly retry_after_ms?: number;
}

/** A refusal with code and status; throws TypeError when the envelope's decoder refuses it. */
export function refuse<C extends string>(
  code: C,
  status: number,
  members: RefusalMembers = {},
): Refusal<C> {
  const body = decodeError({ error: `refused: ${code}`, request_id: "fake", ...members, code });
  return { [refusalMark]: true, status, body };
}

function isRefusal(v: unknown): v is Refusal {
  return typeof v === "object" && v !== null && refusalMark in v;
}

/** What a computed answer sees of the request. */
interface Asked {
  readonly params: Readonly<Record<string, string>>;
  readonly query: URLSearchParams;
  readonly request: Request;
}

/** An answer: the endpoint's response, a refusal, or a Response no server sends, such as a proxy's. */
type Reply<T, E extends string> = T | Refusal<E> | Response;
type Answer<T, E extends string> =
  Reply<T, E> | ((asked: Asked) => Reply<T, E> | Promise<Reply<T, E>>);

interface Endpoint<T, E extends string> {
  readonly method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  readonly path: string;
  readonly codes: readonly E[];
  readonly decode: (v: unknown, status: number) => T;
}

/** The answer's Response once the endpoint's decoder or code list accepts it; throws TypeError when not. */
function respond<T, E extends string>(e: Endpoint<T, E>, reply: Reply<T, E>): Response {
  if (reply instanceof Response) {
    return reply;
  }
  if (isRefusal(reply)) {
    if (!(e.codes as readonly string[]).includes(reply.body.code)) {
      throw new TypeError(`${e.method} ${e.path} never answers ${reply.body.code}`);
    }
    return HttpResponse.json(reply.body, { status: reply.status });
  }
  const json: unknown = JSON.parse(JSON.stringify(reply ?? null));
  e.decode(json, 200);
  return HttpResponse.json(json as object, { status: 200 });
}

function flat(
  params: Record<string, string | readonly string[] | undefined>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(params)) {
    if (typeof v === "string") {
      out[k] = v;
    }
  }
  return out;
}

/**
 * An MSW handler answering the generated endpoint at its method and path.
 * A fixed answer is checked when built; a computed one per request, where
 * an answer the server could not send fails the request with a 500.
 */
function fake<T, E extends string>(e: Endpoint<T, E>): (answer: Answer<T, E>) => HttpHandler {
  const route = e.path.replaceAll(/\{(\w+)\}/g, ":$1");
  const method = e.method.toLowerCase() as "get" | "post" | "put" | "patch" | "delete";
  return (answer) => {
    if (typeof answer !== "function") {
      const fixed = respond(e, answer);
      return http[method](route, () => fixed.clone());
    }
    const compute = answer as (asked: Asked) => Reply<T, E> | Promise<Reply<T, E>>;
    return http[method](route, async ({ params, request }) => {
      const query = new URL(request.url).searchParams;
      const reply = await compute({ params: flat(params), query, request });
      try {
        return respond(e, reply);
      } catch (err) {
        return HttpResponse.text(String(err), { status: 500 });
      }
    });
  };
}

export const serveCreatePost = fake(createPostEndpoint);
export const serveGetAgent = fake(getAgentEndpoint);
export const serveGetConversation = fake(getConversationEndpoint);
export const serveGetHistory = fake(getHistoryEndpoint);
export const serveGetReceipts = fake(getReceiptsEndpoint);
export const serveGetSettings = fake(getSettingsEndpoint);
export const serveGetStats = fake(getStatsEndpoint);
export const serveListAgents = fake(listAgentsEndpoint);
export const serveListConversationPosts = fake(listConversationPostsEndpoint);
export const serveListConversations = fake(listConversationsEndpoint);
export const serveListReservations = fake(listReservationsEndpoint);
export const serveMarkConversationRead = fake(markConversationReadEndpoint);
export const servePutSettings = fake(putSettingsEndpoint);
