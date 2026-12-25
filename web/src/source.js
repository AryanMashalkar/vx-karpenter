// Talking to a running vx-console: the stream of states, and the actions. The token is this run's, taken from the
// address vx-console printed, and is sent in a header only.

export function takeToken() {
  const found = /[#&]token=([0-9a-zA-Z_-]+)/.exec(location.hash);
  if (found) {
    sessionStorage.setItem('vx-token', found[1]);
    history.replaceState(null, '', location.pathname + location.search);
  }
  return sessionStorage.getItem('vx-token') ?? '';
}

// splitEvents takes the whole events off the front of an event stream and gives back what is left over.
export function splitEvents(buffer, onEvent) {
  const blocks = buffer.split('\n\n');
  const rest = blocks.pop();
  for (const block of blocks) {
    let event = '';
    let data = '';
    for (const line of block.split('\n')) {
      if (line.startsWith('event: ')) event = line.slice(7);
      else if (line.startsWith('data: ')) data += line.slice(6);
    }
    if (event && data) onEvent({ event, data: JSON.parse(data) });
  }
  return rest;
}

export function live(token, onMessage, onStatus) {
  let wait = 500;
  async function connect() {
    try {
      const res = await fetch('api/stream', { headers: { 'X-VX-Token': token } });
      if (res.status === 401) return onStatus('token');
      if (!res.ok) throw new Error(res.statusText);
      onStatus('open');
      wait = 500;
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer = splitEvents(buffer + value, onMessage);
      }
    } catch { /* told below, and tried again */ }
    onStatus('lost');
    setTimeout(connect, wait);
    wait = Math.min(wait * 2, 8000);
  }
  connect();

  return async function call(path, body) {
    const res = await fetch(path, {
      method: body === undefined ? 'GET' : 'POST',
      headers: { 'X-VX-Token': token, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const answer = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(answer.error || `${res.status} ${res.statusText}`);
    return answer;
  };
}
