export function validateHeaders(headers = {}) {
  if (!headers || typeof headers !== "object" || Array.isArray(headers)) throw new SyntaxError("invalid headers");
  for (const [host, values] of Object.entries(headers)) {
    if (!/^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$/.test(host) || host.includes("..") || !values || typeof values !== "object" || Array.isArray(values)) throw new SyntaxError("invalid host");
    for (const [name, value] of Object.entries(values)) {
      if (!/^[!#$%&'*+.^_`|~0-9A-Za-z-]+$/.test(name) || ["host", "connection", "content-length", "transfer-encoding", "proxy-authorization"].includes(name.toLowerCase()) || typeof value !== "string" || /[\r\n\0]/.test(value)) throw new SyntaxError("invalid header");
    }
  }
  return headers;
}

export function matchesDestination(request, host) {
  const url = new URL(request.url);
  return url.protocol === "https:" && url.hostname === host && (!url.port || url.port === "443") && !url.username && !url.password;
}

export function forwardOutbound(request, host, headers, forward = fetch) {
  if (!headers || !matchesDestination(request, host)) return Response.json({ code: "destination" }, { status: 403 });
  const outgoing = new Request(request.url, request);
  for (const [name, value] of Object.entries(headers)) outgoing.headers.set(name, value);
  return forward(outgoing, { redirect: "manual" });
}
