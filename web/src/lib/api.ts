// Tiny fetch wrapper: JSON in/out, CSRF header on mutations, redirect to /login on 401.
let csrf = sessionStorage.getItem('csrf') ?? '';

export function setCsrf(token: string) {
  csrf = token;
  sessionStorage.setItem('csrf', token);
}

export async function api<T = unknown>(path: string, opts: { method?: string; body?: unknown } = {}): Promise<T> {
  const method = opts.method ?? 'GET';
  const headers: Record<string, string> = {};
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
  if (method !== 'GET') headers['X-CSRF-Token'] = csrf;
  const res = await fetch(path, { method, headers, body: opts.body === undefined ? undefined : JSON.stringify(opts.body) });
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && location.pathname !== '/login/') location.href = '/login/';
  if (!res.ok) throw new Error(data.error ?? res.statusText);
  return data as T;
}

// Ensures we are logged in and have a CSRF token (e.g. after a new tab).
export async function ensureSession() {
  const s = await api<{ csrf: string }>('/api/session');
  setCsrf(s.csrf);
}

// apiStream POSTs and reads an SSE-formatted response body, calling onEvent per JSON event.
export async function apiStream(path: string, onEvent: (data: any) => void): Promise<void> {
  const res = await fetch(path, { method: 'POST', headers: { 'X-CSRF-Token': csrf } });
  if (!res.ok || !res.body) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error ?? res.statusText);
  }
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += value;
    let i;
    while ((i = buf.indexOf('\n\n')) >= 0) {
      const chunk = buf.slice(0, i);
      buf = buf.slice(i + 2);
      if (chunk.startsWith('data: ')) onEvent(JSON.parse(chunk.slice(6)));
    }
  }
}
