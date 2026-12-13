import { RefreshCw } from "lucide-react";
import { useState } from "react";

import type {
  EgressRequest,
  EgressResult,
  TokenEndpoint,
  TokenFlow,
  TokenRule,
} from "../generated/protocol";

import { Button } from "./ui/button";

import styles from "./egress-approval.module.css";

type Submit = (request: EgressRequest) => void;

function Endpoint({ label, endpoint }: { label: string; endpoint: TokenEndpoint }) {
  return (
    <div className={styles.endpoint}>
      <dt>{label}</dt>
      <dd>
        <strong>
          {endpoint.method} https://{endpoint.host}
        </strong>
        <code>{endpoint.path}</code>
        <span>
          {endpoint.part !== undefined && (
            <>
              Part <code>{endpoint.part}</code> ·{" "}
            </>
          )}
          {endpoint.field === undefined ? (
            "Authorization bearer"
          ) : (
            <>
              JSON field <code>{endpoint.field}</code>
            </>
          )}
        </span>
      </dd>
    </div>
  );
}

function Flow({ flow }: { flow: TokenFlow }) {
  return (
    <>
      {flow.source.host !== flow.destination.host && (
        <p className={styles.warning}>
          Different host. Only allow this if you trust both hosts with this credential.
        </p>
      )}
      <dl className={styles.flow}>
        <Endpoint label="From" endpoint={flow.source} />
        <Endpoint label="To" endpoint={flow.destination} />
      </dl>
      {flow.with_credential && (
        <p className={styles.waiting}>The destination also receives the configured credential.</p>
      )}
    </>
  );
}

export function RuleProposal({
  rule,
  live = false,
  submit,
}: {
  rule: TokenRule;
  live?: boolean;
  submit: Submit;
}) {
  const [pattern, setPattern] = useState(false);
  const scope = pattern && rule.pattern !== undefined ? rule.pattern : rule.flow;
  const saveAction = live
    ? pattern
      ? "remember_pattern"
      : "remember"
    : pattern
      ? "save_pattern"
      : "save_rule";
  return (
    <div className={styles.proposal}>
      <h3>{live ? "Allow this temporary credential?" : "Missed approval"}</h3>
      <Flow flow={scope} />
      {rule.pattern !== undefined && (
        <label className={styles.pattern}>
          <input
            type="checkbox"
            checked={pattern}
            onChange={(event) => setPattern(event.target.checked)}
          />
          <span>
            Also match other final IDs of the same format
            <code>
              {rule.pattern.source.path !== rule.flow.source.path && (
                <>From {rule.pattern.source.path}</>
              )}
            </code>
            <code>
              {rule.pattern.destination.path !== rule.flow.destination.path && (
                <>To {rule.pattern.destination.path}</>
              )}
            </code>
          </span>
        </label>
      )}
      <p className={styles.waiting}>
        A saved rule allows this credential use until revoked. Other request checks still apply.
      </p>
      {rule.expires_at !== undefined && (
        <small>Suggestion expires {new Date(rule.expires_at).toLocaleString()}</small>
      )}
      <footer className={styles.actions}>
        <Button
          size="sm"
          variant="ghost"
          onClick={() => submit({ action: live ? "deny" : "dismiss_rule", id: rule.id })}
        >
          {live ? "Deny" : "Dismiss"}
        </Button>
        {live && (
          <Button
            size="sm"
            variant="outline"
            onClick={() => submit({ action: "approve", id: rule.id })}
          >
            Allow once
          </Button>
        )}
        <Button size="sm" onClick={() => submit({ action: saveAction, id: rule.id })}>
          {live ? "Allow and remember" : "Save for future requests"}
        </Button>
      </footer>
    </div>
  );
}

export function CredentialRules({
  result,
  submit,
}: {
  result: EgressResult | null;
  submit: Submit;
}) {
  const saved = result?.rules ?? [];
  const missed = result?.suggestions ?? [];
  return (
    <section className={styles.panel} aria-label="Rules">
      <div className={styles.content}>
        <header className={styles.toolbar}>
          <div className={styles.queueTitle}>
            <h2>Credential rules</h2>
            <span className={styles.count}>{saved.length}</span>
          </div>
          <Button size="sm" variant="outline" onClick={() => submit({ action: "rules" })}>
            <RefreshCw size={15} aria-hidden="true" />
            Refresh
          </Button>
        </header>
        {result === null ? (
          <output className={styles.status}>Waiting for the proxy…</output>
        ) : (
          result.status !== "rules" && (
            <output className={styles.status}>
              {result.status === "disabled"
                ? "Credential rules are disabled on this stack."
                : result.status === "expired"
                  ? "This rule or suggestion is no longer available."
                  : "Could not load or update rules. Refresh to check the saved rules."}
            </output>
          )
        )}
        {missed.length > 0 && (
          <div className={styles.list}>
            <p className={styles.waiting}>
              These requests expired. Saving a suggestion applies to future requests only.
            </p>
            {missed.map((rule) => (
              <article key={rule.id} className={styles.detail}>
                <RuleProposal rule={rule} submit={submit} />
              </article>
            ))}
          </div>
        )}
        {result?.status === "rules" && saved.length === 0 && (
          <output className={styles.status}>
            No saved rules. Choose “Allow and remember” in Approvals to save a credential rule.
          </output>
        )}
        <div className={styles.list}>
          {saved.map((rule) => (
            <article className={styles.detail} key={rule.id}>
              <Flow flow={rule.flow} />
              <footer className={styles.actions}>
                <small>Saved {new Date(rule.created_at).toLocaleString()}</small>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => submit({ action: "revoke_rule", id: rule.id })}
                >
                  Revoke
                </Button>
              </footer>
            </article>
          ))}
        </div>
      </div>
    </section>
  );
}
