import type {
  AbortRequest,
  AckRequest,
  Chunk,
  Cursor,
  HelloPayload,
  KeyPayload,
  ErrorPayload,
  EgressDetails,
  EgressEntry,
  EgressRequest,
  EgressResult,
  EgressUnreadPayload,
  TokenEndpoint,
  TokenFlow,
  TokenRule,
  FinalPayload,
  Frame,
  Message,
  MessageID,
  NoticePayload,
  Page,
  Part,
  PresenceRequest,
  ProgressPayload,
  ReadyPayload,
  SendRequest,
  Sealed,
  StatusPayload,
  ToolCall,
  Turn,
  TurnStartPayload,
} from "../generated/protocol.ts";

import {
  VERSION,
  FRAME_TYPES,
  MaxChunkDataChars,
  MaxEnvelopeChunks,
} from "../generated/protocol.ts";
import { isRecord } from "../shared/type-guards.ts";
import { parseMediaResult } from "./media";

export type Envelope<T extends string, P> = Omit<Frame, "type" | "payload"> & {
  type: T;
  payload: P;
};
export type ClientPayloads = {
  hello: HelloPayload;
  sync: Cursor;
  "msg.send": SendRequest;
  "msg.abort": AbortRequest;
  "egress.request": EgressRequest;
  "msg.ack": AckRequest;
  "msg.status": Record<string, never>;
  presence: PresenceRequest;
  ping: Record<string, never>;
};
export type ClientFrame = {
  [T in keyof ClientPayloads]: Envelope<T, ClientPayloads[T]>;
}[keyof ClientPayloads];
export type ServerFrame =
  | Envelope<"ready", ReadyPayload>
  | Envelope<"turn.start", TurnStartPayload>
  | Envelope<"delta" | "snapshot", ProgressPayload>
  | Envelope<"msg.final", FinalPayload>
  | Envelope<"msg.status", StatusPayload>
  | Envelope<"notice", NoticePayload>
  | Envelope<"egress.result", EgressResult>
  | Envelope<"egress.unread", EgressUnreadPayload>
  | Envelope<"error", ErrorPayload>
  | Envelope<"pong", Record<string, never>>;

export const decimal = (value: unknown): value is string =>
  typeof value === "string" &&
  /^(0|[1-9]\d{0,18})$/u.test(value) &&
  BigInt(value) <= 9223372036854775807n;
const integer = (value: unknown): value is number => Number.isInteger(value);
const optionalString = (value: unknown) => value === undefined || typeof value === "string";
const optionalBool = (value: unknown) => value === undefined || typeof value === "boolean";
const call = (value: unknown): value is ToolCall =>
  isRecord(value) &&
  typeof value.id === "string" &&
  typeof value.name === "string" &&
  typeof value.arguments === "string";
const identity = (value: unknown): value is MessageID =>
  isRecord(value) && decimal(value.turn) && integer(value.ordinal);
function part(value: unknown): value is Part {
  return (
    isRecord(value) &&
    integer(value.ordinal) &&
    typeof value.part_type === "string" &&
    [
      value.text,
      value.content,
      value.tool_call_id,
      value.disposition,
      value.media_kind,
      value.media_ref,
    ].every((field) => optionalString(field)) &&
    optionalBool(value.is_error) &&
    (value.tool_call === undefined || call(value.tool_call))
  );
}
function message(value: unknown): value is Message {
  return (
    isRecord(value) &&
    integer(value.ordinal) &&
    typeof value.role === "string" &&
    Array.isArray(value.parts) &&
    value.parts.every(part)
  );
}

function isEnvelope(value: unknown): value is Frame {
  return (
    isRecord(value) &&
    value.v === VERSION &&
    typeof value.id === "string" &&
    typeof value.type === "string" &&
    typeof value.ts === "string" &&
    decimal(value.seq) &&
    isRecord(value.payload)
  );
}

const stringArray = (value: unknown): value is string[] =>
  Array.isArray(value) && value.every((item) => typeof item === "string");
const egressEntry = (value: unknown): value is EgressEntry =>
  isRecord(value) &&
  typeof value.id === "string" &&
  typeof value.method === "string" &&
  typeof value.destination === "string" &&
  typeof value.expires_at === "string" &&
  stringArray(value.risks);
const tokenEndpoint = (value: unknown): value is TokenEndpoint =>
  isRecord(value) &&
  typeof value.host === "string" &&
  typeof value.method === "string" &&
  typeof value.path === "string" &&
  optionalString(value.field) &&
  optionalString(value.part);
const tokenFlow = (value: unknown): value is TokenFlow =>
  isRecord(value) &&
  tokenEndpoint(value.source) &&
  tokenEndpoint(value.destination) &&
  typeof value.with_credential === "boolean";
const tokenRule = (value: unknown): value is TokenRule =>
  isRecord(value) &&
  typeof value.id === "string" &&
  tokenFlow(value.flow) &&
  (value.pattern === undefined || tokenFlow(value.pattern)) &&
  typeof value.created_at === "string" &&
  optionalString(value.expires_at);
const egressDetails = (value: unknown): value is EgressDetails =>
  isRecord(value) &&
  egressEntry(value.entry) &&
  (value.rule === undefined || tokenRule(value.rule)) &&
  typeof value.url === "string" &&
  typeof value.body === "string" &&
  (value.body_bytes === undefined ||
    (typeof value.body_bytes === "number" &&
      Number.isSafeInteger(value.body_bytes) &&
      value.body_bytes >= 0)) &&
  optionalBool(value.partial) &&
  optionalBool(value.location_metadata) &&
  (value.images === undefined ||
    (stringArray(value.images) &&
      value.images.length <= 4 &&
      value.images.every((image) => image.startsWith("iVBOR") || image.startsWith("/9j/")))) &&
  stringArray(value.headers);

function isServerFrame(f: Frame): f is ServerFrame {
  const p = f.payload;
  if (!isRecord(p)) return false;
  switch (f.type) {
    case "ready":
      return decimal(p.cursor) && decimal(p.head_seq) && typeof p.device_id === "string";
    case "turn.start":
      return decimal(p.turn) && identity(p.msg) && optionalBool(p.background);
    case "delta":
    case "snapshot":
      return (
        identity(p.msg) &&
        decimal(p.seq) &&
        typeof p.kind === "string" &&
        typeof p.text === "string" &&
        optionalString(p.reasoning) &&
        optionalString(p.model_ref) &&
        (p.loop_turn === undefined || integer(p.loop_turn)) &&
        optionalBool(p.is_error) &&
        (p.call === undefined || call(p.call))
      );
    case "msg.final":
      return (
        identity(p.msg) &&
        typeof p.full_text === "string" &&
        typeof p.status === "string" &&
        optionalString(p.model_ref) &&
        (p.message === undefined || message(p.message))
      );
    case "msg.status":
      return (
        decimal(p.turn) &&
        typeof p.state === "string" &&
        typeof p.queued === "boolean" &&
        optionalString(p.client_msg_id)
      );
    case "egress.unread":
      return integer(p.count) && p.count >= 0;
    case "egress.result":
      return (
        typeof p.status === "string" &&
        (p.pending === undefined || (Array.isArray(p.pending) && p.pending.every(egressEntry))) &&
        (p.rules === undefined || (Array.isArray(p.rules) && p.rules.every(tokenRule))) &&
        (p.suggestions === undefined ||
          (Array.isArray(p.suggestions) && p.suggestions.every(tokenRule))) &&
        (p.details === undefined || egressDetails(p.details)) &&
        (p.upstream_status === undefined || integer(p.upstream_status))
      );
    case "notice":
      return typeof p.code === "string" && typeof p.text === "string";
    case "error":
      return (
        typeof p.code === "string" &&
        typeof p.ref === "string" &&
        (p.head_seq === undefined || decimal(p.head_seq))
      );
    case "pong":
      return Object.keys(p).length === 0;
    default:
      return false;
  }
}

function isClientFrame(f: Frame): f is ClientFrame {
  const p = f.payload;
  if (!isRecord(p)) return false;
  switch (f.type) {
    case "hello":
      return decimal(p.cursor) && typeof p.public_key === "string" && typeof p.binding === "string";
    case "sync":
      return decimal(p.cursor);
    case "msg.send":
      if (typeof p.client_msg_id !== "string" || typeof p.text !== "string") return false;
      if (p.parts === undefined) return true;
      try {
        parseMediaResult({ parts: p.parts });
        return true;
      } catch {
        return false;
      }
    case "egress.request":
      return typeof p.action === "string" && optionalString(p.id);
    case "msg.abort":
      return decimal(p.turn);
    case "msg.ack":
      return decimal(p.seq);
    case "presence":
      return typeof p.fg === "boolean";
    case "msg.status":
    case "ping":
      return Object.keys(p).length === 0;
    default:
      return false;
  }
}

export function parseClientFrame(data: string): ClientFrame {
  const value: unknown = JSON.parse(data);
  if (!isEnvelope(value) || !isClientFrame(value)) {
    throw new Error("Unsupported client chat frame.");
  }
  return value;
}

export function parseFrame(data: string): ServerFrame {
  const f: unknown = JSON.parse(data);
  return parseFrameValue(f);
}

export function parseFrameValue(f: unknown): ServerFrame {
  if (!isEnvelope(f)) {
    throw new Error("The server sent an unsupported chat frame. Refresh after updating q15.");
  }
  if (!isServerFrame(f)) {
    throw new Error(`Unsupported chat event: ${f.type}. Refresh after updating q15.`);
  }
  return f;
}

function isTurn(value: unknown): value is Turn {
  return (
    isRecord(value) &&
    decimal(value.seq) &&
    typeof value.created_at === "string" &&
    Array.isArray(value.messages) &&
    value.messages.every(message)
  );
}

function isPage(value: unknown): value is Page {
  return (
    isRecord(value) &&
    decimal(value.head_seq) &&
    typeof value.has_more === "boolean" &&
    Array.isArray(value.turns) &&
    value.turns.every(isTurn)
  );
}

export function parsePage(value: unknown): Page {
  if (!isPage(value)) throw new Error("The server returned unsupported history.");
  return value;
}

export const compareSeq = (a: string, b: string) =>
  BigInt(a) < BigInt(b) ? -1 : BigInt(a) > BigInt(b) ? 1 : 0;

export type WireFrame = Frame | Envelope<"key", KeyPayload>;
export function parseWireFrame(data: string): WireFrame {
  const value: unknown = JSON.parse(data);
  if (!isEnvelope(value) || !FRAME_TYPES.some((kind) => kind === value.type))
    throw new Error("The server sent an unsupported chat frame. Refresh after updating q15.");
  if (value.type === "key") {
    const p = value.payload;
    if (
      !isRecord(p) ||
      typeof p.public_key !== "string" ||
      typeof p.binding !== "string" ||
      typeof p.channel_id !== "string"
    )
      throw new Error("Invalid content key.");
    return {
      ...value,
      type: "key",
      payload: { public_key: p.public_key, binding: p.binding, channel_id: p.channel_id },
    };
  }
  return value;
}

function sealedChunk(value: unknown): value is Chunk {
  return (
    isRecord(value) &&
    typeof value.index === "number" &&
    Number.isInteger(value.index) &&
    typeof value.final === "boolean" &&
    typeof value.data === "string" &&
    value.data.length <= MaxChunkDataChars
  );
}
export function parseSealed(value: unknown): Sealed {
  if (
    !isRecord(value) ||
    value.version !== 1 ||
    typeof value.stream !== "string" ||
    !Array.isArray(value.chunks) ||
    value.chunks.length === 0 ||
    value.chunks.length > MaxEnvelopeChunks
  )
    throw new Error("Unsupported sealed envelope.");
  const chunks: unknown[] = value.chunks;
  if (!chunks.every((chunk) => sealedChunk(chunk))) throw new Error("Unsupported sealed envelope.");
  return { version: 1, stream: value.stream, chunks };
}
