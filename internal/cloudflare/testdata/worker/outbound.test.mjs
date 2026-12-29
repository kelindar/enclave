import { test } from "node:test";
import assert from "node:assert/strict";
import { forwardOutbound, validateHeaders } from "./outbound.mjs";

test("credential injection requires the configured HTTPS host and refuses redirects", async () => {
  const headers = { Authorization: "Bearer fixture" };
  let count = 0;
  const forward = (request, options) => {
    count++;
    assert.equal(request.headers.get("Authorization"), "Bearer fixture");
    assert.equal(options.redirect, "manual");
    return new Response(null, { status: 302, headers: { Location: "https://other.example/" } });
  };
  for (const destination of ["http://gateway.example", "https://other.example", "https://gateway.example:8443"]) {
    const response = await forwardOutbound(new Request(destination), "gateway.example", headers, forward);
    assert.equal(response.status, 403);
  }
  assert.equal((await forwardOutbound(new Request("https://gateway.example"), "gateway.example", null, forward)).status, 403);
  assert.equal(count, 0);
  const response = await forwardOutbound(new Request("https://gateway.example/path", { headers: { Authorization: "untrusted" } }), "gateway.example", headers, forward);
  assert.equal(response.status, 302);
  assert.equal(count, 1);
});

test("header configuration rejects unsafe destinations and header names", () => {
  for (const config of [{ "*.example": { Authorization: "test" } }, { "gateway.example": { Host: "other.example" } }, { "gateway.example": { Authorization: "test\r\nInjected: yes" } }]) {
    assert.throws(() => validateHeaders(config), SyntaxError);
  }
  const valid = { "gateway.example": { Authorization: "Bearer fixture" } };
  assert.equal(validateHeaders(valid), valid);
});
