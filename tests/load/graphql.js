import http from 'k6/http';
import { check, sleep } from 'k6';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';

export const options = {
  stages: [
    { duration: '15s', target: 10 },
    { duration: '30s', target: 50 },
    { duration: '60s', target: 50 },
    { duration: '15s', target: 0 },
  ],

  thresholds: {
    http_req_duration: ['p(95)<500', 'p(99)<1000'],
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
  },
};

export default function () {
  const response = http.post(
    `${BASE_URL}/graphql`,
    JSON.stringify({
      query: `
        query LoadRepositories {
          selectedRepositories(first: 20) {
            nodes {
              id
              fullName
              syncState
            }
            hasNextPage
          }
        }
      `,
    }),
    {
      headers: {
        'Content-Type': 'application/json',
      },
    }
  );

  check(response, {
    'HTTP status is 200': r => r.status === 200,
    'GraphQL query succeeds': r => {
      try {
        const body = r.json();
        return !body.errors && !!body.data?.selectedRepositories;
      } catch {
        return false;
      }
    },
  });

  sleep(1);
}
