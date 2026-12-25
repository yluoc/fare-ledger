// Fare quotes over REST at a fixed rate. Each quote does: a rule lookup
// (in-process cache, or Postgres with PRICING_CACHE=off), a surge GET and a
// quote SET in Redis.
import { check } from 'k6';
import { FARED, post, publishRule, arrivalScenario, summaryTrendStats, summary } from './common.js';

export const options = {
  scenarios: { quotes: arrivalScenario(1000) },
  summaryTrendStats,
};

export function setup() {
  const region = `lt-${Date.now()}`;
  publishRule(region);
  return { region };
}

export default function (d) {
  const res = post(`${FARED}/v1/quotes`, {
    region: d.region,
    distance_meters: 1000 + Math.floor(Math.random() * 20000),
    duration_seconds: 120 + Math.floor(Math.random() * 2400),
    rider_id: `r${Math.floor(Math.random() * 100000)}`,
  }, { name: 'quote' });
  check(res, { 'quote 200': (r) => r.status === 200 });
}

export const handleSummary = summary(__ENV.NAME || 'quotes');
