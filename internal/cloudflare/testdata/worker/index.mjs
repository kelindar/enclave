import { Files } from "@cloudflare/sandbox";
import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { forwardOutbound, matchesDestination, validateHeaders } from "./outbound.mjs";

const timeoutMs = 5 * 60 * 1000;
const encoder = new TextEncoder();
const chunkSize = 16384;
function validCommand(command) {
  const argv = command?.argv;
  return Array.isArray(argv) && argv.length && typeof argv[0] === "string" && argv[0] &&
    argv.every((arg) => typeof arg === "string" && !arg.includes("\0"));
}
async function copyChunks(source, emit) {
  for await (const chunk of source) {
    for (let start = 0; start < chunk.byteLength; start += chunkSize) {
      await emit(chunk.subarray(start, start + chunkSize));
    }
  }
}
function failure(status, code) { return Response.json({ code }, { status }); }
function noContent() { return new Response(null, { status: 204 }); }

export class OutboundHeaders extends WorkerEntrypoint {
  async fetch(request) {
    const { host, sandboxId } = this.ctx.props;
    if (!matchesDestination(request, host)) return failure(403, "destination");
    const stub = this.env.SANDBOX.get(this.env.SANDBOX.idFromString(sandboxId));
    const headers = await stub.outboundHeaders(host);
    return forwardOutbound(request, host, headers);
  }
}
async function readJSON(request) {
  if (!request.body) throw new SyntaxError("missing JSON body");
  const data = new Uint8Array(65536);
  let length = 0;
  for await (const chunk of request.body) {
    if (length + chunk.byteLength > data.byteLength) throw new SyntaxError("JSON body too large");
    data.set(chunk, length);
    length += chunk.byteLength;
  }
  const value = JSON.parse(new TextDecoder().decode(data.subarray(0, length)));
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new SyntaxError("expected a JSON object");
  return value;
}
async function authorized(request, secret) {
  if (!secret || secret.length < 32) return false;
  const candidate = request.headers.get("Authorization") ?? "";
  const digest = (value) => crypto.subtle.digest("SHA-256", encoder.encode(value));
  const [provided, expected] = await Promise.all([digest(candidate), digest(`Bearer ${secret}`)]);
  return crypto.subtle.timingSafeEqual(provided, expected);
}
export default {
  async fetch(request, env) {
    if (!(await authorized(request, env.BRIDGE_TOKEN))) return failure(401, "auth");
    const path = new URL(request.url).pathname;
    if (request.method === "GET" && path === "/v1/capabilities") {
      return Response.json({ version: 1, operations: ["start", "stop", "process", "outbound_headers"] });
    }
    const match = /^\/v1\/sandboxes\/([a-z0-9][a-z0-9-]{0,62})(?:\/(exec|files|start|stop|process|headers))?$/.exec(path);
    if (!match) return failure(404, "not_found");
    return env.SANDBOX.getByName(match[1]).fetch(request);
  },
};
export class SandboxFixture extends DurableObject {
  lifecycle = Promise.resolve();
  constructor(ctx, env) {
    super(ctx, env);
    this.storage = ctx.storage.sql;
    this.storage.exec("CREATE TABLE IF NOT EXISTS sandbox (id INTEGER PRIMARY KEY, state TEXT NOT NULL)");
    this.storage.exec("CREATE TABLE IF NOT EXISTS outbound (id INTEGER PRIMARY KEY, headers TEXT NOT NULL)");
  }
  get state() {
    return this.storage.exec("SELECT state FROM sandbox WHERE id = 1").toArray()[0]?.state;
  }
  set state(value) {
    this.storage.exec("INSERT INTO sandbox (id, state) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET state = excluded.state", value);
  }
  get headers() {
    return JSON.parse(this.storage.exec("SELECT headers FROM outbound WHERE id = 1").toArray()[0]?.headers ?? "{}");
  }
  set headers(value) {
    this.storage.exec("INSERT INTO outbound (id, headers) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET headers = excluded.headers", JSON.stringify(value));
  }
  outboundHeaders(host) {
    if (this.state === "deleted") return null;
    const headers = this.headers;
    return Object.hasOwn(headers, host) ? headers[host] : null;
  }
  async registerHeaders(container, headers) {
    for (const host of Object.keys(headers)) {
      await container.interceptOutboundHttps(host, this.ctx.exports.OutboundHeaders({ props: { host, sandboxId: this.ctx.id.toString() } }));
    }
  }
  serialize(operation) {
    const next = this.lifecycle.then(operation);
    this.lifecycle = next.catch(() => {});
    return next;
  }
  async boot(container) {
    this.state = "pending";
    try {
      await this.registerHeaders(container, this.headers);
      container.start({
        image: container.images.workspace,
        entrypoint: ["sleep", "infinity"],
        enableInternet: false,
      });
      await container.setInactivityTimeout(timeoutMs);
      const probe = await container.exec(["true"], { stdout: "ignore", stderr: "ignore" });
      if ((await probe.exitCode) !== 0) throw new Error("readiness probe failed");
      this.state = "ready";
    } catch {
      this.state = "failed";
      if (container.running) await container.destroy();
      return failure(503, "provider_error");
    }
    return noContent();
  }
  async fetch(request) {
    const url = new URL(request.url);
    const operation = url.pathname.split("/")[4];
    const container = this.ctx.container;
    if (!container) return failure(503, "provider_error");
    try {
      const action = request.method + " " + (operation ?? "");
      if (action === "GET ") {
        const native = this.state;
        if (!native || native === "deleted") return failure(404, "not_found");
        const state = native === "ready"
          ? (container.running ? "running" : "stopped")
          : (native === "pending" && !container.running ? "failed" : native);
        return Response.json({ state, native });
      }
      if (["PUT ", "DELETE ", "POST start", "POST stop", "PUT headers"].includes(action)) {
        return await this.serialize(async () => {
          const state = this.state;
          if (action === "PUT ") {
            if (state === "deleted") return failure(409, "stale");
            const { headers } = await readJSON(request);
            const configured = validateHeaders(headers);
            if (state) {
              if (headers && JSON.stringify(configured) !== JSON.stringify(this.headers)) return failure(409, "state");
              return noContent();
            }
            this.headers = configured;
            return this.boot(container);
          }
          const deleting = action === "DELETE ";
          if (!state || (!deleting && state === "deleted")) return failure(404, "not_found");
          if (action === "PUT headers") {
            const headers = validateHeaders((await readJSON(request)).headers);
            if (!container.running) return failure(409, "state");
            await this.registerHeaders(container, headers);
            this.headers = headers;
            return noContent();
          }
          if (action === "POST start") {
            if (Object.keys(await readJSON(request)).length) return failure(501, "unsupported");
            return container.running ? failure(409, "state") : this.boot(container);
          }
          this.state = deleting ? "deleted" : "stopped";
          if (deleting) this.storage.exec("DELETE FROM outbound WHERE id = 1");
          if (container.running) await container.destroy();
          return noContent();
        });
      }
      const state = this.state;
      if (!state || state === "deleted") return failure(404, "not_found");
      if (state !== "ready" || !container.running) return failure(409, "state");
      if (operation === "exec" && request.method === "POST") {
        const { argv, dir, env } = await readJSON(request);
        if (!validCommand({ argv })) {
          return failure(400, "invalid");
        }
        const process = await container.exec(argv, { cwd: dir, env, signal: request.signal });
        return this.commandOutput(process);
      }
      if (operation === "process" && request.method === "GET" && request.headers.get("Upgrade")?.toLowerCase() === "websocket") {
        return this.processConnection(container);
      }
      if (operation === "files") {
        const file = url.searchParams.get("path") ?? "";
        if (!file.startsWith("/tmp/") || file.includes("\0") || file.split("/").includes("..")) {
          return failure(400, "invalid");
        }
        const files = new Files(container);
        if (request.method === "GET") return await files.readFile(file, { signal: request.signal });
        if (request.method === "PUT" && request.body) {
          await files.writeFile(file, request.body, { signal: request.signal });
          return noContent();
        }
      }
      return failure(501, "unsupported");
    } catch (error) {
      if (error instanceof SyntaxError) return failure(400, "invalid");
      if (error?.code === "ENOENT") return failure(404, "not_found");
      return failure(503, "provider_error");
    }
  }

  processConnection(container) {
    const [client, socket] = Object.values(new WebSocketPair());
    socket.accept();
    const abort = new AbortController();
    let started = false;
    let stdin;
    let input = Promise.resolve();
    let output = Promise.resolve();
    let acknowledge;
    let queued = 0;
    let inputClosed = false;
    const stop = () => {
      abort.abort();
      acknowledge?.();
      try { socket.close(1011, "process connection ended"); } catch {}
    };
    socket.addEventListener("close", () => { abort.abort(); acknowledge?.(); });
    socket.addEventListener("error", stop);
    const sendOutput = (type, data) => {
      const next = output.then(async () => {
        if (abort.signal.aborted) throw new Error("connection closed");
        const ack = new Promise((resolve) => { acknowledge = resolve; });
        socket.send(JSON.stringify({ type, data: btoa(String.fromCharCode(...data)) }));
        await ack;
        acknowledge = undefined;
        if (abort.signal.aborted) throw new Error("connection closed");
      });
      output = next;
      return next;
    };
    const copy = (source, type) => copyChunks(source, (data) => sendOutput(type, data));
    const run = async (command) => {
      const { argv, dir, env } = command ?? {};
      if (!validCommand(command)) throw new Error("invalid command");
      const process = await container.exec(argv, { cwd: dir, env, signal: abort.signal, stdin: "pipe", stdout: "pipe", stderr: "pipe" });
      stdin = process.stdin.getWriter();
      socket.send(JSON.stringify({ type: "started" }));
      const [, , exitCode] = await Promise.all([copy(process.stdout, "stdout"), copy(process.stderr, "stderr"), process.exitCode]);
      socket.send(JSON.stringify({ type: "exit", result: { exit_code: exitCode } }));
      socket.close(1000, "process exited");
    };
    socket.addEventListener("message", (event) => {
      try {
        if (typeof event.data !== "string" || event.data.length > 256 * 1024) throw new Error("invalid frame");
        const frame = JSON.parse(event.data);
        if (!started) {
          if (frame.type !== "open") throw new Error("missing open");
          started = true;
          this.ctx.waitUntil(run(frame.command).catch(stop));
          return;
        }
        if (frame.type === "output_ack" && acknowledge) {
          acknowledge();
          acknowledge = undefined;
          return;
        }
        if (!stdin || inputClosed || !["stdin", "stdin_close"].includes(frame.type)) throw new Error("invalid input");
        const data = frame.type === "stdin" ? Uint8Array.from(atob(frame.data), (c) => c.charCodeAt(0)) : null;
        if (data === null) inputClosed = true;
        queued += data?.byteLength ?? 0;
        if (queued > 1024 * 1024) throw new Error("stdin backlog");
        input = input.then(async () => {
          if (data === null) await stdin.close();
          else { await stdin.write(data); queued -= data.byteLength; }
        }).catch(stop);
        this.ctx.waitUntil(input);
      } catch { stop(); }
    });
    return new Response(null, { status: 101, webSocket: client });
  }

  commandOutput(process) {
    const stream = new TransformStream();
    const writer = stream.writable.getWriter();
    const emit = (event) => writer.write(encoder.encode(JSON.stringify(event) + "\n"));
    const copy = (source, type) => source && copyChunks(source, (data) => emit({ type, data: btoa(String.fromCharCode(...data)) }));
    const produce = async () => {
      try {
        const [, , exitCode] = await Promise.all([
          copy(process.stdout, "stdout"), copy(process.stderr, "stderr"), process.exitCode,
        ]);
        await emit({ type: "exit", result: { exit_code: exitCode } });
        await writer.close();
      } catch (error) {
        await writer.abort(error).catch(() => {});
      }
    };
    this.ctx.waitUntil(produce());
    return new Response(stream.readable, { headers: { "Content-Type": "application/x-ndjson" } });
  }
}
