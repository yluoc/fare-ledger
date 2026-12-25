// Full trips at a fixed rate: quote -> authorize -> capture. Every capture
// writes to the single platform_revenue and promo_expense accounts, and
// the ledger locks them. This scenario measures how much captures wait on
// each other for these busy (hot) accounts.
import { check } from 'k6';
import { Trend, Rate } from 'k6/metrics';
import { FARED, LEDGER, post, mustOK, publishRule, arrivalScenario, summaryTrendStats, summary } from './common.js';

const quoteMs = new Trend('quote_ms', true);
const authorizeMs = new Trend('authorize_ms', true);
const captureMs = new Trend('capture_ms', true);
const tripFailed = new Rate('trip_failed');

export const options = {
  scenarios: { trips: arrivalScenario(100) },
  summaryTrendStats,
  setupTimeout: '5m',
};

const WALLETS = Number(__ENV.WALLETS || 2000);
const DRIVERS = Number(__ENV.DRIVERS || 500);

export function setup() {
  const region = `lt-${Date.now()}`;
  publishRule(region);
  const clearing = mustOK(post(`${LEDGER}/v1/accounts`,
    { kind: 'processor_clearing', currency: 'USD', allow_negative: true }), 'clearing').id;
  const wallets = [];
  for (let i = 0; i < WALLETS; i++) {
    const w = mustOK(post(`${LEDGER}/v1/accounts`, { kind: 'rider_wallet', currency: 'USD' }), 'wallet').id;
    mustOK(post(`${LEDGER}/v1/transfers`, { kind: 'topup', currency: 'USD', legs: [
      { account_id: w, amount: 100000000 }, { account_id: clearing, amount: -100000000 }] },
    {}, { 'Idempotency-Key': `fund-${w}` }), 'fund');
    wallets.push(w);
  }
  const drivers = [];
  for (let i = 0; i < DRIVERS; i++) {
    drivers.push(mustOK(post(`${LEDGER}/v1/accounts`, { kind: 'driver_payable', currency: 'USD' }), 'driver').id);
  }
  return { region, wallets, drivers };
}

export default function (d) {
  const i = Math.floor(Math.random() * d.wallets.length);
  const rider = `rider-${i}`;
  let res = post(`${FARED}/v1/quotes`, {
    region: d.region, distance_meters: 1000 + Math.floor(Math.random() * 20000),
    duration_seconds: 120 + Math.floor(Math.random() * 2400), rider_id: rider,
  }, { name: 'quote' });
  quoteMs.add(res.timings.duration);
  if (res.status !== 200) { tripFailed.add(1); return; }
  const quote = res.json();

  res = post(`${FARED}/v1/charges`, {
    idempotency_key: `${quote.id}-auth`, quote_id: quote.id, rider_id: rider, wallet_account_id: d.wallets[i],
  }, { name: 'authorize' });
  authorizeMs.add(res.timings.duration);
  if (res.status !== 200) { tripFailed.add(1); return; }
  const charge = res.json();

  res = post(`${FARED}/v1/charges/${charge.id}/capture`, {
    driver_account_id: d.drivers[Math.floor(Math.random() * d.drivers.length)],
  }, { name: 'capture' });
  captureMs.add(res.timings.duration);
  const ok = check(res, { 'captured': (r) => r.status === 200 });
  tripFailed.add(!ok);
}

export const handleSummary = summary(__ENV.NAME || 'trips');
