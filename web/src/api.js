// api wraps fetch for the forge JSON API. Errors carry the server's message.
export class ApiError extends Error {
  constructor(status, message, body = null) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

export async function getJSON(path) {
  const res = await fetch(path, { headers: { Accept: "application/json" } });
  let body = null;
  try {
    body = await res.json();
  } catch {
    body = null;
  }
  if (!res.ok) {
    throw new ApiError(res.status, (body && body.error) || `request failed (${res.status})`);
  }
  return body;
}

// getText fetches plain text, such as a blob.
export async function getText(path) {
  const res = await fetch(path);
  if (!res.ok) {
    let message = `request failed (${res.status})`;
    try {
      message = (await res.json()).error || message;
    } catch {
      // keep the default message
    }
    throw new ApiError(res.status, message);
  }
  return res.text();
}

// repoPath builds /api/repos/<name>/<rest> with each segment escaped.
export function repoPath(name, rest, query) {
  const base = `/api/repos/${encodeURIComponent(name)}/${rest}`;
  if (!query) return base;
  const params = new URLSearchParams(query);
  return `${base}?${params.toString()}`;
}

// sendJSON sends a JSON body with the given method. csrf, when set, goes in the
// X-CSRF-Token header that session-cookie requests need. The answer is decoded
// as JSON when there is one.
export async function sendJSON(method, path, body, csrf) {
  const headers = { Accept: "application/json" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (csrf) headers["X-CSRF-Token"] = csrf;
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: "same-origin",
  });
  let data = null;
  try {
    data = await res.json();
  } catch {
    data = null;
  }
  if (!res.ok) {
    throw new ApiError(res.status, (data && data.error) || `request failed (${res.status})`, data);
  }
  return data;
}
