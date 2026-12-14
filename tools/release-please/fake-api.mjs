// A JSON API on a local port, GitHub's REST API or npm's registry, for the
// tests of the tools that read them: answer(request URL, {method, body})
// gives a status and a JSON body (a string is sent as is), or 'hang' leaves
// the request unanswered; body is the request's JSON body, if it sent one.
// It records each request's URL, method, headers and body, and closes when
// the test ends.
import http from 'node:http';

export async function fakeApi(t, answer) {
  const requests = [];
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost');
    let text = '';
    for await (const chunk of req) text += chunk;
    let body;
    try {
      body = text === '' ? undefined : JSON.parse(text);
    } catch {
      res.writeHead(400, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ message: 'Problems parsing JSON' }));
      return;
    }
    requests.push({ url, method: req.method, headers: req.headers, body });
    const reply = answer(url, { method: req.method, body });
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
