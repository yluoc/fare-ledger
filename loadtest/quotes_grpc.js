// The same quotes over gRPC (server reflection, no .proto needed).
import grpc from 'k6/net/grpc';
import { check } from 'k6';
import { publishRule, arrivalScenario, summaryTrendStats, summary } from './common.js';

export const options = {
  scenarios: { quotes: arrivalScenario(1000) },
  summaryTrendStats,
};

const client = new grpc.Client();

export function setup() {
  const region = `lt-${Date.now()}`;
  publishRule(region);
  return { region };
}

export default function (d) {
  if (__ITER === 0) {
    client.connect(__ENV.FARED_GRPC || 'localhost:9090', { plaintext: true, reflect: true });
  }
  const res = client.invoke('fare.v1.FareService/QuoteFare', {
    region: d.region,
    distance_meters: 1000 + Math.floor(Math.random() * 20000),
    duration_seconds: 120 + Math.floor(Math.random() * 2400),
    rider_id: `r${Math.floor(Math.random() * 100000)}`,
  });
  check(res, { 'quote OK': (r) => r && r.status === grpc.StatusOK });
}

export const handleSummary = summary(__ENV.NAME || 'quotes_grpc');
