import { clsx } from "clsx";
import {
  MessageSquare,
  Moon,
  Sun,
  Menu,
  X,
  Download,
  WifiOff,
  CircleAlert,
  ShieldAlert,
  ListChecks,
} from "lucide-react";
import { AnimatePresence } from "motion/react";
import * as motion from "motion/react-m";
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { flushSync } from "react-dom";

import type { ChatStore } from "./application/chat-store";

import { Brand } from "./components/brand";
import { Composer } from "./components/composer";
import { CredentialRules } from "./components/credential-rules";
import { EgressApproval } from "./components/egress-approval";
import { MediaContext } from "./components/media-context";
import { Transcript } from "./components/transcript";
import { Button } from "./components/ui/button";
import { useMotionPreference } from "./components/ui/motion-preference";
import { applyTheme, initialTheme, revealTheme } from "./theme";

import styles from "./app.module.css";

interface InstallEvent extends Event {
  prompt(): unknown;
}

function isInstallEvent(event: Event): event is InstallEvent {
  return "prompt" in event && typeof event.prompt === "function";
}

export function App({
  store,
  preview: offlinePreview,
  onLogout,
  collectShares,
  shareNotice,
}: {
  store: ChatStore;
  preview?: boolean;
  onLogout?: () => Promise<void>;
  /** Reads any file an Android share left for the reader. */
  collectShares?: () => Promise<readonly File[]>;
  /** Why a share did not reach the composer, shown once at start. */
  shareNotice?: string;
}) {
  const preview = offlinePreview ?? false;
  const reduced = useMotionPreference();
  const state = useSyncExternalStore(store.subscribe, store.getSnapshot);
  const [theme, setTheme] = useState(initialTheme);
  const [menu, setMenu] = useState(false);
  const [page, setPage] = useState<"Chat" | "Approvals" | "Rules">("Chat");
  const egressOpen = page !== "Chat";
  const workspaceTitle = useRef<HTMLHeadingElement>(null);
  const [notice, setNotice] = useState(shareNotice ?? null);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const [install, setInstall] = useState<InstallEvent | null>(null);
  const promptInstall = async (event: InstallEvent) => {
    try {
      await event.prompt();
    } catch {
      // Installation is optional; a dismissed or unavailable prompt leaves chat usable.
    } finally {
      setInstall(null);
    }
  };
  useLayoutEffect(() => {
    applyTheme(theme);
  }, [theme]);
  useEffect(() => {
    store.start();
    const presence = () => store.presence(!document.hidden);
    const onInstall = (event: Event) => {
      if (!isInstallEvent(event)) return;
      event.preventDefault();
      setInstall(event);
    };
    document.addEventListener("visibilitychange", presence);
    window.addEventListener("beforeinstallprompt", onInstall);
    return () => {
      store.stop();
      document.removeEventListener("visibilitychange", presence);
      window.removeEventListener("beforeinstallprompt", onInstall);
    };
  }, [store]);
  useLayoutEffect(() => {
    if (page !== "Chat") workspaceTitle.current?.focus();
  }, [page]);
  const connected = state.connection === "connected";
  const unreadApprovals = state.egressUnread ?? 0;
  const unauthorized = state.connection === "unauthorized";
  return (
    <div className={styles.appShell}>
      <a className={styles.skipLink} href={egressOpen ? "#workspace-title" : "#message-input"}>
        {egressOpen ? `Skip to ${page.toLowerCase()}` : "Skip to message input"}
      </a>
      <AnimatePresence initial={false}>
        {menu && (
          <motion.button
            initial={reduced ? false : { opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0 }}
            transition={{ duration: reduced ? 0 : 0.24 }}
            className={styles.sidebarBackdrop}
            aria-label="Close navigation"
            onClick={() => setMenu(false)}
          />
        )}
      </AnimatePresence>
      <aside
        className={clsx(styles.sidebar, menu && styles.sidebarOpen)}
        aria-label="Workspace navigation"
      >
        <a className={styles.brand} href="/">
          <Brand lockup />
        </a>
        <Button
          className={styles.mobileClose}
          variant="ghost"
          size="icon"
          aria-label="Close navigation"
          onClick={() => setMenu(false)}
        >
          <X />
        </Button>
        <div className={styles.sidebarSection}>
          <span className={styles.sidebarLabel}>WORKSPACE</span>
          <a
            className={clsx(styles.navItem, !egressOpen && styles.navActive)}
            href="#message-input"
            aria-current={egressOpen ? undefined : "page"}
            onClick={() => {
              if (egressOpen) {
                setPage("Chat");
                store.closeEgress();
              }
              setMenu(false);
            }}
          >
            <MessageSquare size={17} />
            <span>Chat</span>
            {!egressOpen && <span className={styles.navDot} />}
          </a>
          {!preview && (
            <button
              type="button"
              className={clsx(styles.navItem, page === "Approvals" && styles.navActive)}
              aria-current={page === "Approvals" ? "page" : undefined}
              aria-label={unreadApprovals > 0 ? `Approvals, ${unreadApprovals} unread` : undefined}
              disabled={!connected}
              onClick={() => {
                setPage("Approvals");
                setMenu(false);
                store.egress({ action: "view" });
              }}
            >
              <ShieldAlert size={17} />
              <span>Approvals</span>
              {unreadApprovals > 0 ? (
                <span className={styles.unreadBadge} aria-hidden="true">
                  {unreadApprovals}
                </span>
              ) : (
                page === "Approvals" && <span className={styles.navDot} />
              )}
            </button>
          )}
          {!preview && (
            <button
              type="button"
              className={clsx(styles.navItem, page === "Rules" && styles.navActive)}
              aria-current={page === "Rules" ? "page" : undefined}
              disabled={!connected}
              onClick={() => {
                setPage("Rules");
                setMenu(false);
                store.egress({ action: "rules" });
              }}
            >
              <ListChecks size={17} />
              <span>Rules</span>
              {page === "Rules" && <span className={styles.navDot} />}
            </button>
          )}
        </div>
        <div className={styles.sidebarFooter}>
          <span className={styles.connectionStatus}>
            <i className={clsx(styles.statusDot, !connected && styles.disconnected)} />
            {preview
              ? "Offline preview"
              : unauthorized
                ? "Sign-in required"
                : connected
                  ? "Connected"
                  : "Reconnecting"}
          </span>
          <Button
            variant="ghost"
            size="icon"
            aria-label={theme === "mocha" ? "Switch to Latte theme" : "Switch to Mocha theme"}
            onClick={(event) => {
              revealTheme(event.currentTarget, reduced, () => {
                flushSync(() => setTheme((current) => (current === "mocha" ? "latte" : "mocha")));
              });
            }}
          >
            <motion.span
              key={theme}
              aria-hidden="true"
              initial={reduced ? false : { opacity: 0, rotate: -90 }}
              animate={{ opacity: 1, rotate: 0 }}
              transition={{ duration: reduced ? 0 : 0.24 }}
            >
              {theme === "mocha" ? <Sun /> : <Moon />}
            </motion.span>
          </Button>
        </div>
      </aside>
      <main className={styles.mainPanel}>
        <header className={styles.topbar}>
          <div className={styles.topbarTitle}>
            <Button
              className={styles.mobileMenu}
              variant="ghost"
              size="icon"
              aria-label="Open navigation"
              onClick={() => setMenu(true)}
            >
              <Menu />
            </Button>
            <span className={styles.topbarIcon}>
              {page === "Rules" ? (
                <ListChecks size={17} />
              ) : egressOpen ? (
                <ShieldAlert size={17} />
              ) : (
                <MessageSquare size={17} />
              )}
            </span>
            <h1 id="workspace-title" tabIndex={-1} ref={workspaceTitle}>
              {page}
            </h1>
          </div>
          <div className={styles.topbarRight}>
            {logoutError !== null && <span role="alert">{logoutError}</span>}
            {onLogout && (
              <Button
                variant="ghost"
                size="sm"
                onClick={() => {
                  void onLogout().catch(() => setLogoutError("Sign-out failed. Try again."));
                }}
              >
                Sign out
              </Button>
            )}
            {preview && <span className={styles.previewBadge}>Preview</span>}
            {install && (
              <Button
                variant="ghost"
                size="sm"
                onClick={() => {
                  void promptInstall(install);
                }}
              >
                <Download />
                Install
              </Button>
            )}
          </div>
        </header>
        {!connected && (
          <output className={styles.connectionBanner}>
            <WifiOff size={15} />
            {unauthorized ? (
              <a href="/">Session expired or revoked. Sign in again.</a>
            ) : state.connection === "offline" ? (
              "Disconnected. Refresh to reconnect."
            ) : (
              "Reconnecting to q15"
            )}
          </output>
        )}
        {page === "Rules" && !unauthorized && (
          <CredentialRules
            result={state.egress ?? null}
            submit={(request) => store.egress(request)}
          />
        )}
        {page === "Approvals" && !unauthorized && (
          <EgressApproval
            result={state.egress ?? null}
            submit={(request) => store.egress(request)}
          />
        )}
        <div className={styles.chatWorkspace} hidden={egressOpen}>
          {(state.notice !== null || state.error !== null || notice !== null) && (
            <div
              className={clsx(styles.noticeBanner, state.error !== null && styles.errorBanner)}
              role={state.error === null ? "status" : "alert"}
            >
              <CircleAlert size={15} />
              <span>{state.error ?? notice ?? state.notice}</span>
              <Button
                variant="ghost"
                size="sm"
                aria-label="Dismiss notice"
                onClick={() => {
                  setNotice(null);
                  store.dismiss();
                }}
              >
                <X />
              </Button>
            </div>
          )}
          <MediaContext value={store.media}>
            <Transcript state={state} store={store} />
          </MediaContext>
          <Composer
            state={state}
            store={store}
            {...(collectShares === undefined ? {} : { collectShares })}
          />
        </div>
      </main>
    </div>
  );
}
