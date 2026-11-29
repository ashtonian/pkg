// A JSON API on a local port, GitHub's Actions API or npm's registry, for the
// tests of the tools that read them: answer(request URL) gives a status and
// a JSON body (a string is sent as is), or 'hang' leaves the request
// unanswered. It records each request's URL and headers, and closes when the
// test ends.
import http from 'node:http';

export async function fakeApi(t, answer) {
  const requests = [];
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    requests.push({ url, headers: req.headers });
    const reply = answer(url);
    if (reply === 'hang') return;
    res.writeHead(reply.status ?? 200, { 'Content-Type': 'application/json' });
    res.end(typeof reply.body === 'string' ? reply.body : JSON.stringify(reply.body));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => {
    server.closeAllConnections();
    server.close();
  });
  return { apiUrl: `http://127.0.0.1:${server.address().port}`, requests };
}
