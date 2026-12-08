import type { ChatState, Pending } from "../domain/chat";
import type { ServerFrame } from "../domain/protocol";
import type { Attachment, EgressRequest, Page } from "../generated/protocol";
import type { History, Media, Transport } from "./ports";

import { reconcileHistory, reduceFrame } from "../domain/chat";
import { MaxMessageBytes } from "../generated/protocol";

export class ChatStore {
  private state: ChatState = {
    connection: "connecting",
    messages: [],
    live: null,
    pending: [],
    active: null,
    cursor: "0",
    hasMore: false,
    loadingHistory: false,
    notice: null,
    error: null,
  };
  private listeners = new Set<() => void>();
  private turnListeners = new Map<string, Set<() => void>>();
  private seenEvents = new Set<string>();
  private controller?: AbortController;
  private generation = 0;
  private recovering = false;
  private historyBefore = "0";
  private refreshPending = false;
  private awaitingHistory = "0";
  private historyRetries = 0;
  private egressRef: string | null = null;
  private historyRetry?: ReturnType<typeof setTimeout>;

  constructor(
    readonly transport: Transport,
    private readonly history: History,
    readonly media?: Media,
  ) {}
  getSnapshot = () => this.state;
  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };
  getLive = (turn: string) => (this.state.live?.turn === turn ? this.state.live : null);
  subscribeTurn = (turn: string, listener: () => void) => {
    const listeners = this.turnListeners.get(turn) ?? new Set<() => void>();
    listeners.add(listener);
    this.turnListeners.set(turn, listeners);
    return () => {
      listeners.delete(listener);
      if (listeners.size === 0) this.turnListeners.delete(turn);
    };
  };
  private update(patch: Partial<ChatState>) {
    const previous = this.state.live;
    this.state = { ...this.state, ...patch };
    for (const listener of this.listeners) listener();
    if (previous !== this.state.live) {
      const turns = new Set([previous?.turn, this.state.live?.turn]);
      for (const turn of turns) {
        if (turn === undefined) continue;
        for (const listener of this.turnListeners.get(turn) ?? []) listener();
      }
    }
  }

  start() {
    const generation = ++this.generation;
    this.controller = new AbortController();
    this.update({ loadingHistory: false });
    this.transport.start(
      {
        frame: (value) => this.consume(value),
        error: (error) => this.update({ error }),
        connection: (connection) => {
          this.seenEvents.clear();
          if (connection === "connected") this.transport.watchApprovals?.();
          const pending =
            connection === "reconnecting"
              ? this.state.pending.map((p): Pending =>
                  p.state === "sending" ? { ...p, state: "uncertain" } : p,
                )
              : this.state.pending;
          if (connection !== "connected" && this.egressRef !== null) {
            this.egressRef = null;
            this.update({
              connection,
              pending,
              egressUnread: 0,
              egress: { status: "unavailable" },
            });
          } else {
            this.update({ connection, pending, egressUnread: 0 });
          }
        },
      },
      () => this.state.cursor,
    );
    void this.loadHistory(false, generation);
  }
  stop() {
    ++this.generation;
    clearTimeout(this.historyRetry);
    this.controller?.abort();
    this.transport.stop();
  }
  dismiss() {
    this.update({ error: null, notice: null });
  }
  presence(foreground: boolean) {
    this.transport.presence(foreground);
  }

  send(input: string, parts: readonly Attachment[] = []) {
    const text = input.trim();
    if (text === "" && parts.length === 0) return false;
    if (new TextEncoder().encode(text).length > MaxMessageBytes) {
      this.update({ error: "This message is too long. Keep it under 64 KiB." });
      return false;
    }
    const id = crypto.randomUUID();
    try {
      if (parts.length === 0) this.transport.send(text, id);
      else this.transport.send(text, id, parts);
    } catch (error) {
      this.fail(error);
      return false;
    }
    const afterTurn = this.state.live?.turn ?? this.state.messages.at(-1)?.turn ?? "0";
    this.update({
      pending: [...this.state.pending, { id, text, parts, state: "sending", afterTurn }],
      error: null,
    });
    return true;
  }
  async sendFiles(input: string, files: readonly File[]): Promise<boolean> {
    if (new TextEncoder().encode(input.trim()).length > MaxMessageBytes) {
      this.update({ error: "This message is too long. Keep it under 64 KiB." });
      return false;
    }
    const generation = this.generation;
    try {
      if (!this.media) throw new Error("Attachments are unavailable.");
      const parts = await this.media.upload(files);
      if (generation !== this.generation || this.state.connection !== "connected")
        throw new Error("Chat reconnected. Your draft is still here.");
      return this.send(input, parts);
    } catch (error) {
      this.fail(error);
      return false;
    }
  }

  abort() {
    try {
      this.transport.abort(this.state.active ?? "0");
      this.update({ notice: "Stopping the current response…" });
    } catch (error) {
      this.fail(error);
    }
  }
  private fail(error: unknown) {
    this.update({
      error: error instanceof Error ? error.message : "Chat is unavailable. Try again.",
    });
  }

  egress(request: EgressRequest) {
    if (this.transport.egress === undefined) {
      this.update({ egress: { status: "disabled" } });
      return;
    }
    const ref = crypto.randomUUID();
    this.egressRef = ref;
    this.update({ egress: null });
    try {
      this.transport.egress(request, ref);
    } catch {
      this.egressRef = null;
      this.update({ egress: { status: "unavailable" } });
    }
  }

  closeEgress() {
    this.egressRef = null;
    this.update({ egress: null });
  }

  consume(value: ServerFrame) {
    if (value.type === "egress.result") {
      if (value.id === this.egressRef) {
        this.egressRef = null;
        this.update({ egress: value.payload });
      }
      return;
    }
    if (value.type === "error" && value.payload.ref === this.egressRef) {
      this.egressRef = null;
      this.update({ egress: { status: "unavailable" } });
      return;
    }
    if (value.seq !== "0" && value.type !== "snapshot") {
      if (this.seenEvents.has(value.id)) return;
      this.seenEvents.add(value.id);
      if (this.seenEvents.size > 4096) {
        const oldest = this.seenEvents.values().next();
        if (oldest.done !== true) this.seenEvents.delete(oldest.value);
      }
    }
    this.update(reduceFrame(this.state, value));
    if (value.type === "error" && value.payload.code === "resync_from_head") {
      void this.recover();
    } else if (value.type === "msg.final" && !value.payload.message) {
      if (value.payload.status === "completed") {
        this.awaitingHistory = value.payload.msg.turn;
        this.historyRetries = 0;
      }
      void this.loadHistory(false);
    }
  }

  async loadHistory(older = true, generation = this.generation) {
    if (this.state.loadingHistory) {
      if (!older) this.refreshPending = true;
      return;
    }
    this.update({ loadingHistory: true });
    try {
      const before = older ? this.historyBefore : "0";
      const page = await this.history(before, this.controller?.signal);
      if (generation !== this.generation) return;
      this.applyPage(page, older);
      if (!older && this.awaitingHistory !== "0") {
        clearTimeout(this.historyRetry);
        if (page.turns.some((turn) => turn.seq === this.awaitingHistory)) {
          this.awaitingHistory = "0";
        } else if (this.historyRetries++ < 8) {
          // The terminal stream event can precede the durable transcript write.
          this.historyRetry = setTimeout(() => {
            void this.loadHistory(false, generation);
          }, 1000);
        }
      }
    } catch (error) {
      if (generation === this.generation) this.fail(error);
    } finally {
      if (generation === this.generation) {
        this.update({ loadingHistory: false });
        if (this.refreshPending) {
          this.refreshPending = false;
          void this.loadHistory(false);
        }
      }
    }
  }

  private applyPage(page: Page, older: boolean) {
    const patch = reconcileHistory(this.state.messages, this.state.pending, page);
    if (older || this.historyBefore === "0") {
      this.historyBefore = page.turns.at(-1)?.seq ?? this.historyBefore;
      this.update({ hasMore: page.has_more });
    }
    this.update({
      ...patch,
      live: page.turns.some((turn) => turn.seq === this.state.live?.turn) ? null : this.state.live,
    });
    // Fetching the newest page alone cannot prove earlier replay was consumed.
    // ready advances the resume cursor; history is only used to reset it during resync.
  }

  private async recover() {
    if (this.recovering) return;
    this.recovering = true;
    const generation = this.generation;
    try {
      const page = await this.history("0", this.controller?.signal);
      if (generation !== this.generation) return;
      const retained = this.state.messages.filter((message) => message.ordinal >= 0);
      const patch = reconcileHistory(retained, this.state.pending, page);
      const cursor = page.turns[0]?.seq ?? "0";
      this.update({
        ...patch,
        live: null,
        active: null,
        hasMore: page.has_more,
        cursor,
        notice: "Chat reconnected. Recent history refreshed.",
      });
      this.historyBefore = page.turns.at(-1)?.seq ?? "0";
      this.transport.sync(cursor);
    } catch (error) {
      if (generation === this.generation) this.fail(error);
    } finally {
      this.recovering = false;
    }
  }

  async findMessage(turn: string, ordinal: number): Promise<string | null> {
    const key = `${turn}:${ordinal}`;
    if (this.state.live?.key === key) return key;
    while (!this.state.messages.some((m) => m.key === key) && this.state.hasMore) {
      const previous = this.historyBefore;
      await this.loadHistory();
      if (previous === this.historyBefore) break;
    }
    return this.state.messages.some((m) => m.key === key) ? key : null;
  }
}
