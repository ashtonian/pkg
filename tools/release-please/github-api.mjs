// GitHub's REST API as the release tools use it: JSON requests with the API
// version header, the token when one is given, and a deadline. Any answer
// but a 2xx throws, naming the request and the status, and for a request
// that writes, GitHub's reason; find answers a 404 with undefined instead.

export const GITHUB_API_URL = 'https://api.github.com';

export class HttpError extends Error {
  constructor(method, url, status, reason) {
    super(`${method} ${url}: HTTP ${status}${reason ? `: ${reason}` : ''}`);
    this.status = status;
  }
}

// GitHub's reason for refusing a write: its message, and each error's.
function refusalReason(body) {
  const errors = Array.isArray(body?.errors) ? body.errors.map(error => error?.message ?? error?.code).filter(Boolean) : [];
  const message = typeof body?.message === 'string' ? body.message : '';
  if (errors.length === 0) return message;
  const reason = `${message} (${errors.join('; ')})`;
  return reason;
}

export function githubApi({ apiUrl = GITHUB_API_URL, token, fetchImpl = fetch, timeoutMs = 30_000 } = {}) {
  const base = apiUrl.endsWith('/') ? apiUrl : `${apiUrl}/`;
  // The URL of endpoint, a path below the API's root, with params as its query.
  const url = (endpoint, params = {}) => {
    const href = new URL(endpoint, base);
    for (const [name, value] of Object.entries(params)) href.searchParams.set(name, value);
    return href.href;
  };
  // The JSON answer to method at endpoint, sending body as JSON when given.
  const request = async (method, endpoint, { params, body } = {}) => {
    const href = url(endpoint, params);
    const response = await fetchImpl(href, {
      method,
      headers: {
        Accept: 'application/vnd.github+json',
        'X-GitHub-Api-Version': '2022-11-28',
        'User-Agent': 'release-please-tools',
        ...(token && { Authorization: `Bearer ${token}` }),
        ...(body !== undefined && { 'Content-Type': 'application/json' }),
      },
      ...(body !== undefined && { body: JSON.stringify(body) }),
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (!response.ok) {
      // A refused write says why; a read's status says enough.
      let reason = '';
      if (method === 'GET') await response.body?.cancel();
      else reason = refusalReason(await response.json().catch(() => undefined));
      throw new HttpError(method, href, response.status, reason);
    }
    if (response.status === 204) return undefined;
    return response.json();
  };
  const get = (endpoint, params) => request('GET', endpoint, { params });
  const find = async (endpoint, params) => {
    try {
      return await get(endpoint, params);
    } catch (err) {
      if (err instanceof HttpError && err.status === 404) return undefined;
      throw err;
    }
  };
  const post = (endpoint, body) => request('POST', endpoint, { body });
  const remove = endpoint => request('DELETE', endpoint);
  return { url, get, find, post, remove };
}
