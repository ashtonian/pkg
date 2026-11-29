// GitHub's REST API as the release tools read it: JSON GETs with the API
// version header, the token when one is given, and a deadline. Any answer
// but a 2xx throws, naming the URL and the status; find answers a 404 with
// undefined instead.

export const GITHUB_API_URL = 'https://api.github.com';

export class HttpError extends Error {
  constructor(url, status) {
    super(`GET ${url}: HTTP ${status}`);
    this.status = status;
  }
}

export function githubApi({ apiUrl = GITHUB_API_URL, token, fetchImpl = fetch, timeoutMs = 30_000 } = {}) {
  const base = apiUrl.endsWith('/') ? apiUrl : `${apiUrl}/`;
  // The URL of endpoint, a path below the API's root, with params as its query.
  const url = (endpoint, params = {}) => {
    const href = new URL(endpoint, base);
    for (const [name, value] of Object.entries(params)) href.searchParams.set(name, value);
    return href.href;
  };
  // The JSON at that URL.
  const get = async (endpoint, params) => {
    const href = url(endpoint, params);
    const response = await fetchImpl(href, {
      headers: {
        Accept: 'application/vnd.github+json',
        'X-GitHub-Api-Version': '2022-11-28',
        'User-Agent': 'release-please-tools',
        ...(token && { Authorization: `Bearer ${token}` }),
      },
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (!response.ok) {
      await response.body?.cancel();
      throw new HttpError(href, response.status);
    }
    return response.json();
  };
  const find = async (endpoint, params) => {
    try {
      return await get(endpoint, params);
    } catch (err) {
      if (err instanceof HttpError && err.status === 404) return undefined;
      throw err;
    }
  };
  return { url, get, find };
}
