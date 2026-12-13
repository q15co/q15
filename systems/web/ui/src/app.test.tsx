import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { renderToString } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { History, Transport, TransportEvents } from "./application/ports";
import type { EgressRequest } from "./generated/protocol";

import { App } from "./app";
import { ChatStore } from "./application/chat-store";
import { EgressApproval } from "./components/egress-approval";
import { MotionProvider } from "./components/ui/motion";
import { useMotionPreference } from "./components/ui/motion-preference";
import { parseFrame, parsePage } from "./domain/protocol";
import history from "./fixtures/server/history.json";
import { frame } from "./infrastructure/envelope";
import { required } from "./testing/required";

let reduced = true;
const listeners = new Set<() => void>();
beforeEach(() => {
  reduced = true;
  listeners.clear();
  localStorage.clear();
  window.history.replaceState(null, "", "/");
  vi.stubGlobal("matchMedia", (media: string) => ({
    media,
    get matches() {
      return media.includes("prefers-color-scheme") ? false : reduced;
    },
    addEventListener: (_event: string, listener: () => void) => listeners.add(listener),
    removeEventListener: (_event: string, listener: () => void) => listeners.delete(listener),
  }));
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function setup(
  historyFn: History = () => Promise.resolve({ turns: [], head_seq: "0", has_more: false }),
) {
  const events: TransportEvents[] = [];
  const transport: Transport = {
    start: vi.fn<Transport["start"]>((handlers) => {
      events.push(handlers);
      handlers.connection("connected");
    }),
    stop: vi.fn<Transport["stop"]>(),
    send: vi.fn<Transport["send"]>(),
    abort: vi.fn<Transport["abort"]>(),
    sync: vi.fn<Transport["sync"]>(),
    presence: vi.fn<Transport["presence"]>(),
  };
  const store = new ChatStore(transport, historyFn);
  return {
    store,
    transport,
    events,
    emit: (type: string, payload: unknown) => {
      act(() => store.consume(parseFrame(JSON.stringify(frame(type, payload)))));
    },
  };
}

const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

function MotionReadout() {
  return <span>{useMotionPreference() ? "Motion reduced" : "Motion enabled"}</span>;
}

describe("app lifecycle and interaction", () => {
  it("inspects and resolves a held request outside chat", async () => {
    const { store, transport, events } = setup();
    const egress = vi.fn<(request: EgressRequest, ref: string) => void>();
    transport.egress = egress;
    render(
      <MotionProvider>
        <App store={store} />
      </MotionProvider>,
    );
    await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
    const emit = (payload: unknown, ref = required(egress.mock.lastCall)[1]) => {
      act(() => store.consume(parseFrame(JSON.stringify(frame("egress.result", payload, ref)))));
    };
    const entry = {
      id: "hold-id",
      method: "POST",
      destination: "tickets.example:443",
      risks: ["sensitive_disclosure"],
      expires_at: "2026-03-14T11:00:00Z",
    };
    const remaining = { ...entry, id: "other-hold", destination: "tickets-2.example:443" };
    const draft = screen.getByRole("textbox", { name: "Message q15" });
    fireEvent.change(draft, { target: { value: "A chat draft" } });
    const navigation = screen.getByRole("complementary", { name: "Workspace navigation" });
    act(() => store.consume(parseFrame(JSON.stringify(frame("egress.unread", { count: 2 })))));
    fireEvent.click(within(navigation).getByRole("button", { name: "Approvals, 2 unread" }));
    expect(egress).toHaveBeenLastCalledWith({ action: "view" }, expect.any(String));
    act(() => store.consume(parseFrame(JSON.stringify(frame("egress.unread", { count: 0 })))));
    expect(within(navigation).getByRole("button", { name: /^Approvals$/u })).toBeDefined();
    expect(screen.getByRole("heading", { name: "Approvals", level: 1 })).toBe(
      document.activeElement,
    );
    expect(screen.queryByRole("textbox", { name: "Message q15" })).toBeNull();
    expect(screen.getByText("Waiting for the proxy…")).toBeDefined();
    emit({ status: "expired" }, "unrelated");
    expect(screen.getByText("Waiting for the proxy…")).toBeDefined();
    emit({ status: "pending", pending: [entry] });
    click("POST tickets.example:443");
    expect(egress).toHaveBeenLastCalledWith(
      { action: "inspect", id: "hold-id" },
      expect.any(String),
    );
    const details = {
      entry,
      url: "https://tickets.example/issue",
      headers: ["Accept: */*"],
      body: "Synthetic private note",
      body_bytes: 42000,
      partial: true,
      location_metadata: true,
      images: ["iVBORw0KGgo=", "/9j/AA=="],
    };
    emit({ status: "details", details });
    expect(screen.getByText(/Synthetic private note/u)).toBeDefined();
    expect(screen.getByText(/Only part of this body/u)).toBeDefined();
    expect(screen.getByText(/Approval resumes the original request/u)).toBeDefined();
    expect(screen.getByText(/location metadata/u)).toBeDefined();
    expect(screen.getByAltText("Review preview 1").getAttribute("src")).toBe(
      "data:image/png;base64,iVBORw0KGgo=",
    );
    expect(screen.getByAltText("Review preview 2").getAttribute("src")).toBe(
      "data:image/jpeg;base64,/9j/AA==",
    );
    expect(screen.getByRole("heading", { name: "tickets.example:443" })).toBe(
      document.activeElement,
    );
    expect(screen.getByText("Sensitive disclosure")).toBeDefined();
    expect(screen.getByText("Request headers")).toBeDefined();
    click("Back to queue");
    expect(egress).toHaveBeenLastCalledWith({ action: "view" }, expect.any(String));
    expect(
      egress.mock.calls.some(
        ([request]) => request.action === "approve" || request.action === "deny",
      ),
    ).toBe(false);
    emit({ status: "pending", pending: [entry] });
    expect(screen.getByRole("button", { name: "POST tickets.example:443" })).toBe(
      document.activeElement,
    );
    click("POST tickets.example:443");
    emit({ status: "details", details });
    click("Approve and send once");
    expect(egress).toHaveBeenLastCalledWith(
      { action: "approve", id: "hold-id" },
      expect.any(String),
    );
    emit({ status: "sent", upstream_status: 201 });
    expect(screen.getByText(/destination returned HTTP 201/u)).toBeDefined();
    expect(screen.getByRole("button", { name: "Back to queue" })).toBe(document.activeElement);
    click("Back to queue");
    expect(egress).toHaveBeenLastCalledWith({ action: "view" }, expect.any(String));
    emit({ status: "pending", pending: [remaining] });
    expect(screen.getByRole("heading", { name: "Pending requests" })).toBe(document.activeElement);
    expect(screen.queryByRole("button", { name: "POST tickets.example:443" })).toBeNull();
    click("POST tickets-2.example:443");
    emit({ status: "details", details: { ...details, entry: remaining } });
    click("Discard request");
    expect(egress).toHaveBeenLastCalledWith(
      { action: "deny", id: "other-hold" },
      expect.any(String),
    );
    emit({ status: "denied" });
    expect(screen.getByText("Request discarded.")).toBeDefined();
    expect(screen.getByRole("button", { name: "Back to queue" })).toBe(document.activeElement);
    click("Back to queue");
    expect(egress).toHaveBeenLastCalledWith({ action: "view" }, expect.any(String));
    emit({ status: "pending", pending: [] });
    expect(screen.getByText("No requests are waiting for approval.")).toBeDefined();
    click("Refresh list");
    act(() => required(events[0]).connection("reconnecting"));
    expect(screen.getByText(/Could not get the approval result/u)).toBeDefined();
    fireEvent.click(within(navigation).getByRole("link", { name: "Chat" }));
    expect(screen.queryByRole("region", { name: "Approvals" })).toBeNull();
    expect(screen.getByRole("textbox", { name: "Message q15" })).toHaveProperty(
      "value",
      "A chat draft",
    );
    expect(transport.send).not.toHaveBeenCalled();
  });

  it.each([
    ["pending", "No requests are waiting"],
    ["expired", "expired or was already resolved"],
    ["blocked", "network policy blocked"],
    ["delivery_unknown", "did not confirm delivery"],
    ["sent", "returned HTTP unknown"],
  ])("announces the held request status %s", async (status, message) => {
    const { store, transport } = setup();
    const egress = vi.fn<(request: EgressRequest, ref: string) => void>();
    transport.egress = egress;
    render(
      <MotionProvider>
        <App store={store} />
      </MotionProvider>,
    );
    await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: "Approvals" }));
    const ref = required(egress.mock.lastCall)[1];
    act(() => store.consume(parseFrame(JSON.stringify(frame("egress.result", { status }, ref)))));
    expect(screen.getByText(new RegExp(message, "u"))).toBeDefined();
  });

  it("shows when egress approval is disabled and surfaces channel errors", async () => {
    const { store, transport } = setup();
    render(
      <MotionProvider>
        <App store={store} />
      </MotionProvider>,
    );
    await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
    click("Approvals");
    expect(screen.getByText(/approval is disabled/u)).toBeDefined();
    const egress = vi.fn<(request: EgressRequest, ref: string) => void>();
    transport.egress = egress;
    egress.mockImplementationOnce(() => {
      throw new Error("disconnected");
    });
    click("Refresh list");
    expect(screen.getByText(/Could not get the approval result/u)).toBeDefined();
    click("Refresh list");
    const ref = required(egress.mock.lastCall)[1];
    act(() =>
      store.consume(parseFrame(JSON.stringify(frame("error", { code: "seal_failed", ref })))),
    );
    expect(screen.getByText(/Could not get the approval result/u)).toBeDefined();
    click("Refresh list");
    const next = required(egress.mock.lastCall)[1];
    act(() =>
      store.consume(
        parseFrame(
          JSON.stringify(frame("egress.result", { status: "pending", pending: [] }, next)),
        ),
      ),
    );
    expect(screen.getByText(/No requests are waiting/u)).toBeDefined();
  });

  it("keeps controls usable while request results update in place", () => {
    const submit = vi.fn<(request: EgressRequest) => void>();
    const pending = { status: "pending" };
    const details = {
      status: "details",
      details: {
        entry: {
          id: "head-review",
          method: "HEAD",
          destination: "tickets.example:443",
          risks: ["future_risk"],
          expires_at: "invalid date",
        },
        url: "https://tickets.example/issue",
        headers: [],
        body: "",
      },
    };
    const panel = (status: typeof pending | typeof details | null) => (
      <MotionProvider>
        <EgressApproval result={status} submit={submit} />
      </MotionProvider>
    );
    const { rerender } = render(panel(null));
    rerender(panel(pending));
    rerender(panel(pending));
    click("Refresh list");
    expect(submit).toHaveBeenLastCalledWith({ action: "view" });
    rerender(panel(details));
    expect(screen.getByText("This request has no body.")).toBeDefined();
    expect(screen.getByText("future risk")).toBeDefined();
    expect(screen.getByText("Expiry unavailable")).toBeDefined();
    click("Back to queue");
    rerender(panel(pending));
    expect(screen.getByRole("heading", { name: "Pending requests" })).toBe(document.activeElement);
  });

  it("shows expired sessions and a sign-in link, and reports a failed logout", async () => {
    const { store, events } = setup();
    const onLogout = vi.fn<() => Promise<void>>().mockRejectedValue(new Error("offline"));
    render(
      <MotionProvider>
        <App store={store} onLogout={onLogout} />
      </MotionProvider>,
    );
    await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
    act(() => required(events[0]).connection("unauthorized"));
    expect(screen.getByText("Sign-in required")).toBeDefined();
    expect(
      screen
        .getByRole("link", { name: "Session expired or revoked. Sign in again." })
        .getAttribute("href"),
    ).toBe("/");
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("alert")).toHaveProperty(
      "textContent",
      "Sign-out failed. Try again.",
    );
    expect(onLogout).toHaveBeenCalledOnce();
  });
  it("sends welcome suggestions, toggles navigation/theme, reports presence and cleans up subscriptions", async () => {
    const { store, transport } = setup();
    const { unmount } = render(
      <MotionProvider>
        <App store={store} />
      </MotionProvider>,
    );
    await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
    expect(screen.getByText("Connected")).toBeDefined();
    fireEvent.click(screen.getByRole("button", { name: "Help me think through an idea" }));
    expect(transport.send).toHaveBeenCalledWith(
      "Help me think through an idea",
      expect.any(String),
    );
    expect(screen.queryByRole("heading", { name: "Start a conversation" })).toBeNull();
    fireEvent.click(screen.getByLabelText("Open navigation"));
    fireEvent.click(required(screen.getAllByLabelText("Close navigation")[0]));
    fireEvent.click(screen.getByLabelText("Open navigation"));
    fireEvent.click(screen.getByRole("link", { name: "Chat" }));
    fireEvent.click(screen.getByLabelText("Open navigation"));
    fireEvent.click(required(screen.getAllByLabelText("Close navigation").at(-1)));
    fireEvent.click(screen.getByLabelText("Switch to Latte theme"));
    expect(document.documentElement.dataset.theme).toBe("latte");
    expect(localStorage.getItem("q15-theme")).toBe("latte");
    vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    fireEvent(document, new Event("visibilitychange"));
    expect(transport.presence).toHaveBeenLastCalledWith(false);
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    fireEvent(document, new Event("visibilitychange"));
    expect(transport.presence).toHaveBeenLastCalledWith(true);
    unmount();
    expect(transport.stop).toHaveBeenCalledOnce();
    expect(listeners.size).toBe(0);
    fireEvent(document, new Event("visibilitychange"));
    expect(transport.presence).toHaveBeenCalledTimes(2);
  });

  it("renders persisted history, disconnection and dismissible notices/errors", async () => {
    const { store, events, emit } = setup(() => Promise.resolve(parsePage(history)));
    render(
      <MotionProvider>
        <App store={store} preview />
      </MotionProvider>,
    );
    await screen.findByText("answer");
    expect(screen.getByText("Offline preview")).toBeDefined();
    act(() => required(events[0]).connection("offline"));
    expect(screen.getByText("Disconnected. Refresh to reconnect.")).toBeDefined();
    act(() => required(events[0]).connection("reconnecting"));
    expect(screen.getByText("Reconnecting to q15")).toBeDefined();
    emit("notice", { code: "status", text: "Agent is preparing" });
    expect(screen.getByText("Agent is preparing").closest('[role="status"]')).not.toBeNull();
    emit("error", { code: "bridge_unavailable", ref: "" });
    expect(screen.getByRole("alert").textContent).toContain("agent is unavailable");
    fireEvent.click(screen.getByLabelText("Dismiss notice"));
    expect(screen.queryByRole("alert")).toBeNull();
    act(() => required(events[0]).error("The connection failed"));
    expect(screen.getByRole("alert").textContent).toContain("connection failed");
  });

  it.each(["fulfilled", "rejected", "throws"])(
    "handles a %s install prompt without interrupting chat",
    async (outcome) => {
      const { store } = setup();
      render(
        <MotionProvider>
          <App store={store} />
        </MotionProvider>,
      );
      await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
      fireEvent(window, new Event("beforeinstallprompt"));
      fireEvent(window, Object.assign(new Event("beforeinstallprompt"), { prompt: 42 }));
      expect(screen.queryByRole("button", { name: "Install" })).toBeNull();
      const prompt = vi.fn<() => Promise<void>>(() => {
        if (outcome === "throws") throw new Error("Installation unavailable");
        return outcome === "rejected"
          ? Promise.reject(new Error("Installation dismissed"))
          : Promise.resolve();
      });
      const install = Object.assign(new Event("beforeinstallprompt", { cancelable: true }), {
        prompt,
      });
      fireEvent(window, install);
      expect(install.defaultPrevented).toBe(true);
      fireEvent.click(screen.getByRole("button", { name: "Install" }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Install" })).toBeNull());
      expect(prompt).toHaveBeenCalledOnce();
      expect(screen.getByLabelText("Message q15")).toBeDefined();
    },
  );

  it("follows changes to reduced motion and supports the server snapshot", async () => {
    const { store } = setup();
    const { unmount } = render(
      <MotionProvider>
        <App store={store} />
      </MotionProvider>,
    );
    await waitFor(() => expect(store.getSnapshot().loadingHistory).toBe(false));
    act(() => {
      reduced = false;
      for (const listener of listeners) listener();
    });
    fireEvent.click(screen.getByLabelText("Switch to Latte theme"));
    fireEvent.click(screen.getByLabelText("Switch to Mocha theme"));
    expect(document.documentElement.dataset.theme).toBe("mocha");
    unmount();
    const html = renderToString(
      <MotionProvider>
        <MotionReadout />
      </MotionProvider>,
    );
    expect(html).toContain("Motion reduced");
  });
});
