import { useCallback, useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";

import { useApiClient } from "../api/client";
import { ContractError, unwrap } from "../api/generated/client";
import type { components } from "../api/generated/schema";

type Plan = components["schemas"]["BillingPlan"];
type Offer = components["schemas"]["BillingOffer"];
type Status = components["schemas"]["BillingStatus"];

const pollEvery = 2000;
const pollFor = 60_000;

/**
 * The plans and the current one. Only the server knows the plan: coming back from Stripe
 * proves nothing, so this page asks until the payment is confirmed.
 */
export function BillingPage() {
  const client = useApiClient();
  const [params, setParams] = useSearchParams();
  const returned = params.get("checkout");
  const [plans, setPlans] = useState<Plan[]>([]);
  const [status, setStatus] = useState<Status>();
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  // One key per intention to buy. Repeating a request that got no answer keeps the key, so
  // that it cannot create a second checkout.
  const keys = useRef(new Map<string, string>());

  const refresh = useCallback(async () => {
    const answer = await unwrap(await client.GET("/api/v1/billing/status"));
    setStatus(answer?.data);
    return answer?.data;
  }, [client]);

  useEffect(() => {
    const fail = (err: unknown) => setMessage(text(err));
    client
      .GET("/api/v1/billing/plans")
      .then(unwrap)
      .then((answer) => setPlans(answer?.data.plans ?? []))
      .catch(fail);
    refresh().catch(fail);
  }, [client, refresh]);

  useEffect(() => {
    if (returned === null) {
      return;
    }
    const done = (result: string) => {
      setMessage(result);
      setParams({}, { replace: true });
    };
    if (returned !== "done") {
      done("You have not been charged.");
      return;
    }
    setMessage("Your payment is being confirmed…");
    const started = Date.now();
    const timer = setInterval(() => {
      refresh()
        .then((now) => {
          if (now?.reason === "active") {
            done("Thank you! Your plan is active.");
          } else if (Date.now() - started > pollFor) {
            done("The payment is not confirmed yet. This page shows it as soon as it is; you do not have to pay again.");
          }
        })
        .catch(() => undefined); // the next try may work
    }, pollEvery);
    return () => clearInterval(timer);
  }, [returned, refresh, setParams]);

  async function run(action: () => Promise<void>) {
    setBusy(true);
    setMessage("");
    try {
      await action();
    } catch (err: unknown) {
      setMessage(text(err));
      if (err instanceof ContractError && err.code === "already_subscribed") {
        await refresh().catch(() => undefined);
      }
    } finally {
      setBusy(false);
    }
  }

  async function checkout(offer: string): Promise<void> {
    const key = keys.current.get(offer) ?? crypto.randomUUID();
    keys.current.set(offer, key);
    try {
      const answer = await unwrap(
        await client.POST("/api/v1/billing/checkout", { body: { offer, request_key: key } }),
      );
      if (answer) {
        window.location.assign(answer.data.url);
      }
    } catch (err: unknown) {
      if (err instanceof ContractError && err.status === 409) {
        keys.current.delete(offer); // this one is settled; the next click is a new one
      }
      throw err;
    }
  }

  async function portal(): Promise<void> {
    const answer = await unwrap(await client.POST("/api/v1/billing/portal"));
    if (answer) {
      window.location.assign(answer.data.url);
    }
  }

  const subscribed = status !== undefined && !["none", "canceled", "incomplete_expired"].includes(status.status);

  return (
    <section>
      <h1>Billing</h1>
      <div role="status">{message ? <p>{message}</p> : null}</div>
      {status ? (
        <p>
          Your plan: <strong>{plans.find((plan) => plan.key === status.plan)?.label ?? status.plan}</strong>
          {status.canceling ? " (ends with the paid period)" : null}
          {status.review_needed ? " — your subscription needs a review; please contact support" : null}
          {subscribed && status.reason !== "active" ? " — your subscription needs attention; open “Manage”" : null}
        </p>
      ) : null}
      {status && status.status !== "none" ? (
        <button type="button" disabled={busy} onClick={() => void run(portal)}>
          Manage subscription and invoices
        </button>
      ) : null}
      {plans.map((plan) => (
        <article key={plan.key}>
          <h2>{plan.label}</h2>
          <ul>
            {Object.entries(plan.limits).map(([name, limit]) => (
              <li key={name}>
                {limit} {name}
              </li>
            ))}
            {plan.features.map((feature) => (
              <li key={feature}>{feature}</li>
            ))}
          </ul>
          {plan.offers.map((offer) => (
            <button
              key={offer.key}
              type="button"
              disabled={busy || status === undefined || subscribed}
              onClick={() => void run(() => checkout(offer.key))}
            >
              {price(offer)} per {offer.interval}
            </button>
          ))}
        </article>
      ))}
    </section>
  );
}

function price(offer: Offer): string {
  const format = new Intl.NumberFormat(undefined, { style: "currency", currency: offer.currency });
  return format.format(offer.amount_minor / 10 ** (format.resolvedOptions().maximumFractionDigits ?? 2));
}

function text(err: unknown): string {
  return err instanceof Error ? err.message : "The request failed.";
}
