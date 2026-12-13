import { ArrowLeft, ChevronRight, Clock3, Inbox, RefreshCw } from "lucide-react";
import { useLayoutEffect, useRef } from "react";

import type { EgressEntry, EgressRequest, EgressResult } from "../generated/protocol";

import { RuleProposal } from "./credential-rules";
import { Button } from "./ui/button";

import styles from "./egress-approval.module.css";

const riskLabels: Readonly<Record<string, string>> = {
  sensitive_disclosure: "Sensitive disclosure",
  new_credential_use: "New credential use",
  credential_exposure: "Credential exposure",
  hateful_content: "Hateful content",
  reputational_risk: "Reputational risk",
};

const expiryTime = new Intl.DateTimeFormat(undefined, { timeStyle: "medium" });

function Expiry({ timestamp }: { timestamp: string }) {
  const date = new Date(timestamp);
  return (
    <span className={styles.expiry}>
      <Clock3 size={14} aria-hidden="true" />
      {Number.isNaN(date.getTime()) ? (
        "Expiry unavailable"
      ) : (
        <time dateTime={timestamp}>Expires {expiryTime.format(date)}</time>
      )}
    </span>
  );
}

function RiskLabels({ entry }: { entry: EgressEntry }) {
  return (
    <span className={styles.risks} id={`approval-risks-${entry.id}`}>
      {entry.risks.map((risk) => (
        <span className={styles.risk} key={risk}>
          {riskLabels[risk] ?? risk.replaceAll("_", " ")}
        </span>
      ))}
    </span>
  );
}

function approvalStatus(result: EgressResult): string {
  switch (result.status) {
    case "pending":
      return "No requests are waiting for approval.";
    case "sent":
      return `Request sent. The destination returned HTTP ${result.upstream_status ?? "unknown"}.`;
    case "denied":
      return "Request discarded.";
    case "expired":
      return "The client disconnected, the request expired or was already resolved.";
    case "blocked":
      return "The proxy's network policy blocked this request.";
    case "delivery_unknown":
      return "The destination did not confirm delivery. Check there before trying again.";
    case "rule_error":
      return "Could not save this rule. Refresh to approve the request once while it is still pending.";
    case "disabled":
      return "Egress approval is disabled on this stack.";
    default:
      return "Could not get the approval result. Refresh to see which requests are still pending.";
  }
}

export function EgressApproval({
  result,
  submit,
}: {
  result: EgressResult | null;
  submit: (request: EgressRequest) => void;
}) {
  const details = result?.details;
  const pending = result?.pending;
  const isConfirmation = result?.status === "sent" || result?.status === "denied";
  const returnTo = useRef<{ id: string | undefined } | null>(null);
  const backButton = useRef<HTMLButtonElement>(null);
  const detailTitle = useRef<HTMLHeadingElement>(null);
  const queueTitle = useRef<HTMLHeadingElement>(null);
  const queue = useRef<HTMLUListElement>(null);

  useLayoutEffect(() => {
    if (details !== undefined) {
      detailTitle.current?.focus();
      return;
    }
    if (isConfirmation) {
      backButton.current?.focus();
      return;
    }
    const target = returnTo.current;
    if (result === null || target === null) return;
    const buttons = queue.current?.querySelectorAll<HTMLButtonElement>("[data-approval-id]");
    const previous = Array.from(buttons ?? []).find(
      (button) => button.dataset.approvalId === target.id,
    );
    (previous ?? queueTitle.current)?.focus();
    returnTo.current = null;
  }, [details, isConfirmation, result]);

  return (
    <section className={styles.panel} aria-label="Approvals">
      <div className={styles.content}>
        {(details !== undefined || isConfirmation) && (
          <Button
            ref={backButton}
            className={styles.back}
            size="sm"
            variant="ghost"
            onClick={() => {
              returnTo.current = { id: details?.entry.id };
              submit({ action: "view" });
            }}
          >
            <ArrowLeft size={16} aria-hidden="true" />
            Back to queue
          </Button>
        )}
        {details === undefined ? (
          <>
            {!isConfirmation && (
              <header className={styles.toolbar}>
                <div className={styles.queueTitle}>
                  <h2 tabIndex={-1} ref={queueTitle}>
                    Pending requests
                  </h2>
                  {pending !== undefined && (
                    <span className={styles.count} aria-label={`${pending.length} pending`}>
                      {pending.length}
                    </span>
                  )}
                </div>
                <Button
                  aria-label="Refresh list"
                  size="sm"
                  variant="outline"
                  onClick={() => submit({ action: "view" })}
                >
                  <RefreshCw size={15} aria-hidden="true" />
                  Refresh
                </Button>
              </header>
            )}
            {pending !== undefined && pending.length > 0 ? (
              <ul className={styles.list} ref={queue}>
                {pending.map((entry) => (
                  <li key={entry.id}>
                    <button
                      type="button"
                      className={styles.row}
                      aria-label={`${entry.method} ${entry.destination}`}
                      aria-describedby={`approval-risks-${entry.id} approval-meta-${entry.id}`}
                      data-approval-id={entry.id}
                      onClick={() => submit({ action: "inspect", id: entry.id })}
                    >
                      <span className={styles.request}>
                        <span className={styles.destination}>
                          <span className={styles.method}>{entry.method}</span>
                          <strong>{entry.destination}</strong>
                        </span>
                        <RiskLabels entry={entry} />
                      </span>
                      <span className={styles.meta} id={`approval-meta-${entry.id}`}>
                        <Expiry timestamp={entry.expires_at} />
                        <code>{entry.id}</code>
                      </span>
                      <ChevronRight className={styles.chevron} size={19} aria-hidden="true" />
                    </button>
                  </li>
                ))}
              </ul>
            ) : (
              <output className={styles.status}>
                <Inbox size={24} aria-hidden="true" />
                {result === null ? "Waiting for the proxy…" : approvalStatus(result)}
              </output>
            )}
          </>
        ) : (
          <article className={styles.detail}>
            <header className={styles.detailHeader}>
              <div className={styles.detailTitle}>
                <span className={styles.method}>{details.entry.method}</span>
                <h2 tabIndex={-1} ref={detailTitle}>
                  {details.entry.destination}
                </h2>
              </div>
              <RiskLabels entry={details.entry} />
            </header>
            <dl className={styles.requestMetadata}>
              <div>
                <dt>URL</dt>
                <dd>
                  <code>{details.url}</code>
                </dd>
              </div>
              <div>
                <dt>Request ID</dt>
                <dd>
                  <code>{details.entry.id}</code>
                </dd>
              </div>
              <div>
                <dt>Expiry</dt>
                <dd>
                  <Expiry timestamp={details.entry.expires_at} />
                </dd>
              </div>
            </dl>
            <div className={styles.evidence}>
              <p className={styles.waiting}>
                Approval resumes the original request. If the client disconnects, the request
                expires.
              </p>
              {details.headers.length > 0 && (
                <details className={styles.headers}>
                  <summary>
                    Request headers <span>{details.headers.length}</span>
                  </summary>
                  <pre className={styles.preview}>{details.headers.join("\n")}</pre>
                </details>
              )}
              <h3>
                Request body
                {details.body_bytes !== undefined &&
                  ` · ${details.body_bytes.toLocaleString()} bytes`}
              </h3>
              {details.partial === true && (
                <p className={styles.warning}>
                  Only part of this body was reviewed. Approval sends the entire original request.
                </p>
              )}
              {details.location_metadata === true && (
                <p className={styles.warning}>The original image contains location metadata.</p>
              )}
              {details.body === "" ? (
                <p className={styles.emptyBody}>This request has no body.</p>
              ) : (
                <pre className={styles.preview}>{details.body}</pre>
              )}
              {Object.entries(details.images ?? {}).map(([slot, image]) => (
                <img
                  key={`${details.entry.id}-${slot}`}
                  className={styles.image}
                  alt={`Review preview ${Number(slot) + 1}`}
                  src={`data:image/${image.startsWith("/9j/") ? "jpeg" : "png"};base64,${image}`}
                />
              ))}
            </div>
            {details.rule === undefined ? (
              <footer className={styles.actions}>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => submit({ action: "deny", id: details.entry.id })}
                >
                  Discard request
                </Button>
                <Button
                  size="sm"
                  onClick={() => submit({ action: "approve", id: details.entry.id })}
                >
                  Approve and send once
                </Button>
              </footer>
            ) : (
              <RuleProposal key={details.entry.id} rule={details.rule} live submit={submit} />
            )}
          </article>
        )}
      </div>
    </section>
  );
}
