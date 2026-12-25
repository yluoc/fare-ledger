// Shared helpers for the k6 scenarios. Run through `make loadtest-*`.
import http from 'k6/http';

export const FARED = __ENV.FARED_URL || 'http://localhost:8081';
export const LEDGER = __ENV.LEDGER_URL || 'http://localhost:8080';
export const JSONH = { headers: { 'Content-Type': 'application/json' } };

export function post(url, body, tags, headers) {
  return http.post(url, JSON.stringify(body), {
    tags: tags || {},
    headers: Object.assign({ 'Content-Type': 'application/json' }, headers || {}),
  });
}

export function mustOK(res, what) {
  if (res.status < 200 || res.status >= 300) {
    throw new Error(`${what}: HTTP ${res.status} ${res.body}`);
  }
  return res.json();
}

// The example rule from the design doc, for a region used only by this run.
export function publishRule(region) {
  mustOK(post(`${FARED}/v1/pricing-rules`, { rule: {
    region, currency: 'USD', base_fare: 250, per_km: 120, per_minute: 30, minimum_fare: 700,
    booking_fee: 200, max_surge_bps: 30000, commission_bps: 2500,
  } }), 'publish rule');
}

// Constant arrival rate: requests start on time even if earlier ones have
// not finished. So latency under load is measured correctly (no coordinated
// omission, which a closed loop of VUs would have: there, a slow server
// makes the test send fewer requests and hides the slowness).
export function arrivalScenario(defaultRate) {
  const rate = Number(__ENV.RATE || defaultRate);
  return {
    executor: 'constant-arrival-rate',
    rate, timeUnit: '1s',
    duration: __ENV.DURATION || '60s',
    preAllocatedVUs: Math.max(50, rate),
    maxVUs: Math.max(200, rate * 4),
  };
}

export const summaryTrendStats = ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'];

export function summary(name) {
  return (data) => ({
    [`/out/${name}.json`]: JSON.stringify(data, null, 2),
    stdout: `\n${name}: ${JSON.stringify(Object.fromEntries(
      Object.entries(data.metrics)
        .filter(([k]) => ['http_req_duration', 'http_req_failed', 'iterations', 'dropped_iterations',
                         'authorize_ms', 'capture_ms', 'quote_ms', 'trip_failed', 'grpc_req_duration'].includes(k))
        .map(([k, v]) => [k, v.values]),
    ), null, 1)}\n`,
  });
}
