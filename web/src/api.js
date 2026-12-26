// api wraps fetch for the forge JSON API. Errors carry the server's message.
export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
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
